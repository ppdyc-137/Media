package config

import (
	"os"
	"path/filepath"
	"strings"
)

// Config 保存服务启动所需的基础环境配置；业务配置统一存储在 SQLite 中并支持 Web 热更新。
type Config struct {
	ListenAddr string
	DataDir    string
	WebDistDir string
}

// Load 从环境变量读取基础启动配置，未设置时使用合理默认值。
func Load() Config {
	addr := strings.TrimSpace(os.Getenv("MEDIASYNC_ADDR"))
	if addr == "" {
		addr = ":12333"
	}

	dataDir := strings.TrimSpace(os.Getenv("MEDIASYNC_DATA_DIR"))
	if dataDir == "" {
		dataDir = "./data"
	}

	webDist := strings.TrimSpace(os.Getenv("MEDIASYNC_WEB_DIR"))
	if webDist == "" {
		webDist = "./web_dist"
	}

	return Config{
		ListenAddr: addr,
		DataDir:    filepath.Clean(dataDir),
		WebDistDir: filepath.Clean(webDist),
	}
}

// DBPath 返回 SQLite 数据库文件路径。
func (c Config) DBPath() string {
	return filepath.Join(c.DataDir, "mediasync.db")
}
