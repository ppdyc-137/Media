package v115

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"mediasync/internal/store"
)

const tokenRefreshLeadWindow = 30 * time.Minute

// AccountManager 按账号 ID 维护共享的 115 客户端实例、限流器与并发安全的单飞 Token 刷新。
type AccountManager struct {
	store    *store.Store
	resolver *LinkResolver

	mu           sync.Mutex
	clients      map[uint]*Client
	refreshLocks map[uint]*sync.Mutex
}

// NewAccountManager 创建 115 账号客户端管理器。
func NewAccountManager(st *store.Store, resolver *LinkResolver) *AccountManager {
	if resolver == nil {
		resolver = NewLinkResolver()
	}
	return &AccountManager{
		store:        st,
		resolver:     resolver,
		clients:      make(map[uint]*Client),
		refreshLocks: make(map[uint]*sync.Mutex),
	}
}

// Resolver 返回共享的 115 直链缓存解析器。
func (m *AccountManager) Resolver() *LinkResolver {
	return m.resolver
}

// ClientForAccount 获取已绑定最新凭据的账号客户端；若 access_token 即将过期会自动尝试续期。
func (m *AccountManager) ClientForAccount(ctx context.Context, accountID uint) (*Client, *store.Account, error) {
	acc, err := m.store.GetAccount(ctx, accountID)
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(acc.AccessToken) == "" && strings.TrimSpace(acc.RefreshToken) == "" {
		return nil, acc, fmt.Errorf("115 账号 [%s] 尚未授权", acc.Name)
	}

	// 若 access_token 为空或距离过期不足 5 分钟且持有 refresh_token，先同步刷新一次。
	now := time.Now().Unix()
	if strings.TrimSpace(acc.RefreshToken) != "" &&
		(strings.TrimSpace(acc.AccessToken) == "" || (acc.TokenExpiresAt > 0 && acc.TokenExpiresAt-now < 300)) {
		if refreshed, rErr := m.RefreshAccountToken(ctx, accountID); rErr == nil && refreshed != nil {
			acc = refreshed
		} else if IsRefreshTokenDead(rErr) {
			return nil, acc, fmt.Errorf("115 账号 [%s] 授权已过期，请重新扫码: %w", acc.Name, rErr)
		}
	}

	client := m.getOrCreateClient(acc)
	return client, acc, nil
}

// SyncClientCredentials 在账号重新扫码或手动更新 Token 后同步刷新内存客户端与直链缓存。
func (m *AccountManager) SyncClientCredentials(acc *store.Account) {
	if acc == nil {
		return
	}
	_ = m.getOrCreateClient(acc)
	m.resolver.InvalidateAll()
}

// RemoveClient 在删除账号后释放内存客户端。
func (m *AccountManager) RemoveClient(accountID uint) {
	m.mu.Lock()
	delete(m.clients, accountID)
	delete(m.refreshLocks, accountID)
	m.mu.Unlock()
	m.resolver.InvalidateAll()
}

func (m *AccountManager) getOrCreateClient(acc *store.Account) *Client {
	creds := Credentials{
		AppID:        acc.AppID,
		AccessToken:  acc.AccessToken,
		RefreshToken: acc.RefreshToken,
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if c, ok := m.clients[acc.ID]; ok {
		c.SetCredentials(creds)
		return c
	}
	c := NewClient(creds)
	m.clients[acc.ID] = c
	return c
}

func (m *AccountManager) accountRefreshLock(accountID uint) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lk, ok := m.refreshLocks[accountID]
	if !ok {
		lk = &sync.Mutex{}
		m.refreshLocks[accountID] = lk
	}
	return lk
}

// RefreshAccountToken 对单个账号执行互斥的旋转 refresh_token 刷新，并用 CAS 写库防止覆盖新授权。
func (m *AccountManager) RefreshAccountToken(ctx context.Context, accountID uint) (*store.Account, error) {
	lk := m.accountRefreshLock(accountID)
	lk.Lock()
	defer lk.Unlock()

	acc, err := m.store.GetAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}
	expectedRefresh := strings.TrimSpace(acc.RefreshToken)
	if expectedRefresh == "" {
		return nil, fmt.Errorf("账号 [%s] 无可用 refresh_token", acc.Name)
	}

	tempClient := NewClient(Credentials{
		AppID:        acc.AppID,
		AccessToken:  acc.AccessToken,
		RefreshToken: expectedRefresh,
	})
	rotatedAt := time.Now()
	pair, err := tempClient.RefreshAccessToken(ctx, expectedRefresh)
	if err != nil {
		if IsRefreshTokenDead(err) {
			_ = m.store.MarkAccountTokenDeadCAS(ctx, acc.ID, expectedRefresh, err.Error())
			if updated, gErr := m.store.GetAccount(ctx, acc.ID); gErr == nil {
				m.SyncClientCredentials(updated)
			}
			slog.Warn("115 refresh_token 已永久失效，需要重新授权", "account_id", acc.ID, "name", acc.Name, "err", err)
			return nil, err
		}
		_ = m.store.RecordAccountError(ctx, acc.ID, "临时刷新失败(将自动重试): "+err.Error())
		slog.Warn("115 刷新凭证临时失败，保留原凭据等待下轮重试", "account_id", acc.ID, "name", acc.Name, "err", err)
		return nil, err
	}

	expiresIn := pair.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 7200
	}
	expiresAt := rotatedAt.Add(time.Duration(expiresIn) * time.Second).Unix()

	// 旋转令牌一旦签发旧值即作废，对数据库短暂繁忙做最多 3 次持久化重试。
	var saveErr error
	for i := 0; i < 3; i++ {
		saveErr = m.store.UpdateTokenCAS(ctx, acc.ID, expectedRefresh, pair.AccessToken, pair.RefreshToken, expiresAt)
		if saveErr == nil || errors.Is(saveErr, store.ErrTokenCASConflict) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if saveErr != nil && !errors.Is(saveErr, store.ErrTokenCASConflict) {
		return nil, fmt.Errorf("保存刷新后的 115 凭证失败: %w", saveErr)
	}

	updated, err := m.store.GetAccount(ctx, acc.ID)
	if err != nil {
		return nil, err
	}
	_ = m.getOrCreateClient(updated)
	slog.Info("115 访问凭证自动刷新成功", "account_id", updated.ID, "name", updated.Name, "expires_at", expiresAt)
	return updated, nil
}

// RefreshExpiringTokens 定时扫描所有进入 30 分钟过期窗口的账号并执行续期。
func (m *AccountManager) RefreshExpiringTokens(ctx context.Context) {
	accounts, err := m.store.ListAccounts(ctx)
	if err != nil {
		slog.Error("读取 115 账号列表以检查凭证刷新失败", "err", err)
		return
	}
	now := time.Now().Unix()
	threshold := now + int64(tokenRefreshLeadWindow/time.Second)

	for _, acc := range accounts {
		if ctx.Err() != nil {
			return
		}
		if strings.TrimSpace(acc.RefreshToken) == "" {
			continue
		}
		if strings.TrimSpace(acc.AccessToken) != "" && acc.TokenExpiresAt > threshold {
			continue
		}
		_, _ = m.RefreshAccountToken(ctx, acc.ID)
	}
}
