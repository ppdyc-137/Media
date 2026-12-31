package strm

import (
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

var windowsReservedNames = map[string]struct{}{
	"CON": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
}

// SanitizeComponent 将单个远端目录名或文件名清洗为跨平台（Windows/Linux/NAS）安全的文件系统组件名。
// 原始 115 文件名中的字面 `/`、`\` 及 Windows 禁用字符转为全角符号，避免拆出非法子目录。
func SanitizeComponent(name string) string {
	if name == "" {
		return "_"
	}
	replacer := strings.NewReplacer(
		"/", "／",
		"\\", "＼",
		":", "：",
		"*", "＊",
		"?", "？",
		"\"", "＂",
		"<", "＜",
		">", "＞",
		"|", "｜",
	)
	cleaned := replacer.Replace(name)

	var b strings.Builder
	b.Grow(len(cleaned))
	for _, r := range cleaned {
		if unicode.IsControl(r) || r == 0 {
			continue
		}
		b.WriteRune(r)
	}
	res := strings.TrimRight(b.String(), " .")
	if res == "" || res == "." || res == ".." {
		return "_"
	}

	// 检查 Windows 保留设备名（如 CON、NUL.txt）
	stem := res
	if dot := strings.IndexByte(res, '.'); dot >= 0 {
		stem = res[:dot]
	}
	if _, reserved := windowsReservedNames[strings.ToUpper(stem)]; reserved {
		res = "_" + res
	}
	return res
}

// ReplaceExtWithStrm 将视频文件名替换为同名 .strm 文件名（清洗后再替换扩展名）。
func ReplaceExtWithStrm(remoteFileName string) string {
	safeName := SanitizeComponent(remoteFileName)
	ext := filepath.Ext(safeName)
	base := strings.TrimSuffix(safeName, ext)
	base = strings.TrimRight(base, " .")
	if base == "" {
		base = "_"
	}
	return base + ".strm"
}

// BuildStrmURL 构造写入 .strm 文件内部的播放直链跳转 URL。
// 路径保留原视频扩展名（如 /115/url/video.mkv），确保 Emby 与各类播放器正确识别容器格式。
func BuildStrmURL(baseURL, remoteFileName, pickCode, userID string) (string, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("无效的 STRM Base URL: %q", baseURL)
	}

	ext := strings.ToLower(filepath.Ext(remoteFileName))
	if ext == "" {
		ext = ".mp4"
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/115/url/video" + ext

	q := url.Values{}
	q.Set("pickcode", strings.TrimSpace(pickCode))
	if strings.TrimSpace(userID) != "" {
		q.Set("userid", strings.TrimSpace(userID))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Filter 封装视频后缀、最小体积与名称/正则排除规则。
type Filter struct {
	exts       map[string]struct{}
	minBytes   int64
	substrings []string
	regexps    []*regexp.Regexp
}

// NewFilter 编译同步目录的过滤规则。
// ExcludePatterns 支持 `re:<正则表达式>` 或不区分大小写的子串匹配。
func NewFilter(videoExts []string, minSizeMB int64, excludePatterns []string) *Filter {
	extMap := make(map[string]struct{}, len(videoExts))
	for _, ext := range videoExts {
		v := strings.ToLower(strings.TrimSpace(ext))
		if v == "" {
			continue
		}
		if !strings.HasPrefix(v, ".") {
			v = "." + v
		}
		extMap[v] = struct{}{}
	}

	minBytes := int64(0)
	if minSizeMB > 0 {
		minBytes = minSizeMB * 1024 * 1024
	}

	var subs []string
	var regs []*regexp.Regexp
	for _, raw := range excludePatterns {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(p), "re:") {
			expr := strings.TrimSpace(p[3:])
			if expr != "" {
				if re, err := regexp.Compile(expr); err == nil {
					regs = append(regs, re)
				}
			}
			continue
		}
		subs = append(subs, strings.ToLower(p))
	}

	return &Filter{
		exts:       extMap,
		minBytes:   minBytes,
		substrings: subs,
		regexps:    regs,
	}
}

// IsVideoExt 判断文件名是否命中允许的视频扩展名。
func (f *Filter) IsVideoExt(fileName string) bool {
	ext := strings.ToLower(filepath.Ext(fileName))
	if ext == "" {
		return false
	}
	_, ok := f.exts[ext]
	return ok
}

// TooSmall 判断视频体积是否低于最小体积阈值。
func (f *Filter) TooSmall(sizeBytes int64) bool {
	return f.minBytes > 0 && sizeBytes > 0 && sizeBytes < f.minBytes
}

// IsExcluded 判断单个文件或目录组件名是否命中排除规则。
func (f *Filter) IsExcluded(name string) bool {
	if name == "" {
		return false
	}
	lower := strings.ToLower(name)
	for _, sub := range f.substrings {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	for _, re := range f.regexps {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}
