package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"mediasync/internal/store"
	"mediasync/internal/strm"
)

func (s *Server) handleListSyncPaths(c *gin.Context) {
	paths, err := s.store.ListSyncPaths(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusInternalServerError, "读取同步目录列表失败: "+err.Error())
		return
	}
	runningSet := make(map[uint]struct{})
	for _, id := range s.scheduler.RunningPathIDs() {
		runningSet[id] = struct{}{}
	}

	type syncPathView struct {
		store.SyncPath
		IsRunning bool `json:"is_running"`
	}
	views := make([]syncPathView, 0, len(paths))
	for _, sp := range paths {
		_, running := runningSet[sp.ID]
		views = append(views, syncPathView{
			SyncPath:  sp,
			IsRunning: running,
		})
	}
	respondOK(c, views)
}

type syncPathPayload struct {
	Name            string   `json:"name"`
	AccountID       uint     `json:"account_id"`
	RemoteCID       string   `json:"remote_cid"`
	RemotePath      string   `json:"remote_path"`
	LocalDir        string   `json:"local_dir"`
	EmbyLibraryID   string   `json:"emby_library_id"`
	EmbyLibraryName string   `json:"emby_library_name"`
	VideoExts       []string `json:"video_exts"`
	ExcludePatterns []string `json:"exclude_patterns"`
	MinSizeMB       int64    `json:"min_size_mb"`
	CleanEmptyDirs  bool     `json:"clean_empty_dirs"`
	CronExpr        string   `json:"cron_expr"`
	CronEnabled     bool     `json:"cron_enabled"`
}

func (p *syncPathPayload) toModel(id uint) (*store.SyncPath, string) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return nil, "目录名称不能为空"
	}
	if p.AccountID == 0 {
		return nil, "请选择关联的 115 账号"
	}
	localDir := strings.TrimSpace(p.LocalDir)
	if localDir == "" {
		return nil, "本地 STRM 输出目录不能为空"
	}
	remoteCID := strings.TrimSpace(p.RemoteCID)
	if remoteCID == "" {
		remoteCID = "0"
	}
	remotePath := strings.TrimSpace(p.RemotePath)
	if remotePath == "" {
		remotePath = "/"
	}
	cronExpr := strings.TrimSpace(p.CronExpr)
	if cronExpr != "" {
		if err := strm.ValidateCron(cronExpr); err != nil {
			return nil, "无效的 Cron 表达式: " + err.Error()
		}
	}
	minSize := p.MinSizeMB
	if minSize < 0 {
		minSize = 0
	}

	return &store.SyncPath{
		ID:              id,
		Name:            name,
		AccountID:       p.AccountID,
		RemoteCID:       remoteCID,
		RemotePath:      remotePath,
		LocalDir:        localDir,
		EmbyLibraryID:   strings.TrimSpace(p.EmbyLibraryID),
		EmbyLibraryName: strings.TrimSpace(p.EmbyLibraryName),
		VideoExts:       p.VideoExts,
		ExcludePatterns: p.ExcludePatterns,
		MinSizeMB:       minSize,
		CleanEmptyDirs:  p.CleanEmptyDirs,
		CronExpr:        cronExpr,
		CronEnabled:     p.CronEnabled,
	}, ""
}

func (s *Server) handleCreateSyncPath(c *gin.Context) {
	var req syncPathPayload
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "参数格式错误")
		return
	}
	model, errMsg := req.toModel(0)
	if errMsg != "" {
		respondError(c, http.StatusBadRequest, errMsg)
		return
	}
	if _, err := s.store.GetAccount(c.Request.Context(), model.AccountID); err != nil {
		respondError(c, http.StatusBadRequest, "选择的 115 账号不存在")
		return
	}

	// 若用户手动输入了网盘路径而未通过目录选择器填入 CID，尝试自动按路径解析 CID
	if model.RemoteCID == "0" && model.RemotePath != "/" {
		if client, _, cErr := s.accountMgr.ClientForAccount(c.Request.Context(), model.AccountID); cErr == nil {
			detail, dErr := client.GetDetailByPath(c.Request.Context(), model.RemotePath)
			if dErr != nil || !detail.IsDir {
				respondError(c, http.StatusBadRequest, "无法在 115 网盘中找到路径: "+model.RemotePath)
				return
			}
			model.RemoteCID = detail.FileID
			model.RemotePath = detail.FullPath
		}
	}

	if err := s.store.CreateSyncPath(c.Request.Context(), model); err != nil {
		respondError(c, http.StatusInternalServerError, "创建同步目录失败: "+err.Error())
		return
	}
	_ = s.scheduler.ReloadCron(c.Request.Context())
	respondOK(c, model)
}

func (s *Server) handleUpdateSyncPath(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	var req syncPathPayload
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "参数格式错误")
		return
	}
	model, errMsg := req.toModel(id)
	if errMsg != "" {
		respondError(c, http.StatusBadRequest, errMsg)
		return
	}
	if _, err := s.store.GetAccount(c.Request.Context(), model.AccountID); err != nil {
		respondError(c, http.StatusBadRequest, "选择的 115 账号不存在")
		return
	}
	if model.RemoteCID == "0" && model.RemotePath != "/" {
		if client, _, cErr := s.accountMgr.ClientForAccount(c.Request.Context(), model.AccountID); cErr == nil {
			detail, dErr := client.GetDetailByPath(c.Request.Context(), model.RemotePath)
			if dErr != nil || !detail.IsDir {
				respondError(c, http.StatusBadRequest, "无法在 115 网盘中找到路径: "+model.RemotePath)
				return
			}
			model.RemoteCID = detail.FileID
			model.RemotePath = detail.FullPath
		}
	}

	if err := s.store.UpdateSyncPath(c.Request.Context(), model); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			respondError(c, http.StatusNotFound, "同步目录不存在")
			return
		}
		respondError(c, http.StatusInternalServerError, "保存同步目录失败: "+err.Error())
		return
	}
	_ = s.scheduler.ReloadCron(c.Request.Context())
	respondOK(c, model)
}

func (s *Server) handleDeleteSyncPath(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	s.scheduler.StopSync(id)
	if err := s.store.DeleteSyncPath(c.Request.Context(), id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			respondError(c, http.StatusNotFound, "同步目录不存在")
			return
		}
		respondError(c, http.StatusInternalServerError, "删除同步目录失败: "+err.Error())
		return
	}
	_ = s.scheduler.ReloadCron(c.Request.Context())
	respondOK(c, gin.H{"deleted": id})
}

func (s *Server) handleStartSyncPath(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	if _, err := s.store.GetSyncPath(c.Request.Context(), id); err != nil {
		respondError(c, http.StatusNotFound, "同步目录不存在")
		return
	}
	if err := s.scheduler.TriggerSync(id, "manual"); err != nil {
		if errors.Is(err, strm.ErrSyncAlreadyRunning) {
			respondError(c, http.StatusConflict, err.Error())
			return
		}
		respondError(c, http.StatusInternalServerError, err.Error())
		return
	}
	respondOK(c, gin.H{"started": id})
}

func (s *Server) handleStopSyncPath(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	stopped := s.scheduler.StopSync(id)
	respondOK(c, gin.H{"stopped": stopped})
}

func (s *Server) handleStartAllSyncPaths(c *gin.Context) {
	count, err := s.scheduler.TriggerAll(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusInternalServerError, "批量启动同步失败: "+err.Error())
		return
	}
	respondOK(c, gin.H{"started_count": count})
}

func (s *Server) handleListSyncRuns(c *gin.Context) {
	var pathID uint
	if raw := strings.TrimSpace(c.Query("sync_path_id")); raw != "" {
		if v, err := strconv.ParseUint(raw, 10, 64); err == nil {
			pathID = uint(v)
		}
	}
	limit := 30
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			limit = v
		}
	}
	runs, err := s.store.ListSyncRuns(c.Request.Context(), pathID, limit)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "查询同步记录失败: "+err.Error())
		return
	}
	respondOK(c, runs)
}

func (s *Server) handleGetSyncRun(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	run, err := s.store.GetSyncRun(c.Request.Context(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			respondError(c, http.StatusNotFound, "同步记录不存在")
			return
		}
		respondError(c, http.StatusInternalServerError, err.Error())
		return
	}
	respondOK(c, run)
}

func (s *Server) handleClearSyncRuns(c *gin.Context) {
	if err := s.store.ClearFinishedSyncRuns(c.Request.Context()); err != nil {
		respondError(c, http.StatusInternalServerError, "清理历史同步记录失败: "+err.Error())
		return
	}
	respondOK(c, gin.H{"cleared": true})
}
