package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"mediasync/internal/emby"
	"mediasync/internal/proxy302"
	"mediasync/internal/store"
	"mediasync/internal/strm"
	"mediasync/internal/v115"
)

// Server 聚合 HTTP API 层所需的全部业务服务（零全局可变单例）。
type Server struct {
	store      *store.Store
	accountMgr *v115.AccountManager
	scheduler  *strm.Scheduler
	embyCoord  *emby.Coordinator
	proxyMgr   *proxy302.Manager
	webDistDir string
	startedAt  time.Time

	qrMu       sync.Mutex
	qrSessions map[string]*v115.QRSession // uid -> session
	qrClaimed  map[string]bool            // uid -> exchanging
}

// NewServer 创建 HTTP API 服务并注册全部路由。
func NewServer(
	st *store.Store,
	accountMgr *v115.AccountManager,
	scheduler *strm.Scheduler,
	embyCoord *emby.Coordinator,
	proxyMgr *proxy302.Manager,
	webDistDir string,
) *Server {
	return &Server{
		store:      st,
		accountMgr: accountMgr,
		scheduler:  scheduler,
		embyCoord:  embyCoord,
		proxyMgr:   proxyMgr,
		webDistDir: webDistDir,
		startedAt:  time.Now(),
		qrSessions: make(map[string]*v115.QRSession),
		qrClaimed:  make(map[string]bool),
	}
}

// Handler 构建完整的 Gin HTTP Handler。
func (s *Server) Handler() http.Handler {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.Recovery())

	// STRM 文件内写入的 115 播放直链跳转入口（保持原生 307 跳转响应）
	r.GET("/115/url/*filename", s.handle115DirectRedirect)
	r.HEAD("/115/url/*filename", s.handle115DirectRedirect)

	// 可选的 Emby Webhook 接收入口（library.new 即时触发提取媒体信息）
	r.POST("/emby/webhook", s.handleEmbyWebhook)

	apiGroup := r.Group("/api")
	{
		apiGroup.GET("/dashboard", s.handleDashboard)
		apiGroup.GET("/settings", s.handleGetSettings)
		apiGroup.PUT("/settings", s.handleSaveSettings)

		// 115 账号与网盘目录浏览
		apiGroup.GET("/v115/apps", s.handleList115Apps)
		apiGroup.GET("/accounts", s.handleListAccounts)
		apiGroup.POST("/accounts", s.handleCreateAccount)
		apiGroup.PUT("/accounts/:id", s.handleUpdateAccount)
		apiGroup.DELETE("/accounts/:id", s.handleDeleteAccount)
		apiGroup.GET("/accounts/:id/profile", s.handleGetAccountProfile)
		apiGroup.POST("/accounts/:id/token", s.handleImportAccountToken)
		apiGroup.POST("/accounts/:id/refresh", s.handleRefreshAccountToken)
		apiGroup.POST("/accounts/:id/qrcode/start", s.handleStartQRCode)
		apiGroup.GET("/accounts/:id/qrcode/poll", s.handlePollQRCode)
		apiGroup.GET("/accounts/:id/folders", s.handleList115Folders)

		// STRM 同步目录与运行记录
		apiGroup.GET("/sync/paths", s.handleListSyncPaths)
		apiGroup.POST("/sync/paths", s.handleCreateSyncPath)
		apiGroup.PUT("/sync/paths/:id", s.handleUpdateSyncPath)
		apiGroup.DELETE("/sync/paths/:id", s.handleDeleteSyncPath)
		apiGroup.POST("/sync/paths/:id/start", s.handleStartSyncPath)
		apiGroup.POST("/sync/paths/:id/stop", s.handleStopSyncPath)
		apiGroup.POST("/sync/start-all", s.handleStartAllSyncPaths)
		apiGroup.GET("/sync/runs", s.handleListSyncRuns)
		apiGroup.GET("/sync/runs/:id", s.handleGetSyncRun)
		apiGroup.DELETE("/sync/runs", s.handleClearSyncRuns)

		// Emby 联动与媒体信息提取队列
		apiGroup.POST("/emby/test", s.handleTestEmbyConnection)
		apiGroup.GET("/emby/libraries", s.handleListEmbyLibraries)
		apiGroup.POST("/emby/refresh", s.handleTriggerEmbyRefresh)
		apiGroup.POST("/emby/extract-all", s.handleTriggerFullExtract)
		apiGroup.GET("/emby/tasks", s.handleListMediaTasks)
		apiGroup.POST("/emby/tasks/retry", s.handleRetryFailedMediaTasks)
		apiGroup.DELETE("/emby/tasks", s.handleClearMediaTasks)
	}

	// 托管前端静态构建产物与 SPA History 路由回退
	s.mountSPA(r)
	return r
}

func (s *Server) handleDashboard(c *gin.Context) {
	stats, err := s.store.GetDashboardStats(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusInternalServerError, "查询统计数据失败: "+err.Error())
		return
	}
	settings, _ := s.store.GetSettings(c.Request.Context())
	respondOK(c, gin.H{
		"stats":            stats,
		"running_path_ids": s.scheduler.RunningPathIDs(),
		"emby_enabled":     settings.EmbyEnabled,
		"emby_url":         settings.EmbyURL,
		"emby_runtime":     s.embyCoord.Status(),
		"proxy_302":        s.proxyMgr.Status(),
		"uptime_sec":       int64(time.Since(s.startedAt).Seconds()),
		"server_time":      time.Now().Unix(),
	})
}

func (s *Server) handle115DirectRedirect(c *gin.Context) {
	pickCode := strings.TrimSpace(c.Query("pickcode"))
	userID := strings.TrimSpace(c.Query("userid"))
	if pickCode == "" {
		c.String(http.StatusBadRequest, "missing pickcode")
		return
	}

	ctx := c.Request.Context()
	var acc *store.Account
	var err error
	if userID != "" {
		acc, err = s.store.GetAccountByUserID(ctx, userID)
	}
	if acc == nil {
		acc, err = s.store.FindAccountByPickCode(ctx, pickCode)
	}
	if err != nil || acc == nil {
		c.String(http.StatusNotFound, "115 account not found for pickcode")
		return
	}

	client, _, err := s.accountMgr.ClientForAccount(ctx, acc.ID)
	if err != nil {
		c.String(http.StatusBadGateway, err.Error())
		return
	}

	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		settings = store.DefaultSystemSettings()
	}
	ttl := time.Duration(settings.LinkCacheTTLMinutes) * time.Minute

	directURL, _, err := s.accountMgr.Resolver().Resolve(
		ctx,
		client,
		pickCode,
		c.Request.UserAgent(),
		ttl,
		settings.CheckLinkHEAD,
	)
	if err != nil {
		c.String(http.StatusBadGateway, "resolve 115 link failed: "+err.Error())
		return
	}

	c.Header("Cache-Control", "no-store")
	c.Redirect(http.StatusTemporaryRedirect, directURL)
}

func (s *Server) mountSPA(r *gin.Engine) {
	indexFile := filepath.Join(s.webDistDir, "index.html")
	r.NoRoute(func(c *gin.Context) {
		p := c.Request.URL.Path
		if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/115/") || strings.HasPrefix(p, "/emby/") {
			respondError(c, http.StatusNotFound, "接口不存在")
			return
		}
		if s.webDistDir != "" {
			rel := filepath.Clean(strings.TrimPrefix(p, "/"))
			if rel != "." && !strings.HasPrefix(rel, "..") {
				candidate := filepath.Join(s.webDistDir, rel)
				if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
					c.File(candidate)
					return
				}
			}
			if _, err := os.Stat(indexFile); err == nil {
				c.File(indexFile)
				return
			}
		}
		c.JSON(http.StatusOK, gin.H{
			"service": "MediaSync API",
			"status":  "running",
			"tip":     "前端静态文件尚未构建到 web_dist 目录",
		})
	})
}
