package v115

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestComputeSafeExpiry(t *testing.T) {
	now := time.Unix(1700000000, 0)
	maxTTL := 10 * time.Minute

	// 1) t 远大于 15 分钟 -> 取 maxTTL (now + 10m)
	farURL := fmt.Sprintf("https://cdn.115cdn.net/video.mkv?t=%d&f=1", now.Add(2*time.Hour).Unix())
	exp := ComputeSafeExpiry(farURL, now, maxTTL)
	if !exp.Equal(now.Add(maxTTL)) {
		t.Fatalf("expected cap expiry %v, got %v", now.Add(maxTTL), exp)
	}

	// 2) t 仅剩 7 分钟 -> 取 t - 5m (即 now + 2m)
	nearURL := fmt.Sprintf("https://cdn.115cdn.net/video.mkv?t=%d&f=1", now.Add(7*time.Minute).Unix())
	exp = ComputeSafeExpiry(nearURL, now, maxTTL)
	if !exp.Equal(now.Add(2 * time.Minute)) {
		t.Fatalf("expected t-5m expiry %v, got %v", now.Add(2*time.Minute), exp)
	}

	// 3) t 仅剩 4 分钟（已进入 5 分钟安全窗口）-> 禁止缓存（零值）
	unsafeURL := fmt.Sprintf("https://cdn.115cdn.net/video.mkv?t=%d&f=1", now.Add(4*time.Minute).Unix())
	exp = ComputeSafeExpiry(unsafeURL, now, maxTTL)
	if !exp.IsZero() {
		t.Fatalf("expected zero expiry inside 5m safety window, got %v", exp)
	}
}

func TestIsRefreshTokenDead(t *testing.T) {
	if !IsRefreshTokenDead(&APIError{Code: CodeRefreshTokenExpired}) {
		t.Fatal("expected 40140119 to be dead")
	}
	if !IsRefreshTokenDead(&APIError{Code: CodeRefreshTokenInvalid}) {
		t.Fatal("expected 40140116 to be dead")
	}
	if IsRefreshTokenDead(&APIError{Code: CodeRefreshTooFrequent}) {
		t.Fatal("40140117 rate limit must NOT be treated as dead refresh_token")
	}
	if IsRefreshTokenDead(&APIError{Code: CodeTokenRefreshFail}) {
		t.Fatal("40140121 transient failure must NOT be treated as dead refresh_token")
	}
}

func TestLinkResolverSingleflightAndUAIsolation(t *testing.T) {
	var upstreamCalls atomic.Int32
	expUnix := time.Now().Add(1 * time.Hour).Unix()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/open/ufile/downurl" {
			http.NotFound(w, r)
			return
		}
		upstreamCalls.Add(1)
		time.Sleep(30 * time.Millisecond)
		ua := r.Header.Get("User-Agent")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"code":  0,
			"errno": 0,
			"data": map[string]any{
				"999": map[string]any{
					"file_name": "movie.mkv",
					"pick_code": "pc123",
					"url": map[string]any{
						"url": fmt.Sprintf("https://cdn.115cdn.net/movie.mkv?t=%d&ua=%s", expUnix, ua),
					},
				},
			},
		})
	}))
	defer srv.Close()

	client := NewClient(Credentials{AppID: "100195181", AccessToken: "tok"})
	client.SetBaseURL(srv.URL)
	resolver := NewLinkResolver()

	// 并发 5 个相同 UA 请求 -> 应通过 singleflight 合并为 1 次上游调用
	var wg sync.WaitGroup
	results := make([]string, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			u, _, err := resolver.Resolve(context.Background(), client, "pc123", "Infuse/8.0", 10*time.Minute, false)
			if err != nil {
				t.Errorf("resolve failed: %v", err)
				return
			}
			results[idx] = u
		}(i)
	}
	wg.Wait()

	if got := upstreamCalls.Load(); got != 1 {
		t.Fatalf("expected 1 upstream call via singleflight, got %d", got)
	}
	for i := 1; i < len(results); i++ {
		if results[i] != results[0] {
			t.Fatalf("mismatched singleflight URL: %s vs %s", results[i], results[0])
		}
	}

	// 不同 UA 必须隔离缓存，重新向上游申请绑定该 UA 的签名链接
	u2, hit, err := resolver.Resolve(context.Background(), client, "pc123", "VidHub/1.5", 10*time.Minute, false)
	if err != nil {
		t.Fatalf("second UA resolve failed: %v", err)
	}
	if hit {
		t.Fatal("different UA must not hit previous UA's cache")
	}
	if u2 == results[0] {
		t.Fatal("different UA returned identical signed URL")
	}
	if got := upstreamCalls.Load(); got != 2 {
		t.Fatalf("expected 2 upstream calls total, got %d", got)
	}
}
