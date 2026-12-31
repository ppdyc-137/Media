package strm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediasync/internal/store"
	"mediasync/internal/v115"
)

func TestSanitizeAndReplaceExt(t *testing.T) {
	if got := SanitizeComponent(`AC/DC: Live*2026?`); got != "AC／DC： Live＊2026？" {
		t.Fatalf("unexpected sanitized name: %q", got)
	}
	if got := ReplaceExtWithStrm("CON.mkv"); got != "_CON.strm" {
		t.Fatalf("expected Windows reserved name protection, got %q", got)
	}
	u, err := BuildStrmURL("http://192.168.1.10:12333/", "Avatar.2009.mkv", "abc123pc", "889900")
	if err != nil {
		t.Fatalf("BuildStrmURL error: %v", err)
	}
	if u != "http://192.168.1.10:12333/115/url/video.mkv?pickcode=abc123pc&userid=889900" {
		t.Fatalf("unexpected STRM URL: %s", u)
	}
}

func TestEngineEndToEndSyncAndCleanup(t *testing.T) {
	var secondPhase atomic.Bool

	// Mock 115 OpenAPI Server
	mock115 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/folder/get_info":
			fid := r.URL.Query().Get("file_id")
			switch fid {
			case "100":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true, "code": 0, "errno": 0,
					"data": map[string]any{
						"file_id": "100", "file_name": "电影库", "file_category": "0",
						"paths": []map[string]any{{"file_id": "0", "file_name": "根目录"}},
					},
				})
			case "200":
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true, "code": 0, "errno": 0,
					"data": map[string]any{
						"file_id": "200", "file_name": "科幻/大片", "file_category": "0",
						"paths": []map[string]any{
							{"file_id": "0", "file_name": "根目录"},
							{"file_id": "100", "file_name": "电影库"},
						},
					},
				})
			default:
				http.NotFound(w, r)
			}
		case "/open/ufile/files":
			items := []map[string]any{
				{
					"fid": "1001", "pid": "200", "fc": "1",
					"fn": "Dune.Part.Two.2024.mkv", "pc": "pcdune2",
					"fs": 50 * 1024 * 1024, "upt": 1700001000,
				},
				{
					// Sample 文件应被排除规则跳过
					"fid": "1002", "pid": "200", "fc": "1",
					"fn": "Dune-sample.mkv", "pc": "pcsample",
					"fs": 50 * 1024 * 1024, "upt": 1700001000,
				},
			}
			if !secondPhase.Load() {
				items = append(items, map[string]any{
					"fid": "1003", "pid": "100", "fc": "1",
					"fn": "OldMovie.mp4", "pc": "pcold",
					"fs": 80 * 1024 * 1024, "upt": 1700000500,
				})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "code": 0, "errno": 0,
				"count": len(items),
				"path":  []map[string]any{{"cid": 0, "name": "根目录"}, {"cid": 100, "name": "电影库"}},
				"data":  items,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer mock115.Close()

	tmpDir := t.TempDir()
	st, err := store.Open(filepath.Join(tmpDir, "test.db"))
	if err != nil {
		t.Fatalf("open store failed: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	acc := &store.Account{
		Name:           "主账号",
		AppID:          "100195181",
		UserID:         "u115",
		AccessToken:    "valid_access",
		RefreshToken:   "valid_refresh",
		TokenExpiresAt: time.Now().Add(2 * time.Hour).Unix(),
		Status:         store.AccountStatusAuthorized,
	}
	if err := st.CreateAccount(ctx, acc); err != nil {
		t.Fatalf("create account: %v", err)
	}

	mgr := v115.NewAccountManager(st, v115.NewLinkResolver())
	c, _, err := mgr.ClientForAccount(ctx, acc.ID)
	if err != nil {
		t.Fatalf("client for account: %v", err)
	}
	c.SetBaseURL(mock115.URL)

	strmOutDir := filepath.Join(tmpDir, "strm_out")
	sp := &store.SyncPath{
		Name:            "115电影",
		AccountID:       acc.ID,
		RemoteCID:       "100",
		RemotePath:      "/电影库",
		LocalDir:        strmOutDir,
		VideoExts:       []string{".mkv", ".mp4"},
		ExcludePatterns: []string{"sample"},
		MinSizeMB:       10,
		CleanEmptyDirs:  true,
	}
	if err := st.CreateSyncPath(ctx, sp); err != nil {
		t.Fatalf("create sync path: %v", err)
	}

	engine := NewEngine(st, mgr)

	// 第 1 轮同步：新增 2 个 STRM，跳过 1 个 sample
	sum1, err := engine.RunSync(ctx, sp.ID, "manual")
	if err != nil {
		t.Fatalf("first sync failed: %v", err)
	}
	if sum1.AddedCount != 2 || sum1.SkippedCount != 1 || sum1.DeletedCount != 0 {
		t.Fatalf("unexpected first summary: %+v", sum1)
	}

	duneStrm := filepath.Join(strmOutDir, "科幻／大片", "Dune.Part.Two.2024.strm")
	rawBytes, err := os.ReadFile(duneStrm)
	if err != nil {
		t.Fatalf("expected dune strm at %s: %v", duneStrm, err)
	}
	if !strings.Contains(string(rawBytes), "pickcode=pcdune2") || !strings.Contains(string(rawBytes), "userid=u115") {
		t.Fatalf("unexpected strm content: %s", string(rawBytes))
	}

	// 第 2 轮无变化重跑：幂等不写盘，Added=0, Updated=0, Deleted=0
	sum2, err := engine.RunSync(ctx, sp.ID, "manual")
	if err != nil {
		t.Fatalf("second sync failed: %v", err)
	}
	if sum2.Changed() {
		t.Fatalf("expected zero changes on idempotent rerun, got %+v", sum2)
	}

	// 第 3 轮远端删除 OldMovie.mp4：自动清理本地 OldMovie.strm 及对应账本
	secondPhase.Store(true)
	sum3, err := engine.RunSync(ctx, sp.ID, "manual")
	if err != nil {
		t.Fatalf("third sync failed: %v", err)
	}
	if sum3.DeletedCount != 1 {
		t.Fatalf("expected 1 deleted strm, got %+v", sum3)
	}
	if _, err := os.Stat(filepath.Join(strmOutDir, "OldMovie.strm")); !os.IsNotExist(err) {
		t.Fatalf("expected OldMovie.strm to be removed")
	}
}
