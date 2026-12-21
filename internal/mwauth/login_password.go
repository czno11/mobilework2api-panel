package mwauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const maxPasswordRounds = 12

type captchaChallenge struct {
	Captcha *Captcha        `json:"captcha"`
	ID      json.RawMessage `json:"id"`
}

// PasswordLogin 账号密码登录（cat/kit；4006 滑块每轮换图、每轮只提交一个候选）。
func (c *OAuthClient) PasswordLogin(ctx context.Context, user, password string) (*Credential, error) {
	user = strings.TrimSpace(user)
	if user == "" || password == "" {
		return nil, errors.New("username and password are required")
	}
	loginURL := c.APIURL("/www/auth/login")
	basePayload := func() map[string]any {
		return map[string]any{
			"cat":        user,
			"kit":        password,
			"clientId":   c.cfg.ClientID,
			"clientType": c.cfg.ClientType,
		}
	}
	offset := 0
	for round := 1; round <= maxPasswordRounds; round++ {
		status, env, _, err := c.postJSON(ctx, loginURL, basePayload(), nil)
		if err != nil {
			return nil, err
		}
		if status == http.StatusOK && env.Code == http.StatusOK {
			var d struct {
				Token string `json:"token"`
			}
			if err := json.Unmarshal(env.Data, &d); err != nil || strings.TrimSpace(d.Token) == "" {
				return nil, fmt.Errorf("login response missing token: %.200s", string(env.Data))
			}
			return c.credentialFromJWT(ctx, user, "password", d.Token)
		}
		if env.Code == 4006 && len(env.Data) > 0 {
			var ch captchaChallenge
			if err := json.Unmarshal(env.Data, &ch); err == nil && ch.Captcha != nil {
				solved, err := c.tryPasswordSlide(ctx, loginURL, user, password, ch, &offset)
				if err != nil {
					return nil, err
				}
				if solved != nil {
					return c.credentialFromJWT(ctx, user, "password", solved.Token)
				}
				continue
			}
		}
		return nil, &APIError{Status: status, Code: env.Code, Message: env.message()}
	}
	return nil, fmt.Errorf("password login failed: slider not passed after %d rounds", maxPasswordRounds)
}

type loginToken struct {
	Token string `json:"token"`
}

func (c *OAuthClient) tryPasswordSlide(ctx context.Context, loginURL, user, password string, ch captchaChallenge, offset *int) (*loginToken, error) {
	cands, err := c.solveFn(*ch.Captcha)
	if err != nil {
		return nil, err
	}
	if len(cands) == 0 {
		*offset++
		return nil, nil
	}
	width := ch.Captcha.BackgroundImageWidth
	if width <= 0 {
		width = 600
	}
	x := cands[*offset%len(cands)]
	*offset++
	if x < 6 || x > width-15 {
		return nil, nil
	}
	payload := map[string]any{
		"cat":        user,
		"kit":        password,
		"clientId":   c.cfg.ClientID,
		"clientType": c.cfg.ClientType,
		"ant":        ch.ID,
		"dog":        BuildTrack(float64(x), 4),
	}
	status, env, _, err := c.postJSON(ctx, loginURL, payload, nil)
	if err != nil {
		return nil, err
	}
	if status == http.StatusOK && env.Code == http.StatusOK {
		var d loginToken
		if err := json.Unmarshal(env.Data, &d); err != nil || strings.TrimSpace(d.Token) == "" {
			return nil, fmt.Errorf("login response missing token: %.200s", string(env.Data))
		}
		return &d, nil
	}
	if env.Code == 4006 || env.Code == 402 {
		return nil, nil
	}
	return nil, &APIError{Status: status, Code: env.Code, Message: env.message()}
}

func (c *OAuthClient) credentialFromJWT(ctx context.Context, id, loginType, jwt string) (*Credential, error) {
	tok, expiresIn, err := c.ExchangeToken(ctx, jwt)
	if err != nil {
		return nil, err
	}
	now := nowMs()
	return &Credential{
		AccessToken: tok,
		ObtainedAt:  now,
		ExpiresAt:   now + expiresIn*1000,
		ID:          id,
		LoginType:   loginType,
	}, nil
}
