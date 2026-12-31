package v115

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// UserProfile 表示 115 账号基础资料与容量信息。
type UserProfile struct {
	UserID      string `json:"user_id"`
	UserName    string `json:"user_name"`
	UsedBytes   int64  `json:"used_bytes"`
	TotalBytes  int64  `json:"total_bytes"`
	UsedFormat  string `json:"used_format"`
	TotalFormat string `json:"total_format"`
	VIPLevel    string `json:"vip_level"`
	VIPExpire   int64  `json:"vip_expire"`
}

// FileEntry 表示 115 文件或目录列表项。
type FileEntry struct {
	FileID     string `json:"file_id"`
	ParentID   string `json:"parent_id"`
	Name       string `json:"name"`
	PickCode   string `json:"pick_code"`
	IsDir      bool   `json:"is_dir"`
	Size       int64  `json:"size"`
	Sha1       string `json:"sha1"`
	ModifiedAt int64  `json:"modified_at"`
}

// Breadcrumb 表示目录面包屑节点。
type Breadcrumb struct {
	CID  string `json:"cid"`
	Name string `json:"name"`
}

// FilePage 表示单页文件查询结果。
type FilePage struct {
	Items       []FileEntry  `json:"items"`
	TotalCount  int          `json:"total_count"`
	Breadcrumbs []Breadcrumb `json:"breadcrumbs"`
	FullPath    string       `json:"full_path"`
}

// FolderDetail 表示单个目录或文件详情（含完整祖先路径链）。
type FolderDetail struct {
	FileID      string       `json:"file_id"`
	Name        string       `json:"name"`
	PickCode    string       `json:"pick_code"`
	IsDir       bool         `json:"is_dir"`
	FullPath    string       `json:"full_path"`
	Breadcrumbs []Breadcrumb `json:"breadcrumbs"`
}

// GetUserInfo 查询当前授权的 115 账号信息。
func (c *Client) GetUserInfo(ctx context.Context) (*UserProfile, error) {
	_, env, err := c.doFormOrQuery(
		ctx,
		http.MethodGet,
		c.openBaseURL+"/open/user/info",
		nil,
		requestOptions{requireAuth: true, maxRetries: 1},
	)
	if err != nil {
		return nil, err
	}

	var raw struct {
		UserID      json.Number `json:"user_id"`
		UserName    string      `json:"user_name"`
		RtSpaceInfo struct {
			AllTotal struct {
				Size       int64  `json:"size"`
				SizeFormat string `json:"size_format"`
			} `json:"all_total"`
			AllUse struct {
				Size       int64  `json:"size"`
				SizeFormat string `json:"size_format"`
			} `json:"all_use"`
		} `json:"rt_space_info"`
		VipInfo struct {
			LevelName string `json:"level_name"`
			Expire    int64  `json:"expire"`
		} `json:"vip_info"`
	}
	if err := decodeObject(env.Data, &raw); err != nil {
		return nil, fmt.Errorf("解析 115 用户信息失败: %w", err)
	}

	return &UserProfile{
		UserID:      raw.UserID.String(),
		UserName:    raw.UserName,
		UsedBytes:   raw.RtSpaceInfo.AllUse.Size,
		TotalBytes:  raw.RtSpaceInfo.AllTotal.Size,
		UsedFormat:  raw.RtSpaceInfo.AllUse.SizeFormat,
		TotalFormat: raw.RtSpaceInfo.AllTotal.SizeFormat,
		VIPLevel:    raw.VipInfo.LevelName,
		VIPExpire:   raw.VipInfo.Expire,
	}, nil
}

// ListFiles 查询指定 CID 下的文件或子目录。
// directOnly=true 时仅返回当前层（供 Web 目录选择器与分层遍历使用）；
// directOnly=false 时递归返回整个子树下的文件（115 单页最大 limit=1150）。
func (c *Client) ListFiles(
	ctx context.Context,
	cid string,
	directOnly bool,
	showDir bool,
	offset, limit int,
) (*FilePage, error) {
	cid = strings.TrimSpace(cid)
	if cid == "" {
		cid = "0"
	}
	if limit <= 0 {
		limit = 200
	}
	if limit > 1150 {
		limit = 1150
	}

	params := url.Values{}
	params.Set("cid", cid)
	params.Set("limit", strconv.Itoa(limit))
	if offset > 0 {
		params.Set("offset", strconv.Itoa(offset))
	}
	if directOnly {
		params.Set("cur", "1")
	}
	if showDir {
		params.Set("show_dir", "1")
	}

	rawBody, _, err := c.doFormOrQuery(
		ctx,
		http.MethodGet,
		c.openBaseURL+"/open/ufile/files",
		params,
		requestOptions{requireAuth: true, maxRetries: 2},
	)
	if err != nil {
		return nil, err
	}

	var rawResp struct {
		Count *int `json:"count"`
		Path  []struct {
			Name string      `json:"name"`
			CID  json.Number `json:"cid"`
		} `json:"path"`
		Data []struct {
			FID  string `json:"fid"`
			PID  string `json:"pid"`
			FC   string `json:"fc"` // "0" 目录, "1" 文件
			FN   string `json:"fn"`
			PC   string `json:"pc"`
			UPT  int64  `json:"upt"`
			UPPT int64  `json:"uppt"`
			SHA1 string `json:"sha1"`
			FS   int64  `json:"fs"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rawBody, &rawResp); err != nil {
		return nil, fmt.Errorf("解析 115 文件列表响应失败: %w", err)
	}
	if rawResp.Count == nil || *rawResp.Count < 0 {
		return nil, fmt.Errorf("115 文件列表缺少有效 count 字段")
	}

	crumbs := make([]Breadcrumb, 0, len(rawResp.Path))
	parts := make([]string, 0, len(rawResp.Path))
	for _, p := range rawResp.Path {
		id := p.CID.String()
		crumbs = append(crumbs, Breadcrumb{CID: id, Name: p.Name})
		if id != "0" && p.Name != "" {
			parts = append(parts, p.Name)
		}
	}

	items := make([]FileEntry, 0, len(rawResp.Data))
	for _, item := range rawResp.Data {
		mtime := item.UPT
		if mtime <= 0 {
			mtime = item.UPPT
		}
		items = append(items, FileEntry{
			FileID:     item.FID,
			ParentID:   item.PID,
			Name:       item.FN,
			PickCode:   item.PC,
			IsDir:      item.FC == "0",
			Size:       item.FS,
			Sha1:       item.SHA1,
			ModifiedAt: mtime,
		})
	}

	fullPath := "/"
	if len(parts) > 0 {
		fullPath = "/" + strings.Join(parts, "/")
	}

	return &FilePage{
		Items:       items,
		TotalCount:  *rawResp.Count,
		Breadcrumbs: crumbs,
		FullPath:    fullPath,
	}, nil
}

// GetDetailByCID 根据目录或文件 ID 获取详情及完整祖先路径链。
func (c *Client) GetDetailByCID(ctx context.Context, fileID string) (*FolderDetail, error) {
	fileID = strings.TrimSpace(fileID)
	if fileID == "" || fileID == "0" {
		return &FolderDetail{
			FileID:      "0",
			Name:        "根目录",
			IsDir:       true,
			FullPath:    "/",
			Breadcrumbs: []Breadcrumb{{CID: "0", Name: "根目录"}},
		}, nil
	}

	params := url.Values{}
	params.Set("file_id", fileID)
	_, env, err := c.doFormOrQuery(
		ctx,
		http.MethodGet,
		c.openBaseURL+"/open/folder/get_info",
		params,
		requestOptions{requireAuth: true, maxRetries: 2},
	)
	if err != nil {
		return nil, err
	}
	return parseFolderDetail(env.Data)
}

// GetDetailByPath 根据远端路径查询目录详情。
func (c *Client) GetDetailByPath(ctx context.Context, remotePath string) (*FolderDetail, error) {
	cleaned := path.Clean("/" + strings.ReplaceAll(strings.TrimSpace(remotePath), "\\", "/"))
	if cleaned == "/" || cleaned == "." {
		return &FolderDetail{
			FileID:      "0",
			Name:        "根目录",
			IsDir:       true,
			FullPath:    "/",
			Breadcrumbs: []Breadcrumb{{CID: "0", Name: "根目录"}},
		}, nil
	}

	params := url.Values{}
	params.Set("path", cleaned)
	_, env, err := c.doFormOrQuery(
		ctx,
		http.MethodPost,
		c.openBaseURL+"/open/folder/get_info",
		params,
		requestOptions{requireAuth: true, maxRetries: 2},
	)
	if err != nil {
		return nil, err
	}
	return parseFolderDetail(env.Data)
}

func parseFolderDetail(raw json.RawMessage) (*FolderDetail, error) {
	var payload struct {
		FileID       string `json:"file_id"`
		FileName     string `json:"file_name"`
		PickCode     string `json:"pick_code"`
		FileCategory string `json:"file_category"`
		Paths        []struct {
			FileID json.RawMessage `json:"file_id"`
			Name   string          `json:"file_name"`
		} `json:"paths"`
	}
	if err := decodeObject(raw, &payload); err != nil || payload.FileID == "" {
		return nil, fmt.Errorf("115 目录详情为空或路径不存在")
	}

	crumbs := make([]Breadcrumb, 0, len(payload.Paths)+1)
	parts := make([]string, 0, len(payload.Paths)+1)
	for _, p := range payload.Paths {
		cid := parseFlexibleID(p.FileID)
		crumbs = append(crumbs, Breadcrumb{CID: cid, Name: p.Name})
		if cid != "0" && p.Name != "" {
			parts = append(parts, p.Name)
		}
	}
	// paths 只包含父链，追加当前节点本身以构成该目录的完整路径。
	if payload.FileID != "0" && payload.FileName != "" {
		parts = append(parts, payload.FileName)
		crumbs = append(crumbs, Breadcrumb{CID: payload.FileID, Name: payload.FileName})
	}

	fullPath := "/"
	if len(parts) > 0 {
		fullPath = "/" + strings.Join(parts, "/")
	}

	return &FolderDetail{
		FileID:      payload.FileID,
		Name:        payload.FileName,
		PickCode:    payload.PickCode,
		IsDir:       payload.FileCategory == "0",
		FullPath:    fullPath,
		Breadcrumbs: crumbs,
	}, nil
}

func parseFlexibleID(raw json.RawMessage) string {
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return str
	}
	var num json.Number
	if err := json.Unmarshal(raw, &num); err == nil {
		return num.String()
	}
	return ""
}

// DownloadLink 表示 115 签发的 CDN 下载直链结果。
type DownloadLink struct {
	URL      string
	FileID   string
	FileName string
	PickCode string
}

// GetDownloadURL 调用 /open/ufile/downurl 获取与指定 User-Agent 绑定的 115 CDN 直链。
// 播放取链设置 bypassRateLimit=true，避免后台目录扫描阻塞前台播放。
func (c *Client) GetDownloadURL(ctx context.Context, pickCode, userAgent string) (*DownloadLink, error) {
	pickCode = strings.TrimSpace(pickCode)
	if pickCode == "" {
		return nil, errors.New("pickcode 不能为空")
	}

	params := url.Values{}
	params.Set("pick_code", pickCode)

	_, env, err := c.doFormOrQuery(
		ctx,
		http.MethodPost,
		c.openBaseURL+"/open/ufile/downurl",
		params,
		requestOptions{
			requireAuth:     true,
			bypassRateLimit: true,
			userAgent:       userAgent,
			maxRetries:      0,
		},
	)
	if err != nil {
		return nil, err
	}

	var entries map[string]struct {
		FileName string `json:"file_name"`
		PickCode string `json:"pick_code"`
		URL      struct {
			URL string `json:"url"`
		} `json:"url"`
	}
	if err := decodeObject(env.Data, &entries); err != nil {
		return nil, fmt.Errorf("解析 115 直链响应失败: %w", err)
	}
	if len(entries) != 1 {
		return nil, fmt.Errorf("115 直链响应文件数量异常: %d", len(entries))
	}

	for fid, item := range entries {
		if strings.TrimSpace(item.URL.URL) == "" {
			return nil, errors.New("115 返回空直链")
		}
		if item.PickCode != "" && !strings.EqualFold(item.PickCode, pickCode) {
			return nil, errors.New("115 返回的 pickcode 与请求不匹配")
		}
		return &DownloadLink{
			URL:      item.URL.URL,
			FileID:   fid,
			FileName: item.FileName,
			PickCode: pickCode,
		}, nil
	}
	return nil, errors.New("未获取到 115 直链")
}
