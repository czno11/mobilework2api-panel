package mwauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// UserInfo mobilework 用户信息（官方 App /gm/user/mw/info）。
type UserInfo struct {
	ID          string `json:"id"`
	UserName    string `json:"userName"`
	RealName    string `json:"realName"`
	PhoneNumber string `json:"phoneNumber"`
	Email       string `json:"email"`
	OrgName     string `json:"orgName"`
}

// FetchUserInfo 用 access_token 查询当前用户信息（用于填充凭证展示名等）。
func (c *OAuthClient) FetchUserInfo(ctx context.Context, token string) (*UserInfo, error) {
	token = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(token), "Bearer "))
	if token == "" {
		return nil, errors.New("empty access token")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.APIURL("/gm/user/mw/info"), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-MW-Version", c.cfg.Version)
	req.Header.Set("Accept", "application/json")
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
	var info UserInfo
	if err := json.Unmarshal(env.Data, &info); err != nil {
		return nil, fmt.Errorf("userinfo invalid data: %w", err)
	}
	return &info, nil
}
