package v115

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"
)

const (
	OpenAPIBaseURL  = "https://proapi.115.com"
	PassportBaseURL = "https://passportapi.115.com"
	QRCodeStatusURL = "https://qrcodeapi.115.com/get/status/"
	DefaultUA       = "MediaSync/1.0"

	// 115 OpenAPI 错误码
	CodeAccessAuthInvalid   = 40140124
	CodeAccessTokenExpired  = 40140125
	CodeAccessTokenAuthFail = 40140126

	CodeRefreshFormatInvalid = 40140114
	CodeRefreshSignInvalid   = 40140115
	CodeRefreshTokenInvalid  = 40140116
	CodeRefreshTooFrequent   = 40140117
	CodeRefreshTokenExpired  = 40140119
	CodeRefreshCheckFailed   = 40140120
	CodeTokenRefreshFail     = 40140121

	CodeRequestMaxLimit  = 770004
	CodeRequestRateLimit = 406
)

// APIError 表示 115 接口返回的结构化业务或 HTTP 错误。
type APIError struct {
	HTTPStatus int
	Code       int
	Errno      int
	Message    string
}

func (e *APIError) Error() string {
	msg := strings.TrimSpace(e.Message)
	if msg == "" {
		msg = "115 接口调用失败"
	}
	if e.Code != 0 || e.Errno != 0 {
		return fmt.Sprintf("%s (code=%d, errno=%d)", msg, e.Code, e.Errno)
	}
	if e.HTTPStatus != 0 {
		return fmt.Sprintf("%s (HTTP %d)", msg, e.HTTPStatus)
	}
	return msg
}

// EffectiveCode 返回非零业务错误码。
func (e *APIError) EffectiveCode() int {
	if e.Code != 0 {
		return e.Code
	}
	return e.Errno
}

// IsRefreshTokenDead 判断错误是否明确代表 refresh_token 永久失效（必须重新扫码授权）。
// 网络抖动、超时、40140117（频控）和 40140121（临时失败）均返回 false，严禁清空本地凭据。
func IsRefreshTokenDead(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.EffectiveCode() {
	case CodeRefreshFormatInvalid,
		CodeRefreshSignInvalid,
		CodeRefreshTokenInvalid,
		CodeRefreshTokenExpired,
		CodeRefreshCheckFailed:
		return true
	default:
		return false
	}
}

// IsAccessTokenInvalid 判断是否为 access_token 过期或无效。
func IsAccessTokenInvalid(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.EffectiveCode() {
	case CodeAccessAuthInvalid, CodeAccessTokenExpired, CodeAccessTokenAuthFail:
		return true
	default:
		return apiErr.HTTPStatus == http.StatusUnauthorized
	}
}

// IsRateLimited 判断是否触发了 115 频率限制。
func IsRateLimited(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	if apiErr.HTTPStatus == http.StatusTooManyRequests {
		return true
	}
	code := apiErr.EffectiveCode()
	return code == CodeRequestMaxLimit || code == CodeRequestRateLimit || code == CodeRefreshTooFrequent
}

// Credentials 表示不可变的账号凭据快照。
type Credentials struct {
	AppID        string
	AccessToken  string
	RefreshToken string
}

// Client 封装单个或临时 115 开放平台客户端，内部使用无 CookieJar 的标准 http.Client。
type Client struct {
	httpClient  *http.Client
	limiter     *rate.Limiter
	creds       atomic.Pointer[Credentials]
	openBaseURL string
}

// NewClient 创建一个带令牌桶限流（默认 2.5 QPS，突发 3）的 115 客户端。
func NewClient(creds Credentials) *Client {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		MaxIdleConns:          32,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	c := &Client{
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   30 * time.Second,
		},
		limiter:     rate.NewLimiter(rate.Limit(2.5), 3),
		openBaseURL: OpenAPIBaseURL,
	}
	c.SetCredentials(creds)
	return c
}

// SetBaseURL 仅供单元测试覆盖远端地址。
func (c *Client) SetBaseURL(baseURL string) {
	c.openBaseURL = strings.TrimRight(baseURL, "/")
}

// SetCredentials 原子更新客户端凭据快照。
func (c *Client) SetCredentials(creds Credentials) {
	snap := creds
	c.creds.Store(&snap)
}

// CredentialsSnapshot 获取当前凭据快照。
func (c *Client) CredentialsSnapshot() Credentials {
	if p := c.creds.Load(); p != nil {
		return *p
	}
	return Credentials{}
}

type requestOptions struct {
	requireAuth     bool
	bypassRateLimit bool
	userAgent       string
	maxRetries      int
	retryDelay      time.Duration
}

type baseEnvelope struct {
	State   json.RawMessage `json:"state"`
	Code    int             `json:"code"`
	Errno   int             `json:"errno"`
	Message string          `json:"message"`
	Error   string          `json:"error"`
	Data    json.RawMessage `json:"data"`
}

func stateTruthy(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "true" || s == "1"
}

func pickMessage(msg, errText string) string {
	if strings.TrimSpace(msg) != "" {
		return strings.TrimSpace(msg)
	}
	return strings.TrimSpace(errText)
}

func (c *Client) doFormOrQuery(
	ctx context.Context,
	method, fullURL string,
	params url.Values,
	opts requestOptions,
) ([]byte, *baseEnvelope, error) {
	creds := c.CredentialsSnapshot()
	if opts.requireAuth && strings.TrimSpace(creds.AccessToken) == "" {
		return nil, nil, &APIError{Code: CodeAccessAuthInvalid, Message: "115 账号尚未授权或凭据已失效"}
	}

	attempts := opts.maxRetries + 1
	if attempts < 1 {
		attempts = 1
	}
	delay := opts.retryDelay
	if delay <= 0 {
		delay = time.Second
	}

	var lastErr error
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(delay * time.Duration(attempt))
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, nil, ctx.Err()
			case <-timer.C:
			}
		}

		if !opts.bypassRateLimit && c.limiter != nil {
			if err := c.limiter.Wait(ctx); err != nil {
				return nil, nil, err
			}
		}

		reqURL := fullURL
		var bodyReader io.Reader
		if method == http.MethodGet {
			if len(params) > 0 {
				sep := "?"
				if strings.Contains(reqURL, "?") {
					sep = "&"
				}
				reqURL += sep + params.Encode()
			}
		} else if len(params) > 0 {
			bodyReader = strings.NewReader(params.Encode())
		}

		req, err := http.NewRequestWithContext(ctx, method, reqURL, bodyReader)
		if err != nil {
			return nil, nil, err
		}
		if method != http.MethodGet && len(params) > 0 {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		ua := strings.TrimSpace(opts.userAgent)
		if ua == "" {
			ua = DefaultUA
		}
		req.Header.Set("User-Agent", ua)
		if opts.requireAuth {
			req.Header.Set("Authorization", "Bearer "+creds.AccessToken)
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			lastErr = err
			continue
		}

		rawBody, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}

		var env baseEnvelope
		if jsonErr := json.Unmarshal(rawBody, &env); jsonErr != nil {
			if resp.StatusCode >= 500 {
				lastErr = &APIError{HTTPStatus: resp.StatusCode, Message: "115 服务端暂时不可用"}
				continue
			}
			return rawBody, nil, &APIError{
				HTTPStatus: resp.StatusCode,
				Message:    "解析 115 响应失败",
			}
		}

		if resp.StatusCode == http.StatusUnauthorized || !stateTruthy(env.State) || env.Code != 0 || env.Errno != 0 {
			apiErr := &APIError{
				HTTPStatus: resp.StatusCode,
				Code:       env.Code,
				Errno:      env.Errno,
				Message:    pickMessage(env.Message, env.Error),
			}
			if IsRateLimited(apiErr) && attempt+1 < attempts {
				lastErr = apiErr
				continue
			}
			return rawBody, &env, apiErr
		}

		return rawBody, &env, nil
	}

	return nil, nil, lastErr
}
