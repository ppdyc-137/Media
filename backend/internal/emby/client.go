package emby

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// ServerInfo 表示 Emby 服务器公开基础信息。
type ServerInfo struct {
	ID         string `json:"id"`
	ServerName string `json:"server_name"`
	Version    string `json:"version"`
}

// Library 表示 Emby 中的一个媒体库（已过滤合集与播放列表等虚拟集合）。
type Library struct {
	ID             string   `json:"id"`
	Name           string   `json:"name"`
	CollectionType string   `json:"collection_type"`
	Locations      []string `json:"locations"`
}

// MediaItem 表示用于检测媒体流是否已提取的条目摘要。
type MediaItem struct {
	ID          string
	Name        string
	Type        string
	Path        string
	DateCreated time.Time
	HasCodec    bool
}

// Client 封装与单台 Emby 服务器的 REST API 通信。
type Client struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewClient 创建 Emby API 客户端。
func NewClient(baseURL, apiKey string) (*Client, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	apiKey = strings.TrimSpace(apiKey)
	if baseURL == "" || apiKey == "" {
		return nil, errors.New("Emby 地址和 API Key 不能为空")
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("无效的 Emby 地址: %q", baseURL)
	}
	return &Client{
		baseURL: baseURL,
		apiKey:  apiKey,
		httpClient: &http.Client{
			Timeout: 60 * time.Second,
		},
	}, nil
}

func (c *Client) buildURL(apiPath string, query url.Values) string {
	base := c.baseURL
	// 兼容用户填写 http://host:8096 或 http://host:8096/emby
	if !strings.HasSuffix(strings.ToLower(base), "/emby") {
		base += "/emby"
	}
	full := base + "/" + strings.TrimLeft(apiPath, "/")
	if len(query) > 0 {
		full += "?" + query.Encode()
	}
	return full
}

func (c *Client) doJSON(ctx context.Context, method, apiPath string, query url.Values, reqBody any, out any) error {
	var bodyReader io.Reader
	if reqBody != nil {
		b, err := json.Marshal(reqBody)
		if err != nil {
			return err
		}
		bodyReader = bytes.NewReader(b)
	}

	req, err := http.NewRequestWithContext(ctx, method, c.buildURL(apiPath, query), bodyReader)
	if err != nil {
		return err
	}
	req.Header.Set("X-Emby-Token", c.apiKey)
	req.Header.Set("Accept", "application/json")
	if reqBody != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		return fmt.Errorf("Emby HTTP %d: %s", resp.StatusCode, msg)
	}
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("解析 Emby JSON 失败: %w", err)
		}
	}
	return nil
}

// GetServerInfo 测试连接并读取 Emby 服务器名称、版本与实例 ID。
func (c *Client) GetServerInfo(ctx context.Context) (*ServerInfo, error) {
	var raw struct {
		ID         string `json:"Id"`
		ServerName string `json:"ServerName"`
		Version    string `json:"Version"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/System/Info/Public", nil, nil, &raw); err != nil {
		return nil, err
	}
	return &ServerInfo{
		ID:         raw.ID,
		ServerName: raw.ServerName,
		Version:    raw.Version,
	}, nil
}

// ListLibraries 查询 Emby 媒体库列表（自动排除合集 boxsets 与播放列表 playlists）。
func (c *Client) ListLibraries(ctx context.Context) ([]Library, error) {
	var raw []struct {
		Name           string   `json:"Name"`
		ItemID         string   `json:"ItemId"`
		CollectionType string   `json:"CollectionType"`
		Locations      []string `json:"Locations"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/Library/VirtualFolders", nil, nil, &raw); err != nil {
		return nil, err
	}

	out := make([]Library, 0, len(raw))
	for _, item := range raw {
		ct := strings.ToLower(strings.TrimSpace(item.CollectionType))
		if ct == "boxsets" || ct == "playlists" {
			continue
		}
		if strings.TrimSpace(item.ItemID) == "" {
			continue
		}
		out = append(out, Library{
			ID:             item.ItemID,
			Name:           item.Name,
			CollectionType: item.CollectionType,
			Locations:      item.Locations,
		})
	}
	return out, nil
}

// RefreshLibrary 触发指定媒体库（或全库）扫描入库。
func (c *Client) RefreshLibrary(ctx context.Context, libraryID string) error {
	libraryID = strings.TrimSpace(libraryID)
	if libraryID == "" || libraryID == "all" {
		return c.doJSON(ctx, http.MethodPost, "/Library/Refresh", nil, nil, nil)
	}
	q := url.Values{}
	q.Set("Recursive", "true")
	q.Set("MetadataRefreshMode", "Default")
	q.Set("ImageRefreshMode", "Default")
	return c.doJSON(ctx, http.MethodPost, "/Items/"+url.PathEscape(libraryID)+"/Refresh", q, nil, nil)
}

// FindPlaybackUserID 查找一个具有媒体播放权限的用户 ID（优先具备全媒体库访问权限的用户），用于调用 PlaybackInfo。
func (c *Client) FindPlaybackUserID(ctx context.Context) (string, error) {
	var users []struct {
		ID     string `json:"Id"`
		Name   string `json:"Name"`
		Policy struct {
			IsDisabled          bool `json:"IsDisabled"`
			EnableAllFolders    bool `json:"EnableAllFolders"`
			EnableMediaPlayback bool `json:"EnableMediaPlayback"`
		} `json:"Policy"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/Users", nil, nil, &users); err != nil {
		return "", err
	}

	var fallbackID string
	for _, u := range users {
		if u.ID == "" || u.Policy.IsDisabled || !u.Policy.EnableMediaPlayback {
			continue
		}
		if u.Policy.EnableAllFolders {
			return u.ID, nil
		}
		if fallbackID == "" {
			fallbackID = u.ID
		}
	}
	if fallbackID != "" {
		return fallbackID, nil
	}
	return "", errors.New("Emby 中未找到启用播放权限的可用用户")
}

type rawMediaStream struct {
	Type   string `json:"Type"`
	Codec  string `json:"Codec"`
	Width  int    `json:"Width"`
	Height int    `json:"Height"`
}

type rawMediaSource struct {
	ID           string           `json:"Id"`
	Path         string           `json:"Path"`
	MediaStreams []rawMediaStream `json:"MediaStreams"`
}

// ListMissingMediaInfo 查询缺失视频编码流信息的 Movie 与 Episode 条目。
// recentSince 非零时按入库时间倒序仅检查最近新增窗口内的条目（供刷新后轻量轮询使用）。
func (c *Client) ListMissingMediaInfo(ctx context.Context, libraryID string, recentSince time.Time) ([]MediaItem, error) {
	const limit = 100
	startIndex := 0
	var missing []MediaItem

	cutoff := time.Time{}
	if !recentSince.IsZero() {
		// 预留 30 分钟宽限窗口，兼容 Emby DateCreated 使用文件时间或小幅时钟偏差。
		cutoff = recentSince.Add(-30 * time.Minute)
	}

	for {
		if err := ctx.Err(); err != nil {
			return missing, err
		}
		q := url.Values{}
		q.Set("Recursive", "true")
		q.Set("IncludeItemTypes", "Movie,Episode")
		q.Set("Fields", "Path,MediaSources,MediaStreams,DateCreated")
		q.Set("StartIndex", strconv.Itoa(startIndex))
		q.Set("Limit", strconv.Itoa(limit))
		if strings.TrimSpace(libraryID) != "" && libraryID != "all" {
			q.Set("ParentId", strings.TrimSpace(libraryID))
		}
		if !cutoff.IsZero() {
			q.Set("SortBy", "DateCreated")
			q.Set("SortOrder", "Descending")
		}

		var page struct {
			TotalRecordCount int `json:"TotalRecordCount"`
			Items            []struct {
				ID           string           `json:"Id"`
				Name         string           `json:"Name"`
				SeriesName   string           `json:"SeriesName"`
				ParentIndex  int              `json:"ParentIndexNumber"`
				IndexNumber  int              `json:"IndexNumber"`
				Type         string           `json:"Type"`
				Path         string           `json:"Path"`
				DateCreated  string           `json:"DateCreated"`
				MediaStreams []rawMediaStream `json:"MediaStreams"`
				MediaSources []rawMediaSource `json:"MediaSources"`
			} `json:"Items"`
		}

		if err := c.doJSON(ctx, http.MethodGet, "/Items", q, nil, &page); err != nil {
			return missing, err
		}
		if len(page.Items) == 0 {
			break
		}

		reachedCutoff := false
		for _, item := range page.Items {
			var created time.Time
			if item.DateCreated != "" {
				if parsed, pErr := time.Parse(time.RFC3339Nano, item.DateCreated); pErr == nil {
					created = parsed
				}
			}

			hasVideo := hasValidVideoStream(item.MediaStreams, item.MediaSources)
			if !hasVideo {
				displayName := formatItemDisplayName(item.Type, item.SeriesName, item.Name, item.ParentIndex, item.IndexNumber)
				missing = append(missing, MediaItem{
					ID:          item.ID,
					Name:        displayName,
					Type:        item.Type,
					Path:        item.Path,
					DateCreated: created,
					HasCodec:    false,
				})
			}

			if !cutoff.IsZero() && !created.IsZero() && created.Before(cutoff) {
				reachedCutoff = true
			}
		}

		startIndex += len(page.Items)
		// 轻量轮询模式最多扫描最新 300 条，遇到超出时间窗口即提前停止。
		if (!cutoff.IsZero() && (reachedCutoff || startIndex >= 300)) || startIndex >= page.TotalRecordCount {
			break
		}
	}
	return missing, nil
}

// ExtractMediaInfo 通过调用 PlaybackInfo 触发 Emby 对 STRM 视频流执行探测（ffprobe），并校验返回的编码流。
func (c *Client) ExtractMediaInfo(ctx context.Context, itemID, userID string) (string, error) {
	itemID = strings.TrimSpace(itemID)
	userID = strings.TrimSpace(userID)
	if itemID == "" || userID == "" {
		return "", errors.New("itemID 和 userID 不能为空")
	}

	var resp struct {
		ErrorCode    string           `json:"ErrorCode"`
		MediaSources []rawMediaSource `json:"MediaSources"`
	}
	err := c.doJSON(
		ctx,
		http.MethodPost,
		"/Items/"+url.PathEscape(itemID)+"/PlaybackInfo",
		nil,
		map[string]string{"UserId": userID},
		&resp,
	)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(resp.ErrorCode) != "" {
		return "", fmt.Errorf("Emby PlaybackInfo 返回错误码: %s", resp.ErrorCode)
	}

	summary := summarizeStreams(resp.MediaSources)
	if summary == "" {
		return "", errors.New("PlaybackInfo 未返回有效的视频/音频编码流")
	}
	return summary, nil
}

func hasValidVideoStream(topStreams []rawMediaStream, sources []rawMediaSource) bool {
	for _, st := range topStreams {
		if strings.EqualFold(st.Type, "Video") && strings.TrimSpace(st.Codec) != "" {
			return true
		}
	}
	for _, src := range sources {
		for _, st := range src.MediaStreams {
			if strings.EqualFold(st.Type, "Video") && strings.TrimSpace(st.Codec) != "" {
				return true
			}
		}
	}
	return false
}

func summarizeStreams(sources []rawMediaSource) string {
	var videoPart, audioPart string
	for _, src := range sources {
		for _, st := range src.MediaStreams {
			codec := strings.ToUpper(strings.TrimSpace(st.Codec))
			if codec == "" {
				continue
			}
			if videoPart == "" && strings.EqualFold(st.Type, "Video") {
				if st.Width > 0 && st.Height > 0 {
					videoPart = fmt.Sprintf("%s %dx%d", codec, st.Width, st.Height)
				} else {
					videoPart = codec
				}
			} else if audioPart == "" && strings.EqualFold(st.Type, "Audio") {
				audioPart = codec
			}
		}
		if videoPart != "" {
			break
		}
	}
	if videoPart == "" && audioPart == "" {
		return ""
	}
	if videoPart != "" && audioPart != "" {
		return videoPart + " / " + audioPart
	}
	if videoPart != "" {
		return videoPart
	}
	return audioPart
}

func formatItemDisplayName(itemType, seriesName, name string, season, episode int) string {
	if strings.EqualFold(itemType, "Episode") && strings.TrimSpace(seriesName) != "" {
		if season > 0 || episode > 0 {
			return fmt.Sprintf("%s S%02dE%02d %s", seriesName, season, episode, name)
		}
		return seriesName + " - " + name
	}
	return name
}
