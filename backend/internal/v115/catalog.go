package v115

import "strings"

// AppOption 表示一个可用于 115 开放平台 PKCE 扫码授权的应用标识。
type AppOption struct {
	AppID   string `json:"app_id"`
	AppName string `json:"app_name"`
}

// BuiltInApps 提供常用且稳定的 115 开放平台内置 AppID 选项，同时支持用户填写自定义 AppID。
var BuiltInApps = []AppOption{
	{AppID: "100195181", AppName: "Infuse"},
	{AppID: "100195137", AppName: "VidHub播放器"},
	{AppID: "100195177", AppName: "CloudDrive2"},
	{AppID: "100195129", AppName: "飞牛私有云-挂载"},
	{AppID: "100195271", AppName: "飞牛私有云"},
	{AppID: "100195133", AppName: "恒星播放器"},
	{AppID: "100195135", AppName: "网易爆米花"},
	{AppID: "100195127", AppName: "蒙太奇播放器"},
	{AppID: "100195125", AppName: "媒体播放器"},
	{AppID: "100195199", AppName: "极空间"},
	{AppID: "100195193", AppName: "绿联云网盘工具"},
	{AppID: "100195161", AppName: "SenPlayer视频播放器"},
	{AppID: "100195183", AppName: "Forward新视界"},
	{AppID: "100195213", AppName: "当贝播放器"},
}

// LookupAppName 根据 AppID 查找内置应用名称，未命中时返回自定义名称或默认描述。
func LookupAppName(appID, customName string) string {
	appID = strings.TrimSpace(appID)
	customName = strings.TrimSpace(customName)
	if customName != "" {
		return customName
	}
	for _, item := range BuiltInApps {
		if item.AppID == appID {
			return item.AppName
		}
	}
	if appID != "" {
		return "自定义应用 (" + appID + ")"
	}
	return ""
}
