package proxy302

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mediasync/internal/store"
	"mediasync/internal/v115"
)

var (
	rePlaybackInfo = regexp.MustCompile(`(?i)/(?:emby/)?items/([^/]+)/playbackinfo$`)
	reMediaStream  = regexp.MustCompile(`(?i)/(?:emby/)?(?:videos|audio)/([^/]+)/(?:stream|universal)(?:\.[^/]+)?$`)
	reItemDownload = regexp.MustCompile(`(?i)/(?:emby/)?items/([^/]+)/download$`)
	reAuthToken    = regexp.MustCompile(`(?i)token\s*=\s*"?([^",\s]+)"?`)
)

type dynamicOpts struct {
	localPrefixes []string
	cacheTTL      time.Duration
	checkHEAD     bool
}

type pathCacheEntry struct {
	mediaPath string
	expiresAt time.Time
}

type proxyHandler struct {
	upstream    *url.URL
	reverse     *httputil.ReverseProxy
	httpClient  *http.Client
	store       *store.Store
	accountMgr  *v115.AccountManager
	opts        atomic.Pointer[dynamicOpts]
	pathCacheMu sync.RWMutex
	pathCache   map[string]pathCacheEntry
}

func newProxyHandler(
	upstream *url.URL,
	settings store.SystemSettings,
	st *store.Store,
	accountMgr *v115.AccountManager,
) *proxyHandler {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}

	rev := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = upstream.Scheme
			pr.Out.URL.Host = upstream.Host
			basePath := strings.TrimRight(upstream.Path, "/")
			if basePath != "" && !strings.HasPrefix(pr.In.URL.Path, basePath+"/") && pr.In.URL.Path != basePath {
				pr.Out.URL.Path = basePath + pr.In.URL.Path
			} else {
				pr.Out.URL.Path = pr.In.URL.Path
			}
			pr.Out.URL.RawQuery = pr.In.URL.RawQuery
			pr.Out.Host = upstream.Host
			pr.SetXForwarded()
			if host, _, err := net.SplitHostPort(pr.In.RemoteAddr); err == nil && host != "" {
				pr.Out.Header.Set("X-Real-IP", host)
			}
		},
	}

	h := &proxyHandler{
		upstream:   upstream,
		reverse:    rev,
		httpClient: &http.Client{Transport: transport, Timeout: 20 * time.Second},
		store:      st,
		accountMgr: accountMgr,
		pathCache:  make(map[string]pathCacheEntry),
	}
	h.updateDynamicOptions(settings)
	return h
}

func (h *proxyHandler) updateDynamicOptions(settings store.SystemSettings) {
	ttlMin := settings.LinkCacheTTLMinutes
	if ttlMin <= 0 {
		ttlMin = 10
	}
	prefixes := make([]string, len(settings.LocalMediaPrefixes))
	copy(prefixes, settings.LocalMediaPrefixes)
	h.opts.Store(&dynamicOpts{
		localPrefixes: prefixes,
		cacheTTL:      time.Duration(ttlMin) * time.Minute,
		checkHEAD:     settings.CheckLinkHEAD,
	})
}

func (h *proxyHandler) currentOpts() dynamicOpts {
	if p := h.opts.Load(); p != nil {
		return *p
	}
	return dynamicOpts{cacheTTL: 10 * time.Minute}
}

func (h *proxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reqPath := r.URL.Path

	// 1. 拦截 PlaybackInfo，强制开启 STRM 直连播放并修复外挂字幕地址（本地磁盘媒体与直播除外）
	if m := rePlaybackInfo.FindStringSubmatch(reqPath); len(m) == 2 {
		h.handlePlaybackInfo(w, r, m[1])
		return
	}

	// 2. 拦截视频/音频流播放请求，解析 STRM 内的 115 直链并返回 307 跳转
	if m := reMediaStream.FindStringSubmatch(reqPath); len(m) == 2 && !strings.Contains(strings.ToLower(reqPath), "subtitles") {
		h.handleStreamOrDownload(w, r, m[1], false)
		return
	}

	// 3. 拦截媒体文件下载请求，同样 307 跳转到 115 直链
	if m := reItemDownload.FindStringSubmatch(reqPath); len(m) == 2 {
		h.handleStreamOrDownload(w, r, m[1], true)
		return
	}

	// 4. 其余所有请求（Web UI、图片、字幕、播放进度、WebSocket）原样反代至 Emby
	h.reverse.ServeHTTP(w, r)
}

func (h *proxyHandler) handlePlaybackInfo(w http.ResponseWriter, r *http.Request, itemID string) {
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		h.reverse.ServeHTTP(w, r)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(bodyBytes))

	reqMediaSourceID := r.URL.Query().Get("MediaSourceId")
	if reqMediaSourceID == "" && len(bodyBytes) > 0 {
		var bodyHolder struct {
			MediaSourceID string `json:"MediaSourceId"`
		}
		_ = json.Unmarshal(bodyBytes, &bodyHolder)
		reqMediaSourceID = bodyHolder.MediaSourceID
	}

	targetURL := h.buildUpstreamURL(r.URL.Path, r.URL.RawQuery)
	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, bytes.NewReader(bodyBytes))
	if err != nil {
		h.reverse.ServeHTTP(w, r)
		return
	}
	copyHeaders(upReq.Header, r.Header)
	// 移除压缩头以便读取并改写 PlaybackInfo JSON
	upReq.Header.Del("Accept-Encoding")

	resp, err := h.httpClient.Do(upReq)
	if err != nil {
		slog.Warn("Emby 302 请求上游 PlaybackInfo 失败，回退透传", "item_id", itemID, "err", err)
		r.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		h.reverse.ServeHTTP(w, r)
		return
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil || resp.StatusCode != http.StatusOK {
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(respBytes)
		return
	}

	tokenKey, tokenVal := extractEmbyToken(r)
	rewritten, ok := h.rewritePlaybackInfoJSON(respBytes, itemID, reqMediaSourceID, tokenKey, tokenVal)
	if !ok {
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(respBytes)
		return
	}

	copyHeaders(w.Header(), resp.Header)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(rewritten)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(rewritten)
}

func (h *proxyHandler) rewritePlaybackInfoJSON(
	raw []byte,
	itemID, reqMediaSourceID, tokenKey, tokenVal string,
) ([]byte, bool) {
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		return nil, false
	}

	sources, ok := doc["MediaSources"].([]any)
	if !ok || len(sources) == 0 {
		return nil, false
	}

	opts := h.currentOpts()
	changed := false

	for _, s := range sources {
		src, ok := s.(map[string]any)
		if !ok {
			continue
		}
		// 直播无限流保持原样回源
		if inf, _ := src["IsInfiniteStream"].(bool); inf {
			return nil, false
		}

		mediaPath, _ := src["Path"].(string)
		sourceID, _ := src["Id"].(string)
		if sourceID != "" && mediaPath != "" {
			h.cacheMediaPath(itemID, sourceID, mediaPath)
		}

		if isLocalDiskMedia(mediaPath, opts.localPrefixes) {
			continue
		}

		if reqMediaSourceID != "" && sourceID == "" {
			sourceID = reqMediaSourceID
			src["Id"] = sourceID
		}

		q := url.Values{}
		if sourceID != "" {
			q.Set("MediaSourceId", sourceID)
		}
		q.Set("Static", "true")
		if tokenVal != "" {
			if tokenKey == "" {
				tokenKey = "api_key"
			}
			q.Set(tokenKey, tokenVal)
		}

		src["SupportsDirectPlay"] = true
		src["SupportsDirectStream"] = true
		src["SupportsTranscoding"] = false
		src["DirectStreamUrl"] = fmt.Sprintf("/videos/%s/stream?%s", url.PathEscape(itemID), q.Encode())
		delete(src, "TranscodingUrl")
		delete(src, "TranscodingSubProtocol")
		delete(src, "TranscodingContainer")

		// 将外挂字幕修正为 External 投递地址，确保 302 直链播放时客户端仍能向 Emby 加载外挂字幕。
		rewriteExternalSubtitles(src, itemID, sourceID, tokenVal)
		changed = true
	}

	if !changed {
		return nil, false
	}
	out, err := json.Marshal(doc)
	if err != nil {
		return nil, false
	}
	return out, true
}

func rewriteExternalSubtitles(src map[string]any, itemID, sourceID, tokenVal string) {
	if sourceID == "" || tokenVal == "" {
		return
	}
	streams, ok := src["MediaStreams"].([]any)
	if !ok {
		return
	}
	for _, item := range streams {
		st, ok := item.(map[string]any)
		if !ok {
			continue
		}
		stType, _ := st["Type"].(string)
		isExt, _ := st["IsExternal"].(bool)
		if !strings.EqualFold(stType, "Subtitle") || !isExt {
			continue
		}
		if dm, _ := st["DeliveryMethod"].(string); strings.EqualFold(dm, "External") {
			continue
		}
		idxVal, hasIdx := st["Index"]
		if !hasIdx {
			continue
		}
		idxStr := fmt.Sprint(idxVal)
		codec, _ := st["Codec"].(string)
		ext := normalizeSubtitleExt(codec)

		q := url.Values{}
		q.Set("api_key", tokenVal)
		st["DeliveryMethod"] = "External"
		st["DeliveryUrl"] = fmt.Sprintf("/Videos/%s/%s/Subtitles/%s/0/Stream.%s?%s",
			url.PathEscape(itemID), url.PathEscape(sourceID), url.PathEscape(idxStr), ext, q.Encode())
	}
}

func normalizeSubtitleExt(codec string) string {
	c := strings.ToLower(strings.TrimSpace(codec))
	switch c {
	case "pgssub", "pgs", "hdmv_pgs_subtitle", "sup":
		return "sup"
	case "":
		return "vtt"
	}
	for _, r := range c {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return "vtt"
		}
	}
	return c
}

func (h *proxyHandler) handleStreamOrDownload(w http.ResponseWriter, r *http.Request, itemID string, isDownload bool) {
	mediaSourceID := r.URL.Query().Get("MediaSourceId")
	mediaPath, err := h.resolveEmbyMediaPath(r, itemID, mediaSourceID)
	if err != nil {
		slog.Warn("Emby 302 查询条目路径失败，回源处理", "item_id", itemID, "err", err)
		h.reverse.ServeHTTP(w, r)
		return
	}

	opts := h.currentOpts()
	// 如果 Emby 返回的是本地可读的 .strm 文件路径，读取其中的 HTTP 地址
	strmTarget := strings.TrimSpace(mediaPath)
	if strings.HasSuffix(strings.ToLower(strmTarget), ".strm") && !isHTTPURL(strmTarget) {
		if data, readErr := os.ReadFile(strmTarget); readErr == nil {
			if line := strings.TrimSpace(string(data)); isHTTPURL(line) {
				strmTarget = line
			}
		}
	}

	if isLocalDiskMedia(strmTarget, opts.localPrefixes) || !isHTTPURL(strmTarget) {
		if isDownload {
			h.reverse.ServeHTTP(w, r)
			return
		}
		// 本地磁盘媒体重定向至 Emby /original 接口回源播放
		origURI := strings.Replace(r.URL.RequestURI(), "/stream", "/original", 1)
		origURI = strings.Replace(origURI, "/universal", "/original", 1)
		http.Redirect(w, r, origURI, http.StatusTemporaryRedirect)
		return
	}

	finalURL, hitCache, err := h.resolveFinalDirectURL(r.Context(), strmTarget, r.UserAgent(), opts)
	if err != nil {
		slog.Warn("Emby 302 解析直链失败，回退 STRM 原始地址", "item_id", itemID, "err", err)
		http.Redirect(w, r, strmTarget, http.StatusTemporaryRedirect)
		return
	}

	slog.Info("Emby 302 直链跳转",
		"item_id", itemID,
		"cache_hit", hitCache,
		"ua", r.UserAgent(),
	)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, finalURL, http.StatusTemporaryRedirect)
}

// resolveFinalDirectURL 识别本服务生成的 /115/url/... 链接并在进程内直接取链；第三方 HTTP STRM 则单跳解析或原样跳转。
func (h *proxyHandler) resolveFinalDirectURL(
	ctx context.Context,
	strmURL string,
	requestUA string,
	opts dynamicOpts,
) (string, bool, error) {
	parsed, err := url.Parse(strmURL)
	if err != nil {
		return "", false, err
	}

	// 进程内直通解析本服务的 115 STRM 链接（省去额外的本地 HTTP 回环请求）
	if strings.Contains(parsed.Path, "/115/url/") || strings.HasSuffix(parsed.Path, "/115/url") {
		pickCode := strings.TrimSpace(parsed.Query().Get("pickcode"))
		userID := strings.TrimSpace(parsed.Query().Get("userid"))
		if pickCode != "" {
			var acc *store.Account
			if userID != "" {
				acc, err = h.store.GetAccountByUserID(ctx, userID)
			}
			if acc == nil {
				acc, err = h.store.FindAccountByPickCode(ctx, pickCode)
			}
			if err != nil || acc == nil {
				return "", false, fmt.Errorf("未找到 PickCode=%s 对应的 115 账号", pickCode)
			}
			client, _, err := h.accountMgr.ClientForAccount(ctx, acc.ID)
			if err != nil {
				return "", false, err
			}
			return h.accountMgr.Resolver().Resolve(ctx, client, pickCode, requestUA, opts.cacheTTL, opts.checkHEAD)
		}
	}

	// 第三方 HTTP(S) STRM：透传客户端 UA 单次探测跳转 Location，若已是直链则原样返回。
	noRedirectClient := &http.Client{
		Transport: h.httpClient.Transport,
		Timeout:   10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strmURL, nil)
	if err != nil {
		return strmURL, false, nil
	}
	if strings.TrimSpace(requestUA) != "" {
		req.Header.Set("User-Agent", requestUA)
	}
	req.Header.Set("Range", "bytes=0-0")

	resp, err := noRedirectClient.Do(req)
	if err != nil {
		return strmURL, false, nil
	}
	resp.Body.Close()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		if loc := strings.TrimSpace(resp.Header.Get("Location")); isHTTPURL(loc) {
			return loc, false, nil
		}
	}
	return strmURL, false, nil
}

func (h *proxyHandler) resolveEmbyMediaPath(r *http.Request, itemID, mediaSourceID string) (string, error) {
	if cached, ok := h.getCachedMediaPath(itemID, mediaSourceID); ok {
		return cached, nil
	}

	_, tokenVal := extractEmbyToken(r)
	q := url.Values{}
	q.Set("IsPlayback", "false")
	q.Set("AutoOpenLiveStream", "false")
	if mediaSourceID != "" {
		q.Set("MediaSourceId", mediaSourceID)
	}
	if tokenVal != "" {
		q.Set("api_key", tokenVal)
	} else {
		// 若客户端未携带显式 token，回退使用系统配置中的管理员 Emby API Key 只读查询路径
		if settings, sErr := h.store.GetSettings(r.Context()); sErr == nil && settings.EmbyAPIKey != "" {
			q.Set("api_key", settings.EmbyAPIKey)
		}
	}

	apiURL := h.buildUpstreamURL("/emby/Items/"+url.PathEscape(itemID)+"/PlaybackInfo", q.Encode())
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, apiURL, nil)
	if err != nil {
		return "", err
	}
	for _, hdr := range []string{"Authorization", "X-Emby-Authorization", "X-Emby-Token"} {
		if v := r.Header.Get(hdr); v != "" {
			req.Header.Set(hdr, v)
		}
	}

	resp, err := h.httpClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		if resp != nil {
			resp.Body.Close()
		}
		// 兼容部分 Emby 版本 GET PlaybackInfo
		reqGet, gErr := http.NewRequestWithContext(r.Context(), http.MethodGet, apiURL, nil)
		if gErr != nil {
			return "", fmt.Errorf("查询 Emby PlaybackInfo 失败: %v", err)
		}
		resp, err = h.httpClient.Do(reqGet)
		if err != nil {
			return "", err
		}
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Emby PlaybackInfo HTTP %d", resp.StatusCode)
	}

	var payload struct {
		MediaSources []struct {
			ID   string `json:"Id"`
			Path string `json:"Path"`
		} `json:"MediaSources"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&payload); err != nil {
		return "", err
	}
	if len(payload.MediaSources) == 0 {
		return "", fmt.Errorf("条目 %s 无 MediaSources", itemID)
	}

	chosen := payload.MediaSources[0].Path
	for _, src := range payload.MediaSources {
		if src.ID != "" && src.Path != "" {
			h.cacheMediaPath(itemID, src.ID, src.Path)
		}
		if mediaSourceID != "" && src.ID == mediaSourceID && src.Path != "" {
			chosen = src.Path
		}
	}
	if strings.TrimSpace(chosen) == "" {
		return "", fmt.Errorf("条目 %s MediaSource.Path 为空", itemID)
	}
	return chosen, nil
}

func (h *proxyHandler) cacheMediaPath(itemID, sourceID, mediaPath string) {
	now := time.Now()
	key := itemID + ":" + sourceID
	h.pathCacheMu.Lock()
	defer h.pathCacheMu.Unlock()
	if len(h.pathCache) > 2048 {
		for k, v := range h.pathCache {
			if !v.expiresAt.After(now) {
				delete(h.pathCache, k)
			}
		}
	}
	h.pathCache[key] = pathCacheEntry{
		mediaPath: mediaPath,
		expiresAt: now.Add(45 * time.Second),
	}
}

func (h *proxyHandler) getCachedMediaPath(itemID, sourceID string) (string, bool) {
	now := time.Now()
	h.pathCacheMu.RLock()
	defer h.pathCacheMu.RUnlock()
	if sourceID != "" {
		if entry, ok := h.pathCache[itemID+":"+sourceID]; ok && entry.expiresAt.After(now) {
			return entry.mediaPath, true
		}
	}
	return "", false
}

func (h *proxyHandler) buildUpstreamURL(reqPath, rawQuery string) string {
	basePath := strings.TrimRight(h.upstream.Path, "/")
	fullPath := reqPath
	if basePath != "" && !strings.HasPrefix(reqPath, basePath+"/") && reqPath != basePath {
		fullPath = basePath + reqPath
	}
	u := *h.upstream
	u.Path = fullPath
	u.RawQuery = rawQuery
	return u.String()
}

func extractEmbyToken(r *http.Request) (keyName, token string) {
	q := r.URL.Query()
	if v := strings.TrimSpace(q.Get("api_key")); v != "" {
		return "api_key", v
	}
	if v := strings.TrimSpace(q.Get("X-Emby-Token")); v != "" {
		return "X-Emby-Token", v
	}
	if v := strings.TrimSpace(r.Header.Get("X-Emby-Token")); v != "" {
		return "X-Emby-Token", v
	}
	for _, hdr := range []string{"X-Emby-Authorization", "Authorization"} {
		raw := r.Header.Get(hdr)
		if m := reAuthToken.FindStringSubmatch(raw); len(m) == 2 {
			return "X-Emby-Token", m[1]
		}
	}
	return "api_key", ""
}

func isHTTPURL(s string) bool {
	s = strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://")
}

func isLocalDiskMedia(mediaPath string, localPrefixes []string) bool {
	p := strings.TrimSpace(mediaPath)
	if p == "" || isHTTPURL(p) {
		return false
	}
	// .strm 文件不属于需要回源转码的原始本地视频，后续读取内容或按远程直链处理。
	if strings.HasSuffix(strings.ToLower(p), ".strm") {
		return false
	}
	for _, prefix := range localPrefixes {
		if prefix != "" && strings.HasPrefix(strings.ToLower(p), strings.ToLower(prefix)) {
			return true
		}
	}
	// Linux 绝对路径、Windows 盘符、UNC 与 SMB 原始视频文件均视为本地媒体回源
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\\`) || strings.HasPrefix(strings.ToLower(p), "smb://") {
		return true
	}
	if len(p) >= 2 && p[1] == ':' {
		return true
	}
	return false
}

func copyHeaders(dst, src http.Header) {
	for k, vals := range src {
		dst.Del(k)
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}
