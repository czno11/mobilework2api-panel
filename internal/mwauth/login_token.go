package mwauth

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
)

const defaultLoginTokenTTL = 86400 // 0x15180：官方 App 的兜底有效期

// normalizeLoginToken 对齐 MobileWork App 的 normalizeSmsTokenToOidc：
// login/authCode 与 /www/auth/login/sim/result 返回的 data.token 可直接作为
// access_token 使用（可能带 "Bearer " 前缀）；有效期优先取 data.expires_in，
// 其次解析 JWT exp 声明，兜底 24h。
func normalizeLoginToken(data map[string]any) (token string, ttlSeconds int64, err error) {
	raw, _ := data["token"].(string)
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", 0, errors.New("login response missing token")
	}
	if len(raw) >= 7 && strings.EqualFold(raw[:7], "bearer ") {
		raw = strings.TrimSpace(raw[7:])
	}
	if raw == "" {
		return "", 0, errors.New("login token is empty after stripping Bearer")
	}
	if n := numberToInt64(data["expires_in"]); n > 0 {
		return raw, n, nil
	}
	if ttl := jwtTTLSeconds(raw, time.Now().Unix()); ttl > 0 {
		return raw, ttl, nil
	}
	return raw, defaultLoginTokenTTL, nil
}

func numberToInt64(v any) int64 {
	switch x := v.(type) {
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case int:
		return int64(x)
	case int64:
		return x
	}
	return 0
}

func jwtTTLSeconds(token string, nowSec int64) int64 {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return 0
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0
	}
	var claims struct {
		Exp json.Number `json:"exp"`
	}
	if err := json.Unmarshal(raw, &claims); err != nil {
		return 0
	}
	exp, err := claims.Exp.Int64()
	if err != nil {
		f, ferr := claims.Exp.Float64()
		if ferr != nil || math.IsNaN(f) {
			return 0
		}
		exp = int64(f)
	}
	if exp <= nowSec {
		return 0
	}
	return exp - nowSec
}

// credentialFromLoginData 从登录响应 data 直接构造凭证（不经过 /gm/oauth/code 交换）。
func credentialFromLoginData(data map[string]any, id, loginType string) (*Credential, error) {
	tok, ttl, err := normalizeLoginToken(data)
	if err != nil {
		return nil, err
	}
	now := nowMs()
	return &Credential{
		AccessToken: tok,
		ObtainedAt:  now,
		ExpiresAt:   now + ttl*1000,
		ID:          id,
		LoginType:   loginType,
	}, nil
}

// CredentialFromToken 从外部粘贴的 access_token 构造凭证（Token 导入用）；
// 有效期优先 JWT exp，无法解析时兜底 24h。
func CredentialFromToken(token, id, loginType, label string) (*Credential, error) {
	raw := strings.TrimSpace(token)
	if len(raw) >= 7 && strings.EqualFold(raw[:7], "bearer ") {
		raw = strings.TrimSpace(raw[7:])
	}
	if raw == "" {
		return nil, errors.New("empty access token")
	}
	ttl := jwtTTLSeconds(raw, time.Now().Unix())
	if ttl <= 0 {
		ttl = defaultLoginTokenTTL
	}
	now := nowMs()
	return &Credential{
		AccessToken: raw,
		ObtainedAt:  now,
		ExpiresAt:   now + ttl*1000,
		ID:          id,
		LoginType:   loginType,
		Label:       label,
	}, nil
}
