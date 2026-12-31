package v115

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const alphaNumChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// QRSession 保存单次 115 PKCE 二维码扫码会话参数。
type QRSession struct {
	UID          string `json:"uid"`
	Time         int64  `json:"time"`
	Sign         string `json:"sign"`
	QRCodeContent string `json:"qrcode_content"`
	CodeVerifier string `json:"-"`
	AppID        string `json:"app_id"`
	AppName      string `json:"app_name"`
	AccountID    uint   `json:"account_id"`
	ExpiresAt    int64  `json:"expires_at"`
}

// QRStatus 表示二维码当前扫码阶段。
type QRStatus string

const (
	QRStatusWaiting   QRStatus = "waiting"
	QRStatusScanned   QRStatus = "scanned"
	QRStatusConfirmed QRStatus = "confirmed"
	QRStatusExpired   QRStatus = "expired"
)

// TokenPair 表示 115 开放平台签发的访问与刷新令牌。
type TokenPair struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// GenerateCodeVerifier 使用密码学安全随机源生成 64 位 PKCE code_verifier。
func GenerateCodeVerifier() (string, error) {
	const length = 64
	buf := make([]byte, length)
	maxIdx := big.NewInt(int64(len(alphaNumChars)))
	for i := range buf {
		n, err := rand.Int(rand.Reader, maxIdx)
		if err != nil {
			return "", fmt.Errorf("生成安全随机串失败: %w", err)
		}
		buf[i] = alphaNumChars[n.Int64()]
	}
	return string(buf), nil
}

// GenerateCodeChallenge 计算 115 PKCE 要求的 SHA-256 标准 Base64 挑战值。
func GenerateCodeChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// RequestQRCode 请求 115 开放平台设备登录二维码。
func (c *Client) RequestQRCode(ctx context.Context, appID, appName string) (*QRSession, error) {
	appID = strings.TrimSpace(appID)
	if appID == "" {
		return nil, fmt.Errorf("AppID 不能为空")
	}
	verifier, err := GenerateCodeVerifier()
	if err != nil {
		return nil, err
	}

	params := url.Values{}
	params.Set("client_id", appID)
	params.Set("code_challenge", GenerateCodeChallenge(verifier))
	params.Set("code_challenge_method", "sha256")

	_, env, err := c.doFormOrQuery(
		ctx,
		http.MethodPost,
		PassportBaseURL+"/open/authDeviceCode",
		params,
		requestOptions{},
	)
	if err != nil {
		return nil, err
	}

	var payload struct {
		UID    string `json:"uid"`
		Time   int64  `json:"time"`
		Sign   string `json:"sign"`
		QRCode string `json:"qrcode"`
	}
	if err := decodeObject(env.Data, &payload); err != nil || payload.UID == "" || payload.QRCode == "" {
		return nil, fmt.Errorf("115 二维码响应格式无效")
	}

	return &QRSession{
		UID:           payload.UID,
		Time:          payload.Time,
		Sign:          payload.Sign,
		QRCodeContent: payload.QRCode,
		CodeVerifier:  verifier,
		AppID:         appID,
		AppName:       LookupAppName(appID, appName),
		ExpiresAt:     time.Now().Add(5 * time.Minute).Unix(),
	}, nil
}

// PollQRStatus 查询二维码扫码确认状态。
func (c *Client) PollQRStatus(ctx context.Context, session *QRSession) (QRStatus, error) {
	if session == nil || time.Now().Unix() >= session.ExpiresAt {
		return QRStatusExpired, nil
	}
	params := url.Values{}
	params.Set("uid", session.UID)
	params.Set("time", strconv.FormatInt(session.Time, 10))
	params.Set("sign", session.Sign)

	_, env, err := c.doFormOrQuery(
		ctx,
		http.MethodGet,
		QRCodeStatusURL,
		params,
		requestOptions{bypassRateLimit: true},
	)
	if err != nil {
		return QRStatusExpired, err
	}

	var payload struct {
		Status int    `json:"status"`
		Msg    string `json:"msg"`
	}
	if err := decodeObject(env.Data, &payload); err != nil {
		return QRStatusExpired, nil
	}

	switch payload.Status {
	case 0:
		return QRStatusWaiting, nil
	case 1:
		return QRStatusScanned, nil
	case 2:
		return QRStatusConfirmed, nil
	default:
		return QRStatusExpired, nil
	}
}

// ExchangeQRCodeToken 在用户确认扫码后使用 code_verifier 换取 access_token 与 refresh_token。
func (c *Client) ExchangeQRCodeToken(ctx context.Context, session *QRSession) (*TokenPair, error) {
	params := url.Values{}
	params.Set("uid", session.UID)
	params.Set("code_verifier", session.CodeVerifier)

	_, env, err := c.doFormOrQuery(
		ctx,
		http.MethodPost,
		PassportBaseURL+"/open/deviceCodeToToken",
		params,
		requestOptions{},
	)
	if err != nil {
		return nil, err
	}

	var pair TokenPair
	if err := decodeObject(env.Data, &pair); err != nil || strings.TrimSpace(pair.AccessToken) == "" {
		return nil, fmt.Errorf("115 返回的访问令牌为空")
	}
	return &pair, nil
}

// RefreshAccessToken 使用旋转 refresh_token 刷新访问凭证。
// 对网络错误最多重试 3 次；遇到明确凭证死亡码或频控码立即返回，不盲目重发。
func (c *Client) RefreshAccessToken(ctx context.Context, refreshToken string) (*TokenPair, error) {
	refreshToken = strings.TrimSpace(refreshToken)
	if refreshToken == "" {
		refreshToken = strings.TrimSpace(c.CredentialsSnapshot().RefreshToken)
	}
	if refreshToken == "" {
		return nil, &APIError{Code: CodeRefreshTokenInvalid, Message: "缺少 refresh_token"}
	}

	params := url.Values{}
	params.Set("refresh_token", refreshToken)

	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(5 * time.Second)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			case <-timer.C:
			}
		}

		_, env, err := c.doFormOrQuery(
			ctx,
			http.MethodPost,
			PassportBaseURL+"/open/refreshToken",
			params,
			requestOptions{},
		)
		if err != nil {
			lastErr = err
			var apiErr *APIError
			if errors.As(err, &apiErr) {
				// 业务级错误（死码或频控）不做请求内重试，避免消费或加剧频控。
				return nil, err
			}
			continue
		}

		var pair TokenPair
		if err := decodeObject(env.Data, &pair); err != nil || strings.TrimSpace(pair.AccessToken) == "" {
			return nil, fmt.Errorf("115 刷新响应缺少有效 access_token")
		}
		if strings.TrimSpace(pair.RefreshToken) == "" {
			pair.RefreshToken = refreshToken
		}
		return &pair, nil
	}
	return nil, lastErr
}

// decodeObject 兼容 115 接口在空数据时返回 `[]` 的习惯，仅接受合法 JSON 对象。
func decodeObject(raw json.RawMessage, target any) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || strings.HasPrefix(trimmed, "[") {
		return fmt.Errorf("115 数据为空对象或空数组")
	}
	return json.Unmarshal(raw, target)
}
