package mwauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	defaultSIMWaitTimeout  = 57 * time.Second
	defaultSIMPollInterval = 2 * time.Second
)

// SIMLoginOptions SIM 授权推送登录轮询参数（<=0 用默认）。
type SIMLoginOptions struct {
	PollInterval time.Duration
	Timeout      time.Duration
}

// SIMStart 触发手机 SIM 授权推送（/www/auth/login/sim），返回 state。
// 若返回 4006 滑块挑战，自动求解并重试（最多 5 轮）。
func (c *OAuthClient) SIMStart(ctx context.Context, phone string) (state string, err error) {
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return "", errors.New("phone is required")
	}
	simURL := c.APIURL("/www/auth/login/sim")
	status, env, err := c.postSIM(ctx, simURL, phone, nil, nil)
	if err != nil {
		return "", err
	}
	if status == http.StatusOK && env.Code == 302 {
		if st, ok := parseStateFromData(env.Data); ok {
			return st, nil
		}
		return "", errors.New("SIM push response missing state")
	}
	if env.Code != 4006 || len(env.Data) == 0 {
		return "", &APIError{Status: status, Code: env.Code, Message: env.message()}
	}
	challengeRaw := env.Data
	for attempt := 1; attempt <= maxSliderRounds; attempt++ {
		if len(challengeRaw) == 0 {
			status, env, err = c.postSIM(ctx, simURL, phone, nil, nil)
			if err != nil {
				return "", err
			}
			if status == http.StatusOK && env.Code == 302 {
				if st, ok := parseStateFromData(env.Data); ok {
					return st, nil
				}
				return "", errors.New("SIM push response missing state")
			}
			if env.Code != 4006 || len(env.Data) == 0 {
				return "", &APIError{Status: status, Code: env.Code, Message: env.message()}
			}
			challengeRaw = env.Data
		}
		var ch captchaChallenge
		if err := json.Unmarshal(challengeRaw, &ch); err != nil || ch.Captcha == nil {
			return "", fmt.Errorf("invalid captcha challenge: %.200s", string(challengeRaw))
		}
		cands, err := c.solveFn(*ch.Captcha)
		if err != nil {
			return "", err
		}
		width := ch.Captcha.BackgroundImageWidth
		if width <= 0 {
			width = 600
		}
		for _, x := range cands {
			for _, dx := range []int{0, 4, -4} {
				xx := x + dx
				if xx < 6 || xx > width-15 {
					continue
				}
				track := BuildTrack(float64(xx), 4)
				status, env, err = c.postSIM(ctx, simURL, phone, ch.ID, &track)
				if err != nil {
					return "", err
				}
				if status == http.StatusOK && env.Code == 302 {
					if st, ok := parseStateFromData(env.Data); ok {
						return st, nil
					}
					return "", errors.New("SIM push response missing state")
				}
				if env.Code != 4006 && env.Code != 402 {
					return "", &APIError{Status: status, Code: env.Code, Message: env.message()}
				}
				if err := c.sleepFn(ctx, 200*time.Millisecond); err != nil {
					return "", err
				}
			}
		}
		challengeRaw = nil
		if err := c.sleepFn(ctx, 400*time.Millisecond); err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("SIM push slider not passed after %d rounds", maxSliderRounds)
}

func (c *OAuthClient) postSIM(ctx context.Context, simURL, phone string, antID json.RawMessage, dog *Track) (int, apiEnvelope, error) {
	payload := map[string]any{"cat": phone}
	if len(antID) > 0 {
		payload["ant"] = antID
		payload["dog"] = dog
	}
	status, env, _, err := c.postJSON(ctx, simURL, payload, nil)
	return status, env, err
}

func parseStateFromData(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil && strings.TrimSpace(s) != "" {
		return strings.TrimSpace(s), true
	}
	var obj struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(raw, &obj); err == nil && strings.TrimSpace(obj.State) != "" {
		return strings.TrimSpace(obj.State), true
	}
	return "", false
}

// SIMResult 轮询一次 SIM 授权结果。
// pending=true 表示仍在等待手机确认（业务码 302）。
func (c *OAuthClient) SIMResult(ctx context.Context, phone, state string) (cred *Credential, pending bool, err error) {
	url := c.APIURL("/www/auth/login/sim/result")
	payload := map[string]any{
		"phoneNumber": phone,
		"captcha":     "LOGIN",
		"clientId":    c.cfg.ClientID,
		"clientType":  c.cfg.ClientType,
		"state":       state,
	}
	status, env, _, err := c.postJSON(ctx, url, payload, nil)
	if err != nil {
		return nil, false, err
	}
	switch env.Code {
	case 200:
		var data map[string]any
		if err := json.Unmarshal(env.Data, &data); err != nil {
			return nil, false, fmt.Errorf("SIM result invalid data: %w", err)
		}
		cred, err := credentialFromLoginData(data, phone, "sim")
		if err != nil {
			return nil, false, err
		}
		return cred, false, nil
	case 302:
		return nil, true, nil
	default:
		return nil, false, &APIError{Status: status, Code: env.Code, Message: env.message()}
	}
}

// SIMLogin 触发 SIM 推送并轮询直到手机确认或超时。
func (c *OAuthClient) SIMLogin(ctx context.Context, phone string, opts SIMLoginOptions) (*Credential, error) {
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return nil, errors.New("phone is required")
	}
	interval := opts.PollInterval
	if interval <= 0 {
		interval = defaultSIMPollInterval
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultSIMWaitTimeout
	}
	state, err := c.SIMStart(ctx, phone)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("SIM login timeout after %s: 请在手机完成登录授权", timeout)
		}
		cred, pending, err := c.SIMResult(ctx, phone, state)
		if err != nil {
			return nil, err
		}
		if !pending && cred != nil {
			return cred, nil
		}
		if err := c.sleepFn(ctx, interval); err != nil {
			return nil, err
		}
	}
}
