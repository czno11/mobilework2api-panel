package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"mobilework2api-panel/internal/mwauth"
	"mobilework2api-panel/internal/pool"
)

func newLoginPanel(t *testing.T) (*Panel, *pool.Pool, string) {
	t.Helper()
	prefix := mwauth.DefaultOAuthPrefix
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+prefix+"/gm/oauth/code", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":{"code":"c1"}}`))
	})
	mux.HandleFunc("POST "+prefix+"/mw/auth/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":{"access_token":"access-test","expires_in":172800}}`))
	})
	mux.HandleFunc("POST "+prefix+"/www/auth/login/authCode", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":{"token":"Bearer sms-access","expires_in":172800}}`))
	})
	mux.HandleFunc("POST "+prefix+"/www/auth/getAuthCode", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":"state-1"}`))
	})
	mux.HandleFunc("POST "+prefix+"/www/auth/login/sim", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":302,"data":"sim-state"}`))
	})
	mux.HandleFunc("POST "+prefix+"/www/auth/login/sim/result", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":{"token":"Bearer sim-access","expires_in":172800}}`))
	})
	mux.HandleFunc("POST "+prefix+"/www/auth/login", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":{"token":"jwt-pwd"}}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	pl := pool.New("")
	oc := mwauth.NewOAuthClient(mwauth.OAuthConfig{OAuthBase: srv.URL, HTTP: srv.Client()})
	pn := New(Config{Pool: pl, OAuth: oc, AuthDir: dir, APIKey: "k"})
	return pn, pl, dir
}

func postJSON(p *Panel, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer k")
	req.Header.Set("Content-Type", "application/json")
	p.ServeHTTP(rec, req)
	return rec
}

func TestPanelSMSLoginFlow(t *testing.T) {
	pn, pl, dir := newLoginPanel(t)
	rec := postJSON(pn, "/panel/api/login/sms/send", `{"phone":"13800000000"}`)
	if rec.Code != 200 {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	var send struct {
		LoginID string `json:"login_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &send)
	if send.LoginID == "" {
		t.Fatalf("missing login_id: %s", rec.Body.String())
	}
	rec = postJSON(pn, "/panel/api/login/sms/verify", `{"login_id":"`+send.LoginID+`","code":"123456"}`)
	if rec.Code != 200 {
		t.Fatalf("verify status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(pl.List()) != 1 || pl.List()[0].UID != "13800000000" {
		t.Fatalf("pool accounts=%+v", pl.List())
	}
	raw, err := os.ReadFile(filepath.Join(dir, "mw-13800000000.json"))
	if err != nil {
		t.Fatalf("credential file missing: %v", err)
	}
	cred, err := mwauth.Parse(raw)
	if err != nil || cred.AccessTokenValue() != "sms-access" {
		t.Fatalf("saved cred=%+v err=%v", cred, err)
	}
}

func TestPanelSIMLoginFlow(t *testing.T) {
	pn, pl, dir := newLoginPanel(t)
	rec := postJSON(pn, "/panel/api/login/sim/start", `{"phone":"13800000001"}`)
	if rec.Code != 200 {
		t.Fatalf("start status=%d body=%s", rec.Code, rec.Body.String())
	}
	var start struct {
		LoginID string `json:"login_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &start)
	rec = postJSON(pn, "/panel/api/login/sim/result", `{"login_id":"`+start.LoginID+`"}`)
	if rec.Code != 200 {
		t.Fatalf("result status=%d body=%s", rec.Code, rec.Body.String())
	}
	var res struct {
		Done bool   `json:"done"`
		UID  string `json:"uid"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if !res.Done || res.UID != "13800000001" {
		t.Fatalf("sim result=%+v body=%s", res, rec.Body.String())
	}
	if len(pl.List()) != 1 {
		t.Fatalf("pool accounts=%d", len(pl.List()))
	}
	if _, err := os.Stat(filepath.Join(dir, "mw-13800000001.json")); err != nil {
		t.Fatalf("credential not saved: %v", err)
	}
}

func TestPanelPasswordLoginAndRescan(t *testing.T) {
	pn, pl, _ := newLoginPanel(t)
	rec := postJSON(pn, "/panel/api/login/password", `{"user":"user1","password":"pw"}`)
	if rec.Code != 200 {
		t.Fatalf("password status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(pl.List()) != 1 || pl.List()[0].UID != "user1" {
		t.Fatalf("pool accounts=%+v", pl.List())
	}
	rec = postJSON(pn, "/panel/api/accounts/rescan", `{}`)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"accounts":1`) {
		t.Fatalf("rescan status=%d body=%s", rec.Code, rec.Body.String())
	}
	_ = time.Second
}

func TestPanelAccountRenew(t *testing.T) {
	pn, pl, _ := newLoginPanel(t)
	pl.Add(mwauth.NewCredential("u9", "oldtok", time.Now().Add(30*time.Minute)))
	rec := postJSON(pn, "/panel/api/accounts/u9/renew", `{}`)
	if rec.Code != 200 {
		t.Fatalf("renew status=%d body=%s", rec.Code, rec.Body.String())
	}
	cred := pl.AuthByUID("u9")
	if cred == nil || cred.AccessTokenValue() != "access-test" {
		t.Fatalf("cred=%+v", cred)
	}
}

func TestPanelModelsIncludesAliasAndDefault(t *testing.T) {
	pn := New(Config{
		APIKey:       "k",
		ModelsList:   []string{"moma-deepseek-v4-1-flash", "moma-glm-v5-3-flash"},
		ModelAliases: map[string]string{"moma-deepseek-v4-1-flash": "DeepSeek-V4.1-Flash"},
		DefaultModel: "moma-deepseek-v4-1-flash",
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/panel/api/models", nil)
	req.Header.Set("Authorization", "Bearer k")
	pn.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Models []struct {
			ID            string `json:"id"`
			UpstreamModel string `json:"upstream_model"`
			IsDefault     bool   `json:"is_default"`
		} `json:"models"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Models) != 2 || resp.Models[0].UpstreamModel != "DeepSeek-V4.1-Flash" || !resp.Models[0].IsDefault {
		t.Fatalf("models=%+v", resp.Models)
	}
}

func TestPanelTokenImport(t *testing.T) {
	prefix := mwauth.DefaultOAuthPrefix
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+prefix+"/gm/user/mw/info", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer import-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"code":200,"data":{"id":"119","userName":"testuser","realName":"测试用户","phoneNumber":"13800000000"}}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	dir := t.TempDir()
	pl := pool.New("")
	oc := mwauth.NewOAuthClient(mwauth.OAuthConfig{OAuthBase: srv.URL, HTTP: srv.Client()})
	pn := New(Config{Pool: pl, OAuth: oc, AuthDir: dir, APIKey: "k"})
	rec := postJSON(pn, "/panel/api/accounts/import", `{"token":"Bearer import-token"}`)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK  bool   `json:"ok"`
		UID string `json:"uid"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.OK || resp.UID != "testuser" {
		t.Fatalf("resp=%+v body=%s", resp, rec.Body.String())
	}
	if len(pl.List()) != 1 {
		t.Fatalf("pool accounts=%d", len(pl.List()))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "mw-testuser.json"))
	if err != nil {
		t.Fatal(err)
	}
	cred, err := mwauth.Parse(raw)
	if err != nil || cred.AccessTokenValue() != "import-token" || cred.Label != "测试用户" {
		t.Fatalf("saved=%+v err=%v", cred, err)
	}
}
