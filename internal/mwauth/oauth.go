package mwauth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	DefaultOAuthBase   = "https://mobilework.10086.cn"
	DefaultOAuthPrefix = "/mw2yunxi/api/rbacmgr/api"
	DefaultMWVersion   = "MW-V1.0.1"
	SMSClientID        = "858499690438881280"
	SMSClientType      = "MOBILEWORK"

	tokenDeadCooldown = 30 * time.Minute
	renewCacheTTL     = 10 * time.Second
	renewMargin       = time.Hour
	defaultExpiresIn  = 172800
)

// ErrTokenDead 表示 token 已彻底作废（/gm/oauth/code 返回 401）。
var ErrTokenDead = errors.New("mobilework token expired/dead")

// APIError 认证网关注销响应非成功。
type APIError struct {
	Status  int
	Code    int
	Message string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("mobilework api error: http=%d code=%d msg=%s", e.Status, e.Code, e.Message)
}

// OAuthConfig 认证网关配置。
type OAuthConfig struct {
	OAuthBase   string
	OAuthPrefix string
	Version     string
	ClientID    string
	ClientType  string
	HTTP        *http.Client
}

func (c OAuthConfig) withDefaults() OAuthConfig {
	if strings.TrimSpace(c.OAuthBase) == "" {
		c.OAuthBase = DefaultOAuthBase
	}
	c.OAuthBase = strings.TrimRight(strings.TrimSpace(c.OAuthBase), "/")
	if strings.TrimSpace(c.OAuthPrefix) == "" {
		c.OAuthPrefix = DefaultOAuthPrefix
	}
	if !strings.HasPrefix(c.OAuthPrefix, "/") {
		c.OAuthPrefix = "/" + c.OAuthPrefix
	}
	c.OAuthPrefix = strings.TrimRight(c.OAuthPrefix, "/")
	if strings.TrimSpace(c.Version) == "" {
		c.Version = DefaultMWVersion
	}
	if strings.TrimSpace(c.ClientID) == "" {
		c.ClientID = SMSClientID
	}
	if strings.TrimSpace(c.ClientType) == "" {
		c.ClientType = SMSClientType
	}
	return c
}

// OAuthClient mobilework 认证网关客户端（续期 / 账密登录 / 短信登录）。
type OAuthClient struct {
	cfg     OAuthConfig
	http    *http.Client
	solveFn func(Captcha) ([]int, error)
	sleepFn func(context.Context, time.Duration) error
}

// NewOAuthClient 构建认证客户端；默认直连（不吃环境代理）、60s 超时。
func NewOAuthClient(cfg OAuthConfig) *OAuthClient {
	cfg = cfg.withDefaults()
	hc := cfg.HTTP
	if hc == nil {
		hc = newDirectHTTPClient(60 * time.Second)
	}
	return &OAuthClient{
		cfg:     cfg,
		http:    hc,
		solveFn: SolveSlider,
		sleepFn: sleepCtx,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// APIURL 拼接认证网关完整 URL。
func (c *OAuthClient) APIURL(path string) string {
	return c.cfg.OAuthBase + c.cfg.OAuthPrefix + path
}

type apiEnvelope struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Msg     string          `json:"msg"`
	Data    json.RawMessage `json:"data"`
}

func (e apiEnvelope) message() string {
	if e.Message != "" {
		return e.Message
	}
	return e.Msg
}

// postJSON 发送 JSON 请求并解析外层信封。
func (c *OAuthClient) postJSON(ctx context.Context, rawURL string, payload any, headers map[string]string) (int, apiEnvelope, []byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, apiEnvelope{}, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return 0, apiEnvelope{}, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-MW-Version", c.cfg.Version)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return c.doEnvelope(req)
}

// postForm 发送表单请求（token 交换）。
func (c *OAuthClient) postForm(ctx context.Context, rawURL string, form url.Values) (int, apiEnvelope, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, strings.NewReader(form.Encode()))
	if err != nil {
		return 0, apiEnvelope{}, nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-MW-Version", c.cfg.Version)
	return c.doEnvelope(req)
}

func envFromResponse(resp *http.Response) (int, apiEnvelope, []byte, error) {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, apiEnvelope{}, nil, err
	}
	var env apiEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return resp.StatusCode, apiEnvelope{}, raw, fmt.Errorf("response is not JSON: http=%d body=%.200s", resp.StatusCode, raw)
	}
	return resp.StatusCode, env, raw, nil
}

func (c *OAuthClient) doEnvelope(req *http.Request) (int, apiEnvelope, []byte, error) {
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, apiEnvelope{}, nil, err
	}
	defer resp.Body.Close()
	return envFromResponse(resp)
}

// PKCEPair 生成 PKCE verifier / S256 challenge（base64url 无填充）。
func PKCEPair() (verifier, challenge string, err error) {
	buf := make([]byte, 32)
	if _, err = rand.Read(buf); err != nil {
		return "", "", err
	}
	verifier = base64.RawURLEncoding.EncodeToString(buf)
	sum := sha256.Sum256([]byte(verifier))
	challenge = base64.RawURLEncoding.EncodeToString(sum[:])
	return verifier, challenge, nil
}

func randState(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// ExchangeToken 用现有 access_token（或登录 JWT）换新 OAuth2 access_token。
// 仅 /gm/oauth/code 返回 401（HTTP 或业务 code）时返回 ErrTokenDead。
func (c *OAuthClient) ExchangeToken(ctx context.Context, bearer string) (token string, expiresIn int64, err error) {
	rawJWT := strings.TrimSpace(bearer)
	if strings.HasPrefix(strings.ToLower(rawJWT), "bearer ") {
		rawJWT = strings.TrimSpace(rawJWT[len("bearer "):])
	}
	if rawJWT == "" {
		return "", 0, errors.New("empty bearer token")
	}
	verifier, challenge, err := PKCEPair()
	if err != nil {
		return "", 0, err
	}
	state, err := randState(16)
	if err != nil {
		return "", 0, err
	}
	nonce, err := randState(16)
	if err != nil {
		return "", 0, err
	}

	codeURL := c.APIURL("/gm/oauth/code")
	status, env, _, err := c.postJSON(ctx, codeURL, map[string]any{
		"response_type":         "code",
		"client_id":             c.cfg.ClientID,
		"state":                 state,
		"nonce":                 nonce,
		"target":                "WEB",
		"code_challenge":        challenge,
		"code_challenge_method": "S256",
	}, map[string]string{"Authorization": "Bearer " + rawJWT})
	if err != nil {
		return "", 0, err
	}
	if status == http.StatusUnauthorized || env.Code == http.StatusUnauthorized {
		return "", 0, ErrTokenDead
	}
	if status != http.StatusOK || env.Code != http.StatusOK {
		return "", 0, &APIError{Status: status, Code: env.Code, Message: env.message()}
	}
	var codeData struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(env.Data, &codeData); err != nil {
		return "", 0, fmt.Errorf("gm/oauth/code invalid data: %w", err)
	}
	code := strings.TrimSpace(codeData.Code)
	if code == "" {
		return "", 0, errors.New("gm/oauth/code missing code field")
	}

	tokenURL := c.APIURL("/mw/auth/oauth2/token")
	// 注意：token 交换绝不能带 client_id（新网关既有行为，带上返回 1011）。
	form := url.Values{}
	form.Set("grant_type", "authorization_code")
	form.Set("code_verifier", verifier)
	form.Set("state", state)
	form.Set("code", code)
	form.Set("client_type", "WEB")
	status, env, _, err = c.postForm(ctx, tokenURL, form)
	if err != nil {
		return "", 0, err
	}
	if status == http.StatusUnauthorized || env.Code == http.StatusUnauthorized {
		return "", 0, ErrTokenDead
	}
	if status != http.StatusOK || env.Code != http.StatusOK {
		return "", 0, &APIError{Status: status, Code: env.Code, Message: env.message()}
	}
	var tokData struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(env.Data, &tokData); err != nil {
		return "", 0, fmt.Errorf("oauth2/token invalid data: %w", err)
	}
	if strings.TrimSpace(tokData.AccessToken) == "" {
		return "", 0, errors.New("oauth2/token missing access_token")
	}
	if tokData.ExpiresIn <= 0 {
		tokData.ExpiresIn = defaultExpiresIn
	}
	return strings.TrimSpace(tokData.AccessToken), tokData.ExpiresIn, nil
}

// Renew 链式续期（10s 缓存 + 判死窗口 + 单飞串行）。
func (a *Credential) Renew(ctx context.Context, c *OAuthClient) (string, error) {
	return a.renew(ctx, c, false)
}

// ForceRenew 强制续期（忽略 10s 缓存，仍受判死窗口约束）。
func (a *Credential) ForceRenew(ctx context.Context, c *OAuthClient) (string, error) {
	return a.renew(ctx, c, true)
}

func (a *Credential) renew(ctx context.Context, c *OAuthClient, force bool) (string, error) {
	if c == nil {
		return "", errors.New("nil oauth client")
	}
	a.renewMu.Lock()
	defer a.renewMu.Unlock()

	now := time.Now()
	a.mu.Lock()
	token := a.AccessToken
	last := a.lastRefresh
	deadUntil := a.deadUntil
	a.mu.Unlock()
	if token == "" {
		return "", errors.New("credential has no access token")
	}
	if !force && !last.IsZero() && now.Sub(last) < renewCacheTTL {
		return token, nil
	}
	if !deadUntil.IsZero() && now.Before(deadUntil) {
		return token, ErrTokenDead
	}
	newTok, expiresIn, err := c.ExchangeToken(ctx, token)
	if err != nil {
		if errors.Is(err, ErrTokenDead) {
			a.markDead(time.Now())
		}
		return token, err
	}
	nowMs := time.Now().UnixMilli()
	a.mu.Lock()
	a.AccessToken = newTok
	a.ObtainedAt = nowMs
	a.ExpiresAt = nowMs + expiresIn*1000
	a.lastRefresh = time.Now()
	a.deadUntil = time.Time{}
	a.mu.Unlock()
	if a.FilePath != "" {
		if err := a.SaveAtomic(); err != nil {
			return newTok, err
		}
	}
	return newTok, nil
}
