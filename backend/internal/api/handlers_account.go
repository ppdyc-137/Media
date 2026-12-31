package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"mediasync/internal/store"
	"mediasync/internal/v115"
)

func (s *Server) handleList115Apps(c *gin.Context) {
	respondOK(c, v115.BuiltInApps)
}

func (s *Server) handleListAccounts(c *gin.Context) {
	list, err := s.store.ListAccounts(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusInternalServerError, "查询账号列表失败: "+err.Error())
		return
	}
	views := make([]store.AccountView, 0, len(list))
	for _, item := range list {
		views = append(views, item.View())
	}
	respondOK(c, views)
}

func (s *Server) handleCreateAccount(c *gin.Context) {
	var req struct {
		Name    string `json:"name"`
		AppID   string `json:"app_id"`
		AppName string `json:"app_name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "请求格式无效")
		return
	}
	name := strings.TrimSpace(req.Name)
	appID := strings.TrimSpace(req.AppID)
	if name == "" {
		respondError(c, http.StatusBadRequest, "账号备注名不能为空")
		return
	}
	if appID == "" {
		appID = v115.BuiltInApps[0].AppID
	}

	acc := &store.Account{
		Name:    name,
		AppID:   appID,
		AppName: v115.LookupAppName(appID, req.AppName),
		Status:  store.AccountStatusUnauthorized,
	}
	if err := s.store.CreateAccount(c.Request.Context(), acc); err != nil {
		respondError(c, http.StatusConflict, "创建账号失败（请检查名称是否重复）: "+err.Error())
		return
	}
	respondOK(c, acc.View())
}

func (s *Server) handleUpdateAccount(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	var req struct {
		Name    string `json:"name"`
		AppID   string `json:"app_id"`
		AppName string `json:"app_name"`
	}
	if err := c.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.Name) == "" {
		respondError(c, http.StatusBadRequest, "账号名称不能为空")
		return
	}
	appName := v115.LookupAppName(req.AppID, req.AppName)
	updated, err := s.store.UpdateAccountMeta(c.Request.Context(), id, req.Name, req.AppID, appName)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			respondError(c, http.StatusNotFound, "账号不存在")
			return
		}
		respondError(c, http.StatusBadRequest, "更新账号失败: "+err.Error())
		return
	}
	respondOK(c, updated.View())
}

func (s *Server) handleDeleteAccount(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	if err := s.store.DeleteAccount(c.Request.Context(), id); err != nil {
		switch {
		case errors.Is(err, store.ErrAccountInUse):
			respondError(c, http.StatusConflict, err.Error())
		case errors.Is(err, store.ErrNotFound):
			respondError(c, http.StatusNotFound, "账号不存在")
		default:
			respondError(c, http.StatusInternalServerError, "删除账号失败: "+err.Error())
		}
		return
	}
	s.accountMgr.RemoveClient(id)
	respondOK(c, gin.H{"deleted": id})
}

func (s *Server) handleGetAccountProfile(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	client, _, err := s.accountMgr.ClientForAccount(c.Request.Context(), id)
	if err != nil {
		respondError(c, http.StatusBadRequest, err.Error())
		return
	}
	profile, err := client.GetUserInfo(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusBadGateway, "查询 115 用户信息失败: "+err.Error())
		return
	}
	respondOK(c, profile)
}

func (s *Server) handleImportAccountToken(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	var req struct {
		AppID        string `json:"app_id"`
		AppName      string `json:"app_name"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresInSec int64  `json:"expires_in_sec"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		respondError(c, http.StatusBadRequest, "参数格式错误")
		return
	}

	acc, err := s.store.GetAccount(c.Request.Context(), id)
	if err != nil {
		respondError(c, http.StatusNotFound, "账号不存在")
		return
	}

	appID := strings.TrimSpace(req.AppID)
	if appID == "" {
		appID = acc.AppID
	}
	appName := v115.LookupAppName(appID, req.AppName)

	accessToken := strings.TrimSpace(req.AccessToken)
	refreshToken := strings.TrimSpace(req.RefreshToken)
	if accessToken == "" && refreshToken == "" {
		respondError(c, http.StatusBadRequest, "access_token 与 refresh_token 不能同时为空")
		return
	}

	tempClient := v115.NewClient(v115.Credentials{
		AppID:        appID,
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
	})
	expiresIn := req.ExpiresInSec
	if expiresIn <= 0 {
		expiresIn = 7200
	}

	// 如果只填写了 refresh_token，先用它换取最新令牌对
	if accessToken == "" && refreshToken != "" {
		pair, rErr := tempClient.RefreshAccessToken(c.Request.Context(), refreshToken)
		if rErr != nil {
			respondError(c, http.StatusBadRequest, "使用 refresh_token 刷新失败: "+rErr.Error())
			return
		}
		accessToken = pair.AccessToken
		refreshToken = pair.RefreshToken
		if pair.ExpiresIn > 0 {
			expiresIn = pair.ExpiresIn
		}
		tempClient.SetCredentials(v115.Credentials{
			AppID:        appID,
			AccessToken:  accessToken,
			RefreshToken: refreshToken,
		})
	}

	// 原子写库前必须先核验令牌真实可用并读取 115 用户身份
	profile, err := tempClient.GetUserInfo(c.Request.Context())
	if err != nil {
		respondError(c, http.StatusBadRequest, "验证 115 访问令牌失败: "+err.Error())
		return
	}

	expiresAt := time.Now().Add(time.Duration(expiresIn) * time.Second).Unix()
	updated, err := s.store.SaveAccountAuthorization(
		c.Request.Context(),
		id,
		appID,
		appName,
		profile.UserID,
		profile.UserName,
		accessToken,
		refreshToken,
		expiresAt,
	)
	if err != nil {
		respondError(c, http.StatusInternalServerError, "保存授权信息失败: "+err.Error())
		return
	}
	s.accountMgr.SyncClientCredentials(updated)
	respondOK(c, updated.View())
}

func (s *Server) handleRefreshAccountToken(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	updated, err := s.accountMgr.RefreshAccountToken(c.Request.Context(), id)
	if err != nil {
		respondError(c, http.StatusBadGateway, "刷新 115 令牌失败: "+err.Error())
		return
	}
	respondOK(c, updated.View())
}

func (s *Server) handleStartQRCode(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	acc, err := s.store.GetAccount(c.Request.Context(), id)
	if err != nil {
		respondError(c, http.StatusNotFound, "账号不存在")
		return
	}

	var req struct {
		AppID   string `json:"app_id"`
		AppName string `json:"app_name"`
	}
	_ = c.ShouldBindJSON(&req)

	appID := strings.TrimSpace(req.AppID)
	if appID == "" {
		appID = acc.AppID
	}
	if appID == "" {
		appID = v115.BuiltInApps[0].AppID
	}
	appName := v115.LookupAppName(appID, req.AppName)

	tempClient := v115.NewClient(v115.Credentials{AppID: appID})
	session, err := tempClient.RequestQRCode(c.Request.Context(), appID, appName)
	if err != nil {
		respondError(c, http.StatusBadGateway, "获取 115 登录二维码失败: "+err.Error())
		return
	}
	session.AccountID = acc.ID

	now := time.Now().Unix()
	s.qrMu.Lock()
	for uid, old := range s.qrSessions {
		if old.AccountID == acc.ID || old.ExpiresAt <= now {
			delete(s.qrSessions, uid)
			delete(s.qrClaimed, uid)
		}
	}
	s.qrSessions[session.UID] = session
	s.qrMu.Unlock()

	respondOK(c, session)
}

func (s *Server) handlePollQRCode(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	uid := strings.TrimSpace(c.Query("uid"))
	if uid == "" {
		respondError(c, http.StatusBadRequest, "缺少二维码 uid")
		return
	}

	s.qrMu.Lock()
	session, exists := s.qrSessions[uid]
	if !exists || session.AccountID != id {
		s.qrMu.Unlock()
		respondOK(c, gin.H{"status": v115.QRStatusExpired, "message": "二维码会话不存在或已过期"})
		return
	}
	s.qrMu.Unlock()

	tempClient := v115.NewClient(v115.Credentials{AppID: session.AppID})
	status, err := tempClient.PollQRStatus(c.Request.Context(), session)
	if err != nil || status == v115.QRStatusExpired {
		s.qrMu.Lock()
		delete(s.qrSessions, uid)
		delete(s.qrClaimed, uid)
		s.qrMu.Unlock()
		respondOK(c, gin.H{"status": v115.QRStatusExpired, "message": "二维码已过期，请刷新重试"})
		return
	}

	if status != v115.QRStatusConfirmed {
		respondOK(c, gin.H{"status": status})
		return
	}

	// 单次互斥换取 Token，避免前端并发轮询重复消费一次性 deviceCode
	s.qrMu.Lock()
	if s.qrClaimed[uid] {
		s.qrMu.Unlock()
		respondOK(c, gin.H{"status": v115.QRStatusScanned})
		return
	}
	s.qrClaimed[uid] = true
	s.qrMu.Unlock()

	pair, err := tempClient.ExchangeQRCodeToken(c.Request.Context(), session)
	if err != nil {
		s.qrMu.Lock()
		delete(s.qrClaimed, uid)
		s.qrMu.Unlock()
		respondError(c, http.StatusBadGateway, "扫码确认后换取 115 令牌失败: "+err.Error())
		return
	}

	tempClient.SetCredentials(v115.Credentials{
		AppID:        session.AppID,
		AccessToken:  pair.AccessToken,
		RefreshToken: pair.RefreshToken,
	})
	profile, err := tempClient.GetUserInfo(c.Request.Context())
	if err != nil {
		s.qrMu.Lock()
		delete(s.qrClaimed, uid)
		s.qrMu.Unlock()
		respondError(c, http.StatusBadGateway, "获取 115 账号资料失败: "+err.Error())
		return
	}

	expiresIn := pair.ExpiresIn
	if expiresIn <= 0 {
		expiresIn = 7200
	}
	expiresAt := time.Now().Add(time.Duration(expiresIn) * time.Second).Unix()

	updated, err := s.store.SaveAccountAuthorization(
		c.Request.Context(),
		id,
		session.AppID,
		session.AppName,
		profile.UserID,
		profile.UserName,
		pair.AccessToken,
		pair.RefreshToken,
		expiresAt,
	)
	if err != nil {
		s.qrMu.Lock()
		delete(s.qrClaimed, uid)
		s.qrMu.Unlock()
		respondError(c, http.StatusInternalServerError, "保存扫码授权结果失败: "+err.Error())
		return
	}

	s.qrMu.Lock()
	delete(s.qrSessions, uid)
	delete(s.qrClaimed, uid)
	s.qrMu.Unlock()

	s.accountMgr.SyncClientCredentials(updated)
	respondOK(c, gin.H{
		"status":  v115.QRStatusConfirmed,
		"account": updated.View(),
	})
}

func (s *Server) handleList115Folders(c *gin.Context) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	cid := strings.TrimSpace(c.DefaultQuery("cid", "0"))
	client, _, err := s.accountMgr.ClientForAccount(c.Request.Context(), id)
	if err != nil {
		respondError(c, http.StatusBadRequest, err.Error())
		return
	}

	page, err := client.ListFiles(c.Request.Context(), cid, true, true, 0, 500)
	if err != nil {
		respondError(c, http.StatusBadGateway, "读取 115 目录失败: "+err.Error())
		return
	}

	dirs := make([]v115.FileEntry, 0, len(page.Items))
	for _, item := range page.Items {
		if item.IsDir {
			dirs = append(dirs, item)
		}
	}
	respondOK(c, gin.H{
		"cid":         cid,
		"full_path":   page.FullPath,
		"breadcrumbs": page.Breadcrumbs,
		"folders":     dirs,
	})
}

func parseUintParam(c *gin.Context, name string) (uint, bool) {
	raw := c.Param(name)
	val, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || val == 0 {
		respondError(c, http.StatusBadRequest, "无效的 ID 参数")
		return 0, false
	}
	return uint(val), true
}
