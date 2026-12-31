package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"mediasync/internal/emby"
	"mediasync/internal/store"
	"mediasync/internal/strm"
)

func (s *Server) handleGetSettings(c *gin.Context) {
	cfg, err := s.store.GetSettings(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusInternalServerError, "读取系统设置失败: "+err.Error())
		return
	}
	respondOK(c, gin.H{
		"settings":     cfg,
		"proxy_302":    s.proxyMgr.Status(),
		"emby_runtime": s.embyCoord.Status(),
	})
}

func (s *Server) handleSaveSettings(c *gin.Context) {
	var req store.SystemSettings
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "设置数据格式无效")
		return
	}

	if _, err := strm.BuildStrmURL(req.StrmBaseURL, "test.mkv", "test", "1"); err != nil {
		respondError(c, http.StatusBadRequest, err.Error())
		return
	}
	if err := strm.ValidateCron(req.GlobalCron); err != nil {
		respondError(c, http.StatusBadRequest, "无效的全局 Cron 表达式: "+err.Error())
		return
	}

	saved, err := s.store.SaveSettings(c.Request.Context(), req)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "保存设置失败: "+err.Error())
		return
	}

	var warnings []string
	if cErr := s.scheduler.ReloadCron(c.Request.Context()); cErr != nil {
		warnings = append(warnings, "重载 Cron 失败: "+cErr.Error())
	}
	if pErr := s.proxyMgr.Apply(saved); pErr != nil {
		warnings = append(warnings, pErr.Error())
	}
	if saved.EmbyEnabled {
		s.embyCoord.NotifyExtractor()
	}

	payload := gin.H{
		"settings":     saved,
		"proxy_302":    s.proxyMgr.Status(),
		"emby_runtime": s.embyCoord.Status(),
	}
	if len(warnings) > 0 {
		respondOKWithWarning(c, payload, strings.Join(warnings, "；"))
		return
	}
	respondOK(c, payload)
}

func (s *Server) handleTestEmbyConnection(c *gin.Context) {
	var req struct {
		EmbyURL    string `json:"emby_url"`
		EmbyAPIKey string `json:"emby_api_key"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "参数格式无效")
		return
	}
	client, err := emby.NewClient(req.EmbyURL, req.EmbyAPIKey)
	if err != nil {
		respondError(c, http.StatusBadRequest, err.Error())
		return
	}
	info, err := client.GetServerInfo(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusBadGateway, "连接 Emby 失败: "+err.Error())
		return
	}
	libs, err := client.ListLibraries(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusBadGateway, "获取 Emby 媒体库列表失败: "+err.Error())
		return
	}
	respondOK(c, gin.H{
		"server":    info,
		"libraries": libs,
	})
}

func (s *Server) handleListEmbyLibraries(c *gin.Context) {
	settings, err := s.store.GetSettings(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusInternalServerError, err.Error())
		return
	}
	if strings.TrimSpace(settings.EmbyURL) == "" || strings.TrimSpace(settings.EmbyAPIKey) == "" {
		respondOK(c, []emby.Library{})
		return
	}
	client, err := emby.NewClient(settings.EmbyURL, settings.EmbyAPIKey)
	if err != nil {
		respondError(c, http.StatusBadRequest, err.Error())
		return
	}
	libs, err := client.ListLibraries(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusBadGateway, "查询 Emby 媒体库失败: "+err.Error())
		return
	}
	respondOK(c, libs)
}

func (s *Server) handleTriggerEmbyRefresh(c *gin.Context) {
	var req struct {
		LibraryID   string `json:"library_id"`
		LibraryName string `json:"library_name"`
	}
	_ = c.ShouldBindJSON(&req)
	if err := s.embyCoord.TriggerImmediateRefresh(c.Request.Context(), req.LibraryID, req.LibraryName); err != nil {
		respondError(c, http.StatusBadGateway, "请求 Emby 刷新失败: "+err.Error())
		return
	}
	respondOK(c, gin.H{"submitted": true})
}

func (s *Server) handleTriggerFullExtract(c *gin.Context) {
	started := s.embyCoord.TriggerFullMissingScan()
	if !started {
		respondError(c, http.StatusConflict, "全库缺失媒体信息扫描已在运行中")
		return
	}
	respondOK(c, gin.H{"submitted": true})
}

func (s *Server) handleListMediaTasks(c *gin.Context) {
	limit := 50
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			limit = v
		}
	}
	tasks, err := s.store.ListMediaTasks(c.Request.Context(), limit)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "读取媒体提取队列失败: "+err.Error())
		return
	}
	respondOK(c, tasks)
}

func (s *Server) handleClearMediaTasks(c *gin.Context) {
	if err := s.store.ClearFinishedMediaTasks(c.Request.Context()); err != nil {
		respondError(c, http.StatusInternalServerError, "清理已完成提取任务失败: "+err.Error())
		return
	}
	respondOK(c, gin.H{"cleared": true})
}

func (s *Server) handleRetryFailedMediaTasks(c *gin.Context) {
	count, err := s.store.RetryFailedMediaTasks(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusInternalServerError, "重新入队失败任务时出错: "+err.Error())
		return
	}
	if count > 0 {
		s.embyCoord.NotifyExtractor()
	}
	respondOK(c, gin.H{"retried_count": count})
}

func (s *Server) handleEmbyWebhook(c *gin.Context) {
	settings, err := s.store.GetSettings(c.Request.Context())
	if err != nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"message": "settings unavailable"})
		return
	}
	if secret := strings.TrimSpace(settings.WebhookSecret); secret != "" {
		provided := strings.TrimSpace(c.GetHeader("X-API-Key"))
		if provided == "" {
			provided = strings.TrimSpace(c.Query("api_key"))
		}
		if provided != secret {
			c.JSON(http.StatusUnauthorized, gin.H{"message": "invalid webhook secret"})
			return
		}
	}

	var payload struct {
		Event string `json:"Event"`
		Item  struct {
			ID                string `json:"Id"`
			Name              string `json:"Name"`
			Type              string `json:"Type"`
			SeriesName        string `json:"SeriesName"`
			ParentIndexNumber int    `json:"ParentIndexNumber"`
			IndexNumber       int    `json:"IndexNumber"`
		} `json:"Item"`
	}
	if err := c.ShouldBindJSON(&payload); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "invalid json"})
		return
	}

	if strings.EqualFold(strings.TrimSpace(payload.Event), "library.new") && strings.TrimSpace(payload.Item.ID) != "" {
		displayName := payload.Item.Name
		if strings.EqualFold(payload.Item.Type, "Episode") && strings.TrimSpace(payload.Item.SeriesName) != "" {
			displayName = fmt.Sprintf("%s S%02dE%02d %s",
				payload.Item.SeriesName, payload.Item.ParentIndexNumber, payload.Item.IndexNumber, payload.Item.Name)
		}
		_, _ = s.embyCoord.HandleWebhookItem(
			c.Request.Context(),
			payload.Item.ID,
			displayName,
			payload.Item.Type,
			"",
		)
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}
