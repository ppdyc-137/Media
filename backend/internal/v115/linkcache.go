package v115

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const signatureSafetyMargin = 5 * time.Minute

type cachedLink struct {
	url       string
	expiresAt time.Time
}

// LinkResolver 负责按 (pickcode, effective_ua) 隔离缓存 115 签名直链，并用 singleflight 合并并发取链请求。
type LinkResolver struct {
	mu         sync.RWMutex
	cache      map[string]cachedLink
	flight     singleflight.Group
	headClient *http.Client
}

// NewLinkResolver 创建 115 直链缓存解析器。
func NewLinkResolver() *LinkResolver {
	return &LinkResolver{
		cache: make(map[string]cachedLink),
		headClient: &http.Client{
			Timeout: 4 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

// EffectiveUA 统一规范取链与 CDN 访问所使用的 User-Agent（空 UA 时回退固定值，确保签名 f=1 校验一致）。
func EffectiveUA(rawUA string) string {
	ua := strings.TrimSpace(rawUA)
	if ua == "" {
		return DefaultUA
	}
	return ua
}

// Resolve 获取指定 pickcode 和客户端 UA 对应的有效 115 CDN 直链。
func (r *LinkResolver) Resolve(
	ctx context.Context,
	client *Client,
	pickCode string,
	requestUA string,
	maxTTL time.Duration,
	checkHEAD bool,
) (string, bool, error) {
	pickCode = strings.TrimSpace(pickCode)
	if pickCode == "" {
		return "", false, fmt.Errorf("pickcode 不能为空")
	}
	if maxTTL <= 0 {
		maxTTL = 10 * time.Minute
	}
	ua := EffectiveUA(requestUA)
	key := pickCode + "\x00" + ua

	if cachedURL, ok := r.getCached(key, time.Now()); ok {
		if !checkHEAD || r.validateHEAD(ctx, cachedURL, ua) {
			return cachedURL, true, nil
		}
		if ctx.Err() != nil {
			// 请求取消不应视为缓存直链失效。
			return "", false, ctx.Err()
		}
		r.deleteCached(key)
	}

	type sfResult struct {
		url string
	}
	ch := r.flight.DoChan(key, func() (any, error) {
		now := time.Now()
		if cachedURL, ok := r.getCached(key, now); ok {
			return sfResult{url: cachedURL}, nil
		}
		// singleflight 内部使用带超时的独立上下文，避免首个请求中途取消拖垮同键等待者。
		fetchCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		res, err := client.GetDownloadURL(fetchCtx, pickCode, ua)
		if err != nil {
			return nil, err
		}

		now = time.Now()
		exp := ComputeSafeExpiry(res.URL, now, maxTTL)
		if exp.After(now) {
			r.setCached(key, res.URL, exp, now)
		}
		return sfResult{url: res.URL}, nil
	})

	select {
	case <-ctx.Done():
		return "", false, ctx.Err()
	case out := <-ch:
		if out.Err != nil {
			return "", false, out.Err
		}
		return out.Val.(sfResult).url, false, nil
	}
}

// InvalidateAll 清空直链缓存（例如账号更换授权时调用）。
func (r *LinkResolver) InvalidateAll() {
	r.mu.Lock()
	clear(r.cache)
	r.mu.Unlock()
}

func (r *LinkResolver) getCached(key string, now time.Time) (string, bool) {
	r.mu.RLock()
	entry, ok := r.cache[key]
	r.mu.RUnlock()
	if !ok || !entry.expiresAt.After(now) {
		return "", false
	}
	return entry.url, true
}

func (r *LinkResolver) setCached(key, targetURL string, expiresAt, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.cache) >= 1024 {
		for k, v := range r.cache {
			if !v.expiresAt.After(now) {
				delete(r.cache, k)
			}
		}
	}
	r.cache[key] = cachedLink{url: targetURL, expiresAt: expiresAt}
}

func (r *LinkResolver) deleteCached(key string) {
	r.mu.Lock()
	delete(r.cache, key)
	r.mu.Unlock()
}

func (r *LinkResolver) validateHEAD(ctx context.Context, targetURL, ua string) bool {
	headCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(headCtx, http.MethodHead, targetURL, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", ua)
	resp, err := r.headClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 400
}

// ComputeSafeExpiry 根据 115 签名直链查询参数中的过期时间戳 t 计算安全缓存截止时间：
// min(now + maxTTL, t - 5min)。若 t 已进入 5 分钟安全窗口，返回零值表示禁止缓存。
func ComputeSafeExpiry(rawURL string, now time.Time, maxTTL time.Duration) time.Time {
	capExpiry := now.Add(maxTTL)
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return time.Time{}
	}
	tValues := u.Query()["t"]
	if len(tValues) == 0 {
		return capExpiry
	}
	if len(tValues) != 1 {
		return time.Time{}
	}
	ts, err := strconv.ParseInt(tValues[0], 10, 64)
	if err != nil || ts <= 0 {
		return time.Time{}
	}
	safeUnix := ts - int64(signatureSafetyMargin/time.Second)
	if safeUnix <= now.Unix() {
		return time.Time{}
	}
	signedExpiry := time.Unix(safeUnix, 0)
	if signedExpiry.Before(capExpiry) {
		return signedExpiry
	}
	return capExpiry
}
