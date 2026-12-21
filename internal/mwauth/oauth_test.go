package mwauth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type oauthMock struct {
	srv          *httptest.Server
	codeCalls    atomic.Int32
	tokenCalls   atomic.Int32
	lastForm     map[string][]string
	codeResp     func() (int, string)
	tokenResp    func() (int, string)
	versionSeen  atomic.Value
	codeHeaderOK atomic.Bool
}

func newOAuthMock(t *testing.T) *oauthMock {
	t.Helper()
	m := &oauthMock{}
	m.codeResp = func() (int, string) {
		return 200, `{"code":200,"data":{"code":"tmp-code"}}`
	}
	m.tokenResp = func() (int, string) {
		return 200, `{"code":200,"data":{"access_token":"new-token","expires_in":172800}}`
	}
	mux := http.NewServeMux()
	prefix := DefaultOAuthPrefix
	mux.HandleFunc("POST "+prefix+"/gm/oauth/code", func(w http.ResponseWriter, r *http.Request) {
		m.codeCalls.Add(1)
		if r.Header.Get("X-MW-Version") != DefaultMWVersion {
			t.Errorf("gm/oauth/code missing X-MW-Version: %q", r.Header.Get("X-MW-Version"))
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Errorf("gm/oauth/code missing Bearer: %q", r.Header.Get("Authorization"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode code body: %v", err)
		}
		if body["response_type"] != "code" || body["code_challenge_method"] != "S256" || body["client_id"] != SMSClientID {
			t.Errorf("unexpected code body: %+v", body)
		}
		if s, _ := body["code_challenge"].(string); s == "" {
			t.Errorf("missing code_challenge")
		}
		st, out := m.codeResp()
		w.WriteHeader(st)
		_, _ = w.Write([]byte(out))
	})
	mux.HandleFunc("POST "+prefix+"/mw/auth/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		m.tokenCalls.Add(1)
		if r.Header.Get("X-MW-Version") != DefaultMWVersion {
			t.Errorf("oauth2/token missing X-MW-Version")
		}
		if err := r.ParseForm(); err != nil {
			t.Fatalf("parse form: %v", err)
		}
		m.lastForm = r.PostForm
		if _, has := r.PostForm["client_id"]; has {
			t.Errorf("token exchange must NOT carry client_id")
		}
		if r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("code_verifier") == "" || r.PostForm.Get("code") != "tmp-code" {
			t.Errorf("unexpected token form: %v", r.PostForm)
		}
		st, out := m.tokenResp()
		w.WriteHeader(st)
		_, _ = w.Write([]byte(out))
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	return m
}

func (m *oauthMock) client() *OAuthClient {
	return NewOAuthClient(OAuthConfig{OAuthBase: m.srv.URL, HTTP: m.srv.Client()})
}

func TestExchangeTokenSuccess(t *testing.T) {
	m := newOAuthMock(t)
	c := m.client()
	tok, exp, err := c.ExchangeToken(context.Background(), "old-token")
	if err != nil {
		t.Fatal(err)
	}
	if tok != "new-token" || exp != 172800 {
		t.Fatalf("tok=%q exp=%d", tok, exp)
	}
	if _, has := m.lastForm["client_id"]; has {
		t.Fatal("client_id must be absent")
	}
}

func TestExchangeTokenDeadOn401(t *testing.T) {
	m := newOAuthMock(t)
	m.codeResp = func() (int, string) { return 401, `{"code":401,"message":"expired"}` }
	_, _, err := m.client().ExchangeToken(context.Background(), "old")
	if !errors.Is(err, ErrTokenDead) {
		t.Fatalf("err=%v want ErrTokenDead", err)
	}
}

func TestExchangeTokenNonAuthErrorNotDead(t *testing.T) {
	m := newOAuthMock(t)
	m.codeResp = func() (int, string) { return 200, `{"code":1008,"message":"client auth failed"}` }
	_, _, err := m.client().ExchangeToken(context.Background(), "old")
	if err == nil || errors.Is(err, ErrTokenDead) {
		t.Fatalf("err=%v want non-dead APIError", err)
	}
	var ae *APIError
	if !errors.As(err, &ae) || ae.Code != 1008 {
		t.Fatalf("err=%v not APIError 1008", err)
	}
}

func TestRenewUpdatesCredentialAndDeadWindow(t *testing.T) {
	m := newOAuthMock(t)
	c := m.client()
	dir := t.TempDir()
	a := NewCredential("user1", "old-token", time.Now().Add(30*time.Minute))
	a.FilePath = filepath.Join(dir, "mw-user1.json")
	a.LoginType = "password"
	if err := a.SaveAtomic(); err != nil {
		t.Fatal(err)
	}
	tok, err := a.Renew(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if tok != "new-token" || a.AccessTokenValue() != "new-token" {
		t.Fatalf("renew token=%q stored=%q", tok, a.AccessTokenValue())
	}
	if a.ExpiresAtValue() <= time.Now().UnixMilli() {
		t.Fatalf("expires not updated: %d", a.ExpiresAtValue())
	}
	// 10s 缓存内不再请求
	calls := m.codeCalls.Load()
	if _, err := a.Renew(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if m.codeCalls.Load() != calls {
		t.Fatal("renew cache should avoid second request")
	}
	// ForceRenew 绕过缓存
	if _, err := a.ForceRenew(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if m.codeCalls.Load() != calls+1 {
		t.Fatal("ForceRenew should hit server")
	}
	// 401 判死：30min 内短路
	m.codeResp = func() (int, string) { return 401, `{"code":401}` }
	d := NewCredential("user2", "dead-token", time.Now().Add(time.Hour))
	d.FilePath = filepath.Join(dir, "mw-user2.json")
	if _, err := d.ForceRenew(context.Background(), c); !errors.Is(err, ErrTokenDead) {
		t.Fatalf("err=%v want ErrTokenDead", err)
	}
	if !d.IsDead(time.Now()) {
		t.Fatal("credential should be marked dead")
	}
	calls = m.codeCalls.Load()
	if _, err := d.ForceRenew(context.Background(), c); !errors.Is(err, ErrTokenDead) {
		t.Fatalf("second renew err=%v want ErrTokenDead", err)
	}
	if m.codeCalls.Load() != calls {
		t.Fatal("dead window should short-circuit server calls")
	}
}

func TestPasswordLoginWithSliderRounds(t *testing.T) {
	var loginCalls atomic.Int32
	prefix := DefaultOAuthPrefix
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+prefix+"/www/auth/login", func(w http.ResponseWriter, r *http.Request) {
		n := loginCalls.Add(1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["cat"] != "tester01" || body["kit"] != "pw" || body["clientId"] != SMSClientID || body["clientType"] != SMSClientType {
			t.Errorf("unexpected login body: %+v", body)
		}
		if r.Header.Get("X-MW-Version") != DefaultMWVersion {
			t.Errorf("missing X-MW-Version")
		}
		if n == 1 {
			// 第一轮 4006 滑块挑战（无 ant/dog）
			if _, has := body["ant"]; has {
				t.Errorf("first request should not carry ant")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 4006, "message": "captcha", "data": map[string]any{
				"id":      "ant-1",
				"captcha": map[string]any{"backgroundImage": "x", "templateImage": "y", "backgroundImageWidth": 600, "backgroundImageHeight": 360, "templateImageWidth": 110, "templateImageHeight": 360},
			}})
			return
		}
		if n == 2 {
			if body["ant"] != "ant-1" {
				t.Errorf("second request ant=%v", body["ant"])
			}
			dog, ok := body["dog"].(map[string]any)
			if !ok {
				t.Fatalf("missing dog: %+v", body)
			}
			if dog["left"] != float64(100) || len(dog["trackList"].([]any)) != 24 {
				t.Errorf("unexpected dog: %+v", dog)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": map[string]any{"token": "jwt-login"}})
			return
		}
		t.Errorf("unexpected extra login call %d", n)
	})
	// 复用 oauth mock 的 token 交换端点
	mux.HandleFunc("POST "+prefix+"/gm/oauth/code", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer jwt-login" {
			t.Errorf("exchange bearer=%q", got)
		}
		_, _ = w.Write([]byte(`{"code":200,"data":{"code":"tmp-code"}}`))
	})
	mux.HandleFunc("POST "+prefix+"/mw/auth/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if _, has := r.PostForm["client_id"]; has {
			t.Errorf("token exchange must not carry client_id")
		}
		_, _ = w.Write([]byte(`{"code":200,"data":{"access_token":"access-from-jwt","expires_in":172800}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := NewOAuthClient(OAuthConfig{OAuthBase: srv.URL, HTTP: srv.Client()})
	c.solveFn = func(Captcha) ([]int, error) { return []int{100, 120}, nil }
	cred, err := c.PasswordLogin(context.Background(), "tester01", "pw")
	if err != nil {
		t.Fatal(err)
	}
	if cred.AccessTokenValue() != "access-from-jwt" || cred.ID != "tester01" || cred.LoginType != "password" {
		t.Fatalf("cred=%+v", cred)
	}
	if cred.ExpiresAt-cred.ObtainedAt != 172800*1000 {
		t.Fatalf("expires delta=%d", cred.ExpiresAt-cred.ObtainedAt)
	}
	if loginCalls.Load() != 2 {
		t.Fatalf("login calls=%d want 2", loginCalls.Load())
	}
}

func TestSMSSendAndVerify(t *testing.T) {
	prefix := DefaultOAuthPrefix
	var smsCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+prefix+"/www/auth/getAuthCode", func(w http.ResponseWriter, r *http.Request) {
		n := smsCalls.Add(1)
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["cat"] != "13800000000" || body["bizType"] != "LOGIN" {
			t.Errorf("unexpected getAuthCode body: %+v", body)
		}
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 4006, "data": map[string]any{
				"id":      "ant-9",
				"captcha": map[string]any{"backgroundImage": "x", "templateImage": "y", "backgroundImageWidth": 600, "backgroundImageHeight": 360, "templateImageWidth": 110, "templateImageHeight": 360},
			}})
			return
		}
		if body["ant"] != "ant-9" {
			t.Errorf("ant=%v", body["ant"])
		}
		if _, ok := body["dog"].(map[string]any); !ok {
			t.Errorf("missing dog")
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": "state-xyz"})
	})
	mux.HandleFunc("POST "+prefix+"/www/auth/login/authCode", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["phoneNumber"] != "13800000000" || body["captcha"] != "123456" || body["state"] != "state-xyz" || body["clientId"] != SMSClientID || body["clientType"] != SMSClientType {
			t.Errorf("unexpected verify body: %+v", body)
		}
		_, _ = w.Write([]byte(`{"code":200,"data":{"token":"Bearer access-sms","expires_in":172800}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := NewOAuthClient(OAuthConfig{OAuthBase: srv.URL, HTTP: srv.Client()})
	c.solveFn = func(Captcha) ([]int, error) { return []int{100}, nil }
	c.sleepFn = func(context.Context, time.Duration) error { return nil }
	state, err := c.SMSSend(context.Background(), "13800000000")
	if err != nil {
		t.Fatal(err)
	}
	if string(state) != `"state-xyz"` {
		t.Fatalf("state=%s", state)
	}
	cred, err := c.SMSVerify(context.Background(), "13800000000", state, "123456")
	if err != nil {
		t.Fatal(err)
	}
	if cred.AccessTokenValue() != "access-sms" || cred.ID != "13800000000" || cred.LoginType != "sms" {
		t.Fatalf("cred=%+v", cred)
	}
	if cred.ExpiresAt-cred.ObtainedAt != 172800*1000 {
		t.Fatalf("expires delta=%d", cred.ExpiresAt-cred.ObtainedAt)
	}
}
