package store

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Store 封装 SQLite 数据库连接与领域数据访问。
type Store struct {
	db *gorm.DB
}

// Open 初始化纯 Go SQLite 数据库（启用 WAL 与单连接串行写，消除 database is locked）。
func Open(dbPath string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		return nil, fmt.Errorf("创建数据目录失败: %w", err)
	}

	dsn := fmt.Sprintf("%s?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(ON)", dbPath)
	gdb, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		return nil, fmt.Errorf("打开 SQLite 失败: %w", err)
	}

	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, fmt.Errorf("获取底层数据库连接失败: %w", err)
	}
	// SQLite 单写连接可彻底避免高并发写事务冲突锁库。
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(0)

	if err := migrateLegacyColumns(gdb); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("数据库旧列兼容迁移失败: %w", err)
	}

	if err := gdb.AutoMigrate(
		&Account{},
		&SyncPath{},
		&SyncFile{},
		&SyncRun{},
		&SystemSettings{},
		&MediaTask{},
	); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("数据库表结构迁移失败: %w", err)
	}

	s := &Store{db: gdb}
	if err := s.ensureDefaultSettings(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	if err := s.recoverInterruptedTasks(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return s, nil
}

// Close 关闭数据库连接。
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	sqlDB, err := s.db.DB()
	if err != nil {
		return err
	}
	return sqlDB.Close()
}

// DB 返回底层 GORM 实例（仅供内部复杂事务使用）。
func (s *Store) DB() *gorm.DB {
	return s.db
}

func (s *Store) ensureDefaultSettings() error {
	var count int64
	if err := s.db.Model(&SystemSettings{}).Where("id = 1").Count(&count).Error; err != nil {
		return fmt.Errorf("检查默认系统配置失败: %w", err)
	}
	if count > 0 {
		return nil
	}
	defaults := DefaultSystemSettings()
	if err := s.db.Create(&defaults).Error; err != nil {
		return fmt.Errorf("初始化默认系统配置失败: %w", err)
	}
	return nil
}

// recoverInterruptedTasks 在进程启动时修复上次异常退出遗留的 running 状态。
func (s *Store) recoverInterruptedTasks() error {
	now := time.Now().Unix()
	if err := s.db.Model(&SyncRun{}).
		Where("status = ?", SyncStatusRunning).
		Updates(map[string]any{
			"status":        SyncStatusFailed,
			"error_message": "服务重启，上次运行中断",
			"finished_at":   now,
		}).Error; err != nil {
		return fmt.Errorf("恢复中断的同步记录失败: %w", err)
	}

	if err := s.db.Model(&MediaTask{}).
		Where("status = ?", MediaTaskRunning).
		Updates(map[string]any{
			"status":     MediaTaskPending,
			"updated_at": now,
		}).Error; err != nil {
		return fmt.Errorf("恢复中断的媒体提取任务失败: %w", err)
	}
	return nil
}

// migrateLegacyColumns 将早期 GORM 默认推导生成的 remote_c_id 列平滑重命名为 remote_cid。
func migrateLegacyColumns(gdb *gorm.DB) error {
	if !gdb.Migrator().HasTable("sync_paths") {
		return nil
	}
	type pragmaCol struct {
		Name string `gorm:"column:name"`
	}
	var cols []pragmaCol
	if err := gdb.Raw("PRAGMA table_info(sync_paths)").Scan(&cols).Error; err != nil {
		return err
	}
	hasOld, hasNew := false, false
	for _, c := range cols {
		switch c.Name {
		case "remote_c_id":
			hasOld = true
		case "remote_cid":
			hasNew = true
		}
	}
	if hasOld && !hasNew {
		return gdb.Exec("ALTER TABLE sync_paths RENAME COLUMN remote_c_id TO remote_cid").Error
	}
	return nil
}
