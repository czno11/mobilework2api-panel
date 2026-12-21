package mwauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeLoginToken(t *testing.T) {
	now := time.Now().Unix()
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"exp":` + jsonInt(now+3600) + `}`))
	jwt := "h." + payload + ".s"
	// Bearer 前缀剥离 + expires_in 优先
	tok, ttl, err := normalizeLoginToken(map[string]any{"token": "Bearer " + jwt, "expires_in": float64(7200)})
	if err != nil || tok != jwt || ttl != 7200 {
		t.Fatalf("got tok=%q ttl=%d err=%v", tok, ttl, err)
	}
	// 无 expires_in：解析 JWT exp
	_, ttl, err = normalizeLoginToken(map[string]any{"token": jwt})
	if err != nil || ttl < 3500 || ttl > 3600 {
		t.Fatalf("jwt ttl=%d err=%v", ttl, err)
	}
	// 非 JWT 且无 expires_in：默认 86400
	_, ttl, err = normalizeLoginToken(map[string]any{"token": "plain-token"})
	if err != nil || ttl != defaultLoginTokenTTL {
		t.Fatalf("default ttl=%d err=%v", ttl, err)
	}
	if _, _, err := normalizeLoginToken(map[string]any{"token": "   "}); err == nil {
		t.Fatal("empty token should error")
	}
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestSIMStartWithSliderAndPoll(t *testing.T) {
	prefix := DefaultOAuthPrefix
	var startCalls, pollCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+prefix+"/www/auth/login/sim", func(w http.ResponseWriter, r *http.Request) {
		n := startCalls.Add(1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["cat"] != "13800000000" {
			t.Errorf("cat=%v", body["cat"])
		}
		if r.Header.Get("X-MW-Version") != DefaultMWVersion {
			t.Errorf("missing X-MW-Version")
		}
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 4006, "data": map[string]any{
				"id":      "slider-1",
				"captcha": map[string]any{"backgroundImage": "x", "templateImage": "y", "backgroundImageWidth": 600, "backgroundImageHeight": 360, "templateImageWidth": 110, "templateImageHeight": 360},
			}})
			return
		}
		if body["ant"] != "slider-1" {
			t.Errorf("ant=%v", body["ant"])
		}
		if _, ok := body["dog"].(map[string]any); !ok {
			t.Errorf("missing dog")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 302, "message": "请在手机上进行登录授权", "data": "sim-state"})
	})
	mux.HandleFunc("POST "+prefix+"/www/auth/login/sim/result", func(w http.ResponseWriter, r *http.Request) {
		n := pollCalls.Add(1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["phoneNumber"] != "13800000000" || body["captcha"] != "LOGIN" || body["state"] != "sim-state" || body["clientId"] != SMSClientID || body["clientType"] != SMSClientType {
			t.Errorf("unexpected poll body: %+v", body)
		}
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 302, "message": "等待确认"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"token": "Bearer sim-access", "expires_in": 172800}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := NewOAuthClient(OAuthConfig{OAuthBase: srv.URL, HTTP: srv.Client()})
	c.solveFn = func(Captcha) ([]int, error) { return []int{100}, nil }
	c.sleepFn = func(context.Context, time.Duration) error { return nil }
	cred, err := c.SIMLogin(context.Background(), "13800000000", SIMLoginOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if cred.AccessTokenValue() != "sim-access" || cred.ID != "13800000000" || cred.LoginType != "sim" {
		t.Fatalf("cred=%+v", cred)
	}
	if startCalls.Load() != 2 || pollCalls.Load() != 2 {
		t.Fatalf("start=%d poll=%d", startCalls.Load(), pollCalls.Load())
	}
}

func TestSIMResultRejected(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/sim/result") {
			_, _ = w.Write([]byte(`{"code":416,"message":"该手机号尚未注册"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := NewOAuthClient(OAuthConfig{OAuthBase: srv.URL, HTTP: srv.Client()})
	_, _, err := c.SIMResult(context.Background(), "13800000000", "st")
	var ae *APIError
	if err == nil || !jsonErrAs(err, &ae) || ae.Code != 416 {
		t.Fatalf("err=%v", err)
	}
}

func jsonErrAs(err error, target **APIError) bool {
	e, ok := err.(*APIError)
	if ok {
		*target = e
	}
	return ok
}
