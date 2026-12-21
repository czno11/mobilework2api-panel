package mwauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// TokenPoint mobilework 账号积分/Token 余额（getRemainTokenPoint）。
// 余额接口字段名沿用上游拼写：remianTokenPoint / totaltokenPoint。
type TokenPoint struct {
	Remain float64  `json:"remain"`
	Total  float64  `json:"total"`
	Used   *float64 `json:"used,omitempty"`
}

// ErrTokenPointUnavailable 余额响应缺少有效字段或总量为 0。
var ErrTokenPointUnavailable = errors.New("token point data unavailable")

// tokenPointURL 余额接口地址：认证网关前缀去掉 /rbacmgr/api 后接 /tokensmgr/api/tokensCheck/getRemainTokenPoint。
// 例：base=https://mobilework.10086.cn prefix=/mw2yunxi/api/rbacmgr/api
// → https://mobilework.10086.cn/mw2yunxi/api/tokensmgr/api/tokensCheck/getRemainTokenPoint
func (c *OAuthClient) tokenPointURL() string {
	prefix := strings.TrimRight(c.cfg.OAuthPrefix, "/")
	basePrefix := strings.TrimSuffix(prefix, "/rbacmgr/api")
	if basePrefix == prefix {
		basePrefix = "/mw2yunxi/api"
	}
	return c.cfg.OAuthBase + basePrefix + "/tokensmgr/api/tokensCheck/getRemainTokenPoint"
}

// FetchTokenPoint 查询当前 access_token 的剩余/总额度。
func (c *OAuthClient) FetchTokenPoint(ctx context.Context, token string) (*TokenPoint, error) {
	token = strings.TrimSpace(token)
	if strings.HasPrefix(strings.ToLower(token), "bearer ") {
		token = strings.TrimSpace(token[len("bearer "):])
	}
	if token == "" {
		return nil, errors.New("empty access token")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.tokenPointURL(), bytes.NewReader([]byte("{}")))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-MW-Version", c.cfg.Version)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	status, env, _, err := envFromResponse(resp)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK || env.Code != http.StatusOK {
		return nil, &APIError{Status: status, Code: env.Code, Message: env.message()}
	}
	var data map[string]any
	if err := json.Unmarshal(env.Data, &data); err != nil {
		return nil, fmt.Errorf("token point invalid data: %w", err)
	}
	remain, okRemain := firstNumber(data, "remianTokenPoint", "remainTokenPoint")
	total, okTotal := firstNumber(data, "totaltokenPoint", "totalTokenPoint")
	if !okRemain || !okTotal || total <= 0 {
		return nil, ErrTokenPointUnavailable
	}
	tp := &TokenPoint{Remain: remain, Total: total}
	if used, ok := firstNumber(data, "usedTokenPoint"); ok {
		tp.Used = &used
	} else if remain <= total {
		u := total - remain
		tp.Used = &u
	}
	return tp, nil
}

func firstNumber(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch n := v.(type) {
		case float64:
			return n, true
		case json.Number:
			f, err := n.Float64()
			return f, err == nil
		case string:
			var f float64
			if _, err := fmt.Sscanf(strings.TrimSpace(n), "%f", &f); err == nil {
				return f, true
			}
		}
	}
	return 0, false
}

var _ = io.Discard
