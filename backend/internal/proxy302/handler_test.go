package proxy302

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mediasync/internal/store"
	"mediasync/internal/v115"
)

func TestProxy302PlaybackInfoAndStreamRedirect(t *testing.T) {
	expUnix := time.Now().Add(1 * time.Hour).Unix()

	// 1. Mock 115 Server
	mock115 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/open/ufile/downurl" {
			ua := r.Header.Get("User-Agent")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true, "code": 0, "errno": 0,
				"data": map[string]any{
					"555": map[string]any{
						"file_name": "Avatar.mkv",
						"pick_code": "pcavatar",
						"url": map[string]any{
							"url": fmt.Sprintf("https://cdn.115cdn.net/Avatar.mkv?t=%d&client_ua=%s", expUnix, url.QueryEscape(ua)),
						},
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer mock115.Close()

	// 2. Mock Emby Upstream Server
	mockEmby := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(strings.ToLower(r.URL.Path), "/items/888/playbackinfo"):
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaSources": []map[string]any{
					{
						"Id":                   "ms888",
						"ItemId":               "888",
						"Path":                 "http://127.0.0.1:12333/115/url/video.mkv?pickcode=pcavatar&userid=u115",
						"SupportsDirectPlay":   false,
						"SupportsTranscoding":  true,
						"TranscodingUrl":       "/videos/888/master.m3u8",
						"MediaStreams": []map[string]any{
							{"Type": "Video", "Codec": "hevc", "Index": 0},
							{"Type": "Subtitle", "Codec": "ass", "Index": 2, "IsExternal": true, "DeliveryMethod": "Embed"},
						},
					},
				},
			})
		case strings.HasSuffix(strings.ToLower(r.URL.Path), "/items/999/playbackinfo"):
			// 本地磁盘媒体不应被 302 改写禁用转码
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaSources": []map[string]any{
					{
						"Id":                  "ms999",
						"Path":                "/mnt/nas/local_movie.mkv",
						"SupportsTranscoding": true,
						"TranscodingUrl":      "/videos/999/master.m3u8",
					},
				},
			})
		default:
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("proxied-to-emby"))
		}
	}))
	defer mockEmby.Close()

	// 3. 初始化 Store 与 AccountManager
	tmpDir := t.TempDir()
	st, err := store.Open(filepath.Join(tmpDir, "proxy.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()

	acc := &store.Account{
		Name:           "播放账号",
		AppID:          "100195181",
		UserID:         "u115",
		AccessToken:    "tok",
		RefreshToken:   "ref",
		TokenExpiresAt: time.Now().Add(2 * time.Hour).Unix(),
		Status:         store.AccountStatusAuthorized,
	}
	if err := st.CreateAccount(context.Background(), acc); err != nil {
		t.Fatalf("create account: %v", err)
	}

	mgr := v115.NewAccountManager(st, v115.NewLinkResolver())
	c, _, err := mgr.ClientForAccount(context.Background(), acc.ID)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	c.SetBaseURL(mock115.URL)

	embyURL, _ := url.Parse(mockEmby.URL)
	settings := store.DefaultSystemSettings()
	handler := newProxyHandler(embyURL, settings, st, mgr)
	proxySrv := httptest.NewServer(handler)
	defer proxySrv.Close()

	// 测试 A: STRM PlaybackInfo 改写直连并修正外挂字幕
	resp, err := http.Post(proxySrv.URL+"/emby/Items/888/PlaybackInfo?api_key=embytok", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("PlaybackInfo post failed: %v", err)
	}
	defer resp.Body.Close()

	var pbDoc struct {
		MediaSources []struct {
			SupportsDirectStream bool   `json:"SupportsDirectStream"`
			SupportsTranscoding  bool   `json:"SupportsTranscoding"`
			DirectStreamURL      string `json:"DirectStreamUrl"`
			MediaStreams         []struct {
				Type           string `json:"Type"`
				DeliveryMethod string `json:"DeliveryMethod"`
				DeliveryURL    string `json:"DeliveryUrl"`
			} `json:"MediaStreams"`
		} `json:"MediaSources"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&pbDoc); err != nil {
		t.Fatalf("decode PlaybackInfo: %v", err)
	}
	ms := pbDoc.MediaSources[0]
	if !ms.SupportsDirectStream || ms.SupportsTranscoding || !strings.Contains(ms.DirectStreamURL, "/videos/888/stream") {
		t.Fatalf("unexpected rewritten MediaSource: %+v", ms)
	}
	if ms.MediaStreams[1].DeliveryMethod != "External" || !strings.Contains(ms.MediaStreams[1].DeliveryURL, "/Subtitles/2/0/Stream.ass") {
		t.Fatalf("expected external subtitle rewrite, got %+v", ms.MediaStreams[1])
	}

	// 测试 B: 本地媒体 PlaybackInfo 保持原转码能力不改写
	localResp, err := http.Post(proxySrv.URL+"/emby/Items/999/PlaybackInfo?api_key=embytok", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("local PlaybackInfo failed: %v", err)
	}
	defer localResp.Body.Close()
	var localDoc struct {
		MediaSources []struct {
			SupportsTranscoding bool `json:"SupportsTranscoding"`
		} `json:"MediaSources"`
	}
	_ = json.NewDecoder(localResp.Body).Decode(&localDoc)
	if !localDoc.MediaSources[0].SupportsTranscoding {
		t.Fatal("local disk media must preserve SupportsTranscoding=true")
	}

	// 测试 C: /videos/888/stream 返回 307 直跳 115 CDN，且透传播放器 User-Agent
	noRedir := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	streamReq, _ := http.NewRequest(http.MethodGet, proxySrv.URL+"/videos/888/stream?MediaSourceId=ms888&Static=true&api_key=embytok", nil)
	streamReq.Header.Set("User-Agent", "AppleCoreMedia/Infuse-Direct")
	streamResp, err := noRedir.Do(streamReq)
	if err != nil {
		t.Fatalf("stream request failed: %v", err)
	}
	defer streamResp.Body.Close()

	if streamResp.StatusCode != http.StatusTemporaryRedirect {
		t.Fatalf("expected 307 redirect, got %d", streamResp.StatusCode)
	}
	loc := streamResp.Header.Get("Location")
	if !strings.HasPrefix(loc, "https://cdn.115cdn.net/Avatar.mkv") || !strings.Contains(loc, "AppleCoreMedia") {
		t.Fatalf("unexpected 307 Location: %s", loc)
	}
}
