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

const maxSliderRounds = 5

// SMSSend 发送短信验证码（必要时破解 tianai 滑块），返回登录 state。
func (c *OAuthClient) SMSSend(ctx context.Context, phone string) (json.RawMessage, error) {
	phone = strings.TrimSpace(phone)
	if phone == "" {
		return nil, errors.New("phone is required")
	}
	status, env, err := c.postGetAuthCode(ctx, phone, nil, nil)
	if err != nil {
		return nil, err
	}
	if status == http.StatusOK && env.Code == http.StatusOK {
		return env.Data, nil
	}
	if env.Code != 4006 {
		return nil, &APIError{Status: status, Code: env.Code, Message: env.message()}
	}

	var challengeRaw json.RawMessage = env.Data
	for attempt := 1; attempt <= maxSliderRounds; attempt++ {
		if len(challengeRaw) == 0 {
			status, env, err = c.postGetAuthCode(ctx, phone, nil, nil)
			if err != nil {
				return nil, err
			}
			if status == http.StatusOK && env.Code == http.StatusOK {
				return env.Data, nil
			}
			if env.Code != 4006 || len(env.Data) == 0 {
				return nil, &APIError{Status: status, Code: env.Code, Message: env.message()}
			}
			challengeRaw = env.Data
		}
		var ch captchaChallenge
		if err := json.Unmarshal(challengeRaw, &ch); err != nil || ch.Captcha == nil {
			return nil, fmt.Errorf("invalid captcha challenge: %.200s", string(challengeRaw))
		}
		cands, err := c.solveFn(*ch.Captcha)
		if err != nil {
			return nil, err
		}
		width := ch.Captcha.BackgroundImageWidth
		if width <= 0 {
			width = 600
		}
		var state json.RawMessage
		for _, x := range cands {
			for _, dx := range []int{0, 4, -4} {
				xx := x + dx
				if xx < 6 || xx > width-15 {
					continue
				}
				track := BuildTrack(float64(xx), 4)
				status, env, err = c.postGetAuthCode(ctx, phone, ch.ID, &track)
				if err != nil {
					return nil, err
				}
				if status == http.StatusOK && env.Code == http.StatusOK {
					state = env.Data
					break
				}
				if env.Code != 4006 && env.Code != 402 {
					return nil, &APIError{Status: status, Code: env.Code, Message: env.message()}
				}
				if err := c.sleepFn(ctx, 200*time.Millisecond); err != nil {
					return nil, err
				}
			}
			if len(state) > 0 {
				break
			}
		}
		if len(state) > 0 {
			return state, nil
		}
		challengeRaw = nil
		if err := c.sleepFn(ctx, 400*time.Millisecond); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("slider not passed after %d rounds", maxSliderRounds)
}

func (c *OAuthClient) postGetAuthCode(ctx context.Context, phone string, antID json.RawMessage, dog *Track) (int, apiEnvelope, error) {
	payload := map[string]any{"cat": phone, "bizType": "LOGIN"}
	if len(antID) > 0 {
		payload["ant"] = antID
		payload["dog"] = dog
	}
	status, env, _, err := c.postJSON(ctx, c.APIURL("/www/auth/getAuthCode"), payload, nil)
	return status, env, err
}

// SMSVerify 短信验证码换取登录 JWT → OAuth2 access_token。
func (c *OAuthClient) SMSVerify(ctx context.Context, phone string, state json.RawMessage, code string) (*Credential, error) {
	phone = strings.TrimSpace(phone)
	code = strings.TrimSpace(code)
	if phone == "" || code == "" {
		return nil, errors.New("phone and sms code are required")
	}
	payload := map[string]any{
		"phoneNumber": phone,
		"captcha":     code,
		"state":       state,
		"clientId":    c.cfg.ClientID,
		"clientType":  c.cfg.ClientType,
	}
	status, env, _, err := c.postJSON(ctx, c.APIURL("/www/auth/login/authCode"), payload, nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK || env.Code != http.StatusOK {
		return nil, &APIError{Status: status, Code: env.Code, Message: env.message()}
	}
	var data map[string]any
	if err := json.Unmarshal(env.Data, &data); err != nil {
		return nil, fmt.Errorf("login/authCode response invalid data: %.200s", string(env.Data))
	}
	return credentialFromLoginData(data, phone, "sms")
}
