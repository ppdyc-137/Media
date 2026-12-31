package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestSyncPathCreateAndUpdateAndLegacyColumnUpgrade(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	// 1. 使用旧版无 column 标签的结构体由 GORM AutoMigrate 真实生成旧表（remote_c_id）及数据
	type legacySyncPath struct {
		ID              uint   `gorm:"primaryKey"`
		Name            string `gorm:"size:128;not null"`
		AccountID       uint   `gorm:"index;not null"`
		RemoteCID       string `gorm:"size:64;not null"`
		RemotePath      string `gorm:"type:text;not null"`
		LocalDir        string `gorm:"type:text;not null"`
		EmbyLibraryID   string `gorm:"size:64"`
		EmbyLibraryName string `gorm:"size:128"`
		VideoExtsJSON   string `gorm:"column:video_exts;type:text"`
		ExcludeJSON     string `gorm:"column:exclude_patterns;type:text"`
		MinSizeMB       int64  `gorm:"default:10"`
		CleanEmptyDirs  bool   `gorm:"default:true"`
		CronExpr        string `gorm:"size:64"`
		CronEnabled     bool   `gorm:"default:false"`
		LastSyncAt      int64
		CreatedAt       int64 `gorm:"autoCreateTime"`
		UpdatedAt       int64 `gorm:"autoUpdateTime"`
	}
	rawDB, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	if err := rawDB.Table("sync_paths").AutoMigrate(&legacySyncPath{}); err != nil {
		t.Fatalf("legacy automigrate: %v", err)
	}
	seed := legacySyncPath{
		Name:       "电影",
		AccountID:  1,
		RemoteCID:  "12345",
		RemotePath: "/电影",
		LocalDir:   `D:\strm\movies`,
	}
	if err := rawDB.Table("sync_paths").Create(&seed).Error; err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}
	sqlRaw, _ := rawDB.DB()
	_ = sqlRaw.Close()

	// 2. 使用 Open 打开，验证自动将 remote_c_id 重命名为 remote_cid 并保留数据
	st, err := Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open failed: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	existing, err := st.GetSyncPath(ctx, 1)
	if err != nil {
		t.Fatalf("GetSyncPath failed: %v", err)
	}
	if existing.RemoteCID != "12345" {
		t.Fatalf("expected migrated RemoteCID=12345, got %q", existing.RemoteCID)
	}

	// 3. 验证编辑保存 (UpdateSyncPath) 不再报 no such column: remote_cid
	existing.RemoteCID = "67890"
	existing.RemotePath = "/影视/新电影"
	existing.CronEnabled = true
	existing.CronExpr = "0 */2 * * *"
	if err := st.UpdateSyncPath(ctx, existing); err != nil {
		t.Fatalf("UpdateSyncPath failed: %v", err)
	}

	reloaded, err := st.GetSyncPath(ctx, 1)
	if err != nil {
		t.Fatalf("reload SyncPath failed: %v", err)
	}
	if reloaded.RemoteCID != "67890" || reloaded.RemotePath != "/影视/新电影" || !reloaded.CronEnabled {
		t.Fatalf("unexpected reloaded SyncPath: %+v", reloaded)
	}

	// 4. 验证新建同步目录同样正常工作
	created := &SyncPath{
		Name:       "剧集",
		AccountID:  1,
		RemoteCID:  "999",
		RemotePath: "/剧集",
		LocalDir:   `D:\strm\tv`,
	}
	if err := st.CreateSyncPath(ctx, created); err != nil {
		t.Fatalf("CreateSyncPath failed: %v", err)
	}
	if created.ID == 0 {
		t.Fatal("expected non-zero ID on created SyncPath")
	}
}
