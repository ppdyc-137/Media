package proxy302

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"mediasync/internal/store"
	"mediasync/internal/v115"
)

// Status 表示 Emby 302 反向代理的当前运行状态。
type Status struct {
	Running     bool   `json:"running"`
	ListenAddr  string `json:"listen_addr"`
	UpstreamURL string `json:"upstream_url"`
	LastError   string `json:"last_error"`
}

// Manager 负责 Emby 302 独立监听端口的热启停与会话切换。
type Manager struct {
	store      *store.Store
	accountMgr *v115.AccountManager

	mu          sync.Mutex
	httpServer  *http.Server
	listenAddr  string
	upstreamURL string
	lastError   string
}

// NewManager 创建 Emby 302 代理生命周期管理器。
func NewManager(st *store.Store, accountMgr *v115.AccountManager) *Manager {
	return &Manager{
		store:      st,
		accountMgr: accountMgr,
	}
}

// Status 返回当前代理监听状态。
func (m *Manager) Status() Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return Status{
		Running:     m.httpServer != nil,
		ListenAddr:  m.listenAddr,
		UpstreamURL: m.upstreamURL,
		LastError:   m.lastError,
	}
}

// Apply 根据最新系统配置热启动、重启或关闭 Emby 302 反向代理。
func (m *Manager) Apply(settings store.SystemSettings) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !settings.Proxy302Enabled {
		m.stopLocked()
		m.lastError = ""
		return nil
	}

	addr := strings.TrimSpace(settings.Proxy302ListenAddr)
	if addr == "" {
		addr = ":8095"
	}
	upstream := strings.TrimRight(strings.TrimSpace(settings.EmbyURL), "/")
	if upstream == "" {
		m.stopLocked()
		err := errors.New("启用 Emby 302 代理前请先填写有效的 Emby 服务器地址")
		m.lastError = err.Error()
		return err
	}
	parsedUpstream, err := url.Parse(upstream)
	if err != nil || (parsedUpstream.Scheme != "http" && parsedUpstream.Scheme != "https") || parsedUpstream.Host == "" {
		m.stopLocked()
		err := fmt.Errorf("无效的 Emby 上游地址: %q", upstream)
		m.lastError = err.Error()
		return err
	}

	// 如果当前已在相同端口和上游正常运行，仅更新动态选项（无需中断活跃连接）。
	if m.httpServer != nil && m.listenAddr == addr && m.upstreamURL == upstream {
		if h, ok := m.httpServer.Handler.(*proxyHandler); ok {
			h.updateDynamicOptions(settings)
		}
		m.lastError = ""
		return nil
	}

	m.stopLocked()

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		m.lastError = fmt.Sprintf("绑定 302 代理端口 %s 失败: %v", addr, err)
		return errors.New(m.lastError)
	}

	handler := newProxyHandler(parsedUpstream, settings, m.store, m.accountMgr)
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 15 * time.Second,
	}

	m.httpServer = srv
	m.listenAddr = addr
	m.upstreamURL = upstream
	m.lastError = ""

	go func(s *http.Server, listener net.Listener) {
		slog.Info("Emby 302 反向代理已启动", "listen", addr, "upstream", upstream)
		if serveErr := s.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			m.mu.Lock()
			if m.httpServer == s {
				m.lastError = serveErr.Error()
				m.httpServer = nil
			}
			m.mu.Unlock()
			slog.Error("Emby 302 代理异常退出", "err", serveErr)
		}
	}(srv, ln)

	return nil
}

// Stop 关闭 Emby 302 代理服务。
func (m *Manager) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopLocked()
}

func (m *Manager) stopLocked() {
	if m.httpServer == nil {
		return
	}
	srv := m.httpServer
	m.httpServer = nil
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
	slog.Info("Emby 302 反向代理已停止", "listen", m.listenAddr)
}
