package emby

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mediasync/internal/store"
)

func TestCoordinatorRefreshAndAutoExtractPipeline(t *testing.T) {
	var refreshed atomic.Bool
	var extracted atomic.Bool

	mockEmby := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.ToLower(r.URL.Path)
		switch {
		case strings.HasSuffix(p, "/items/lib1/refresh"):
			refreshed.Store(true)
			w.WriteHeader(http.StatusNoContent)

		case strings.HasSuffix(p, "/items"):
			w.Header().Set("Content-Type", "application/json")
			// 刷新触发后模拟 Emby 入库了一条尚未探测视频编码流的新电影
			var streams []map[string]any
			if extracted.Load() {
				streams = []map[string]any{{"Type": "Video", "Codec": "hevc", "Width": 3840, "Height": 2160}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"TotalRecordCount": 1,
				"Items": []map[string]any{
					{
						"Id":           "5001",
						"Name":         "Interstellar",
						"Type":         "Movie",
						"DateCreated":  time.Now().UTC().Format(time.RFC3339),
						"MediaStreams": streams,
					},
				},
			})

		case strings.HasSuffix(p, "/users"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{
					"Id":   "admin1",
					"Name": "admin",
					"Policy": map[string]any{
						"IsDisabled":          false,
						"EnableAllFolders":    true,
						"EnableMediaPlayback": true,
					},
				},
			})

		case strings.HasSuffix(p, "/items/5001/playbackinfo"):
			extracted.Store(true)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaSources": []map[string]any{
					{
						"Id": "ms5001",
						"MediaStreams": []map[string]any{
							{"Type": "Video", "Codec": "hevc", "Width": 3840, "Height": 2160},
							{"Type": "Audio", "Codec": "eac3"},
						},
					},
				},
			})

		default:
			http.NotFound(w, r)
		}
	}))
	defer mockEmby.Close()

	tmpDir := t.TempDir()
	st, err := store.Open(filepath.Join(tmpDir, "emby.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	cfg := store.DefaultSystemSettings()
	cfg.EmbyEnabled = true
	cfg.EmbyURL = mockEmby.URL
	cfg.EmbyAPIKey = "test_emby_key"
	cfg.RefreshAfterSync = true
	cfg.RefreshDebounceSec = 1
	cfg.AutoExtractMediaInfo = true
	cfg.PollAfterRefresh = true
	cfg.PollIntervalSec = 5
	cfg.PollMaxAttempts = 4
	if _, err := st.SaveSettings(context.Background(), cfg); err != nil {
		t.Fatalf("save settings: %v", err)
	}

	coord := NewCoordinator(st, nil)
	coord.Start()
	defer coord.Stop()

	if err := coord.TriggerImmediateRefresh(context.Background(), "lib1", "电影库"); err != nil {
		t.Fatalf("TriggerImmediateRefresh failed: %v", err)
	}
	if !refreshed.Load() {
		t.Fatal("expected Emby Refresh API to be called")
	}

	// 等待后台主动轮询发现新入库条目并完成 PlaybackInfo 提取
	deadline := time.Now().Add(14 * time.Second)
	var completed *store.MediaTask
	for time.Now().Before(deadline) {
		tasks, _ := st.ListMediaTasks(context.Background(), 10)
		if len(tasks) > 0 && tasks[0].Status == store.MediaTaskCompleted {
			completed = &tasks[0]
			break
		}
		time.Sleep(300 * time.Millisecond)
	}

	if completed == nil {
		t.Fatal("expected MediaTask to complete via post-refresh active polling")
	}
	if completed.CodecInfo != "HEVC 3840x2160 / EAC3" {
		t.Fatalf("unexpected CodecInfo: %q", completed.CodecInfo)
	}
}
