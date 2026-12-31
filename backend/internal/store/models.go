package store

import (
	"encoding/json"
	"strings"
)

const (
	AccountStatusUnauthorized = "unauthorized"
	AccountStatusAuthorized   = "authorized"
	AccountStatusExpired      = "expired"
)

const (
	SyncStatusRunning   = "running"
	SyncStatusCompleted = "completed"
	SyncStatusFailed    = "failed"
	SyncStatusCancelled = "cancelled"
)

const (
	MediaTaskPending   = "pending"
	MediaTaskRunning   = "running"
	MediaTaskCompleted = "completed"
	MediaTaskFailed    = "failed"
)

// DefaultVideoExtensions 默认参与生成 STRM 的视频扩展名。
var DefaultVideoExtensions = []string{
	".mp4", ".mkv", ".avi", ".ts", ".m2ts", ".mov",
	".wmv", ".flv", ".iso", ".webm", ".rmvb", ".mpg", ".mpeg",
}

// Account 保存 115 网盘账号及旋转访问凭证。
// AccessToken 与 RefreshToken 禁止直接序列化到前端响应。
type Account struct {
	ID             uint   `gorm:"primaryKey" json:"id"`
	Name           string `gorm:"size:128;uniqueIndex;not null" json:"name"`
	AppID          string `gorm:"size:64;not null" json:"app_id"`
	AppName        string `gorm:"size:128" json:"app_name"`
	UserID         string `gorm:"size:64;index" json:"user_id"`
	Username       string `gorm:"size:128" json:"username"`
	AccessToken    string `gorm:"type:text" json:"-"`
	RefreshToken   string `gorm:"type:text" json:"-"`
	TokenExpiresAt int64  `json:"token_expires_at"`
	Status         string `gorm:"size:32;not null;default:unauthorized" json:"status"`
	LastError      string `gorm:"type:text" json:"last_error"`
	CreatedAt      int64  `gorm:"autoCreateTime" json:"created_at"`
	UpdatedAt      int64  `gorm:"autoUpdateTime" json:"updated_at"`
}

// AccountView 是面向前端的安全账号视图，隐藏敏感 Token 明文。
type AccountView struct {
	Account
	HasToken bool `json:"has_token"`
}

// View 转换为安全展示视图。
func (a Account) View() AccountView {
	return AccountView{
		Account:  a,
		HasToken: strings.TrimSpace(a.AccessToken) != "" || strings.TrimSpace(a.RefreshToken) != "",
	}
}

// SyncPath 保存一条 115 目录到本地 STRM 目录的同步规则。
type SyncPath struct {
	ID              uint   `gorm:"primaryKey" json:"id"`
	Name            string `gorm:"column:name;size:128;not null" json:"name"`
	AccountID       uint   `gorm:"column:account_id;index;not null" json:"account_id"`
	RemoteCID       string `gorm:"column:remote_cid;size:64;not null" json:"remote_cid"`
	RemotePath      string `gorm:"column:remote_path;type:text;not null" json:"remote_path"`
	LocalDir        string `gorm:"column:local_dir;type:text;not null" json:"local_dir"`
	EmbyLibraryID   string `gorm:"column:emby_library_id;size:64" json:"emby_library_id"`
	EmbyLibraryName string `gorm:"column:emby_library_name;size:128" json:"emby_library_name"`
	VideoExtsJSON   string `gorm:"column:video_exts;type:text" json:"-"`
	ExcludeJSON     string `gorm:"column:exclude_patterns;type:text" json:"-"`
	MinSizeMB       int64  `gorm:"column:min_size_mb;default:10" json:"min_size_mb"`
	CleanEmptyDirs  bool   `gorm:"column:clean_empty_dirs;default:true" json:"clean_empty_dirs"`
	CronExpr        string `gorm:"column:cron_expr;size:64" json:"cron_expr"`
	CronEnabled     bool   `gorm:"column:cron_enabled;default:false" json:"cron_enabled"`
	LastSyncAt      int64  `gorm:"column:last_sync_at" json:"last_sync_at"`
	CreatedAt       int64  `gorm:"column:created_at;autoCreateTime" json:"created_at"`
	UpdatedAt       int64  `gorm:"column:updated_at;autoUpdateTime" json:"updated_at"`

	VideoExts       []string `gorm:"-" json:"video_exts"`
	ExcludePatterns []string `gorm:"-" json:"exclude_patterns"`
}

// Hydrate 将数据库中的 JSON 字符串反序列化为切片字段。
func (p *SyncPath) Hydrate() {
	p.VideoExts = decodeStringSlice(p.VideoExtsJSON, DefaultVideoExtensions)
	p.ExcludePatterns = decodeStringSlice(p.ExcludeJSON, nil)
}

// PrepareForSave 将切片字段规范化编码为 JSON 字符串。
func (p *SyncPath) PrepareForSave() {
	exts := normalizeExtensions(p.VideoExts)
	if len(exts) == 0 {
		exts = DefaultVideoExtensions
	}
	p.VideoExts = exts
	p.VideoExtsJSON = encodeStringSlice(exts)

	excludes := normalizePatterns(p.ExcludePatterns)
	p.ExcludePatterns = excludes
	p.ExcludeJSON = encodeStringSlice(excludes)
}

// SyncFile 是已生成 STRM 文件的本地账本，用于增量比对、缺项清理与 PickCode 反查账号。
type SyncFile struct {
	ID            uint   `gorm:"primaryKey" json:"id"`
	SyncPathID    uint   `gorm:"uniqueIndex:idx_sync_path_file;index;not null" json:"sync_path_id"`
	AccountID     uint   `gorm:"index;not null" json:"account_id"`
	FileID        string `gorm:"size:64;uniqueIndex:idx_sync_path_file;not null" json:"file_id"`
	ParentID      string `gorm:"size:64" json:"parent_id"`
	PickCode      string `gorm:"size:64;index;not null" json:"pick_code"`
	RemoteName    string `gorm:"type:text;not null" json:"remote_name"`
	RemotePath    string `gorm:"type:text;not null" json:"remote_path"`
	FileSize      int64  `json:"file_size"`
	Sha1          string `gorm:"size:64" json:"sha1"`
	ModifiedAt    int64  `json:"modified_at"`
	LocalStrmPath string `gorm:"type:text;index;not null" json:"local_strm_path"`
	UpdatedAt     int64  `gorm:"autoUpdateTime" json:"updated_at"`
}

// SyncRun 记录单次 STRM 同步执行状态、统计与运行日志。
type SyncRun struct {
	ID           uint   `gorm:"primaryKey" json:"id"`
	SyncPathID   uint   `gorm:"index;not null" json:"sync_path_id"`
	SyncPathName string `gorm:"size:128" json:"sync_path_name"`
	Trigger      string `gorm:"size:32;not null" json:"trigger"`
	Status       string `gorm:"size:32;index;not null" json:"status"`
	ScannedCount int    `json:"scanned_count"`
	AddedCount   int    `json:"added_count"`
	UpdatedCount int    `json:"updated_count"`
	DeletedCount int    `json:"deleted_count"`
	SkippedCount int    `json:"skipped_count"`
	ErrorMessage string `gorm:"type:text" json:"error_message"`
	Logs         string `gorm:"type:text" json:"logs,omitempty"`
	StartedAt    int64  `gorm:"index" json:"started_at"`
	FinishedAt   int64  `json:"finished_at"`
}

// SystemSettings 保存全局 STRM、Emby 联动与 Emby 302 代理配置（固定单行 ID=1）。
type SystemSettings struct {
	ID                     uint   `gorm:"primaryKey" json:"id"`
	StrmBaseURL            string `gorm:"size:256;not null" json:"strm_base_url"`
	GlobalCron             string `gorm:"size:64" json:"global_cron"`
	LinkCacheTTLMinutes    int    `gorm:"default:10" json:"link_cache_ttl_minutes"`
	CheckLinkHEAD          bool   `gorm:"default:false" json:"check_link_head"`
	EmbyEnabled            bool   `gorm:"default:false" json:"emby_enabled"`
	EmbyURL                string `gorm:"size:256" json:"emby_url"`
	EmbyAPIKey             string `gorm:"size:256" json:"emby_api_key"`
	RefreshAfterSync       bool   `gorm:"default:true" json:"refresh_after_sync"`
	RefreshDebounceSec     int    `gorm:"default:10" json:"refresh_debounce_sec"`
	AutoExtractMediaInfo   bool   `gorm:"default:true" json:"auto_extract_media_info"`
	PollAfterRefresh       bool   `gorm:"default:true" json:"poll_after_refresh"`
	PollIntervalSec        int    `gorm:"default:15" json:"poll_interval_sec"`
	PollMaxAttempts        int    `gorm:"default:12" json:"poll_max_attempts"`
	WebhookSecret          string `gorm:"size:128" json:"webhook_secret"`
	Proxy302Enabled        bool   `gorm:"default:false" json:"proxy_302_enabled"`
	Proxy302ListenAddr     string `gorm:"size:64;default::8095" json:"proxy_302_listen_addr"`
	LocalPrefixesJSON      string `gorm:"column:local_media_prefixes;type:text" json:"-"`
	UpdatedAt              int64  `gorm:"autoUpdateTime" json:"updated_at"`

	LocalMediaPrefixes []string `gorm:"-" json:"local_media_prefixes"`
}

// DefaultSystemSettings 返回开箱即用的默认配置。
func DefaultSystemSettings() SystemSettings {
	s := SystemSettings{
		ID:                   1,
		StrmBaseURL:          "http://127.0.0.1:12333",
		GlobalCron:           "",
		LinkCacheTTLMinutes:  10,
		CheckLinkHEAD:        false,
		EmbyEnabled:          false,
		RefreshAfterSync:     true,
		RefreshDebounceSec:   10,
		AutoExtractMediaInfo: true,
		PollAfterRefresh:     true,
		PollIntervalSec:      15,
		PollMaxAttempts:      12,
		Proxy302Enabled:      false,
		Proxy302ListenAddr:   ":8095",
	}
	s.PrepareForSave()
	return s
}

// Hydrate 反序列化 JSON 字段并修补边界默认值。
func (s *SystemSettings) Hydrate() {
	s.LocalMediaPrefixes = decodeStringSlice(s.LocalPrefixesJSON, nil)
	if s.LinkCacheTTLMinutes <= 0 {
		s.LinkCacheTTLMinutes = 10
	}
	if s.RefreshDebounceSec <= 0 {
		s.RefreshDebounceSec = 10
	}
	if s.PollIntervalSec < 5 {
		s.PollIntervalSec = 15
	}
	if s.PollMaxAttempts <= 0 {
		s.PollMaxAttempts = 12
	}
	if strings.TrimSpace(s.Proxy302ListenAddr) == "" {
		s.Proxy302ListenAddr = ":8095"
	}
	if strings.TrimSpace(s.StrmBaseURL) == "" {
		s.StrmBaseURL = "http://127.0.0.1:12333"
	}
}

// PrepareForSave 规范化配置并编码 JSON 字段。
func (s *SystemSettings) PrepareForSave() {
	s.ID = 1
	s.StrmBaseURL = strings.TrimRight(strings.TrimSpace(s.StrmBaseURL), "/")
	s.EmbyURL = strings.TrimRight(strings.TrimSpace(s.EmbyURL), "/")
	s.EmbyAPIKey = strings.TrimSpace(s.EmbyAPIKey)
	s.GlobalCron = strings.TrimSpace(s.GlobalCron)
	s.Proxy302ListenAddr = strings.TrimSpace(s.Proxy302ListenAddr)
	s.LocalMediaPrefixes = normalizePatterns(s.LocalMediaPrefixes)
	s.LocalPrefixesJSON = encodeStringSlice(s.LocalMediaPrefixes)
	s.Hydrate()
}

// MediaTask 记录 Emby 条目媒体信息提取（PlaybackInfo）队列任务。
type MediaTask struct {
	ID         uint   `gorm:"primaryKey" json:"id"`
	EmbyItemID string `gorm:"size:64;index;not null" json:"emby_item_id"`
	ItemName   string `gorm:"size:256" json:"item_name"`
	ItemType   string `gorm:"size:32" json:"item_type"`
	LibraryID  string `gorm:"size:64" json:"library_id"`
	Source     string `gorm:"size:32;not null" json:"source"`
	Status     string `gorm:"size:32;index;not null" json:"status"`
	CodecInfo  string `gorm:"size:256" json:"codec_info"`
	Attempts   int    `json:"attempts"`
	LastError  string `gorm:"type:text" json:"last_error"`
	CreatedAt  int64  `gorm:"autoCreateTime;index" json:"created_at"`
	UpdatedAt  int64  `gorm:"autoUpdateTime" json:"updated_at"`
	FinishedAt int64  `json:"finished_at"`
}

func decodeStringSlice(raw string, fallback []string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		if fallback == nil {
			return []string{}
		}
		out := make([]string, len(fallback))
		copy(out, fallback)
		return out
	}
	var list []string
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		if fallback == nil {
			return []string{}
		}
		out := make([]string, len(fallback))
		copy(out, fallback)
		return out
	}
	if list == nil {
		return []string{}
	}
	return list
}

func encodeStringSlice(list []string) string {
	if len(list) == 0 {
		return "[]"
	}
	b, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(b)
}

func normalizeExtensions(exts []string) []string {
	seen := make(map[string]struct{}, len(exts))
	out := make([]string, 0, len(exts))
	for _, ext := range exts {
		v := strings.ToLower(strings.TrimSpace(ext))
		if v == "" {
			continue
		}
		if !strings.HasPrefix(v, ".") {
			v = "." + v
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func normalizePatterns(patterns []string) []string {
	seen := make(map[string]struct{}, len(patterns))
	out := make([]string, 0, len(patterns))
	for _, p := range patterns {
		v := strings.TrimSpace(p)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
