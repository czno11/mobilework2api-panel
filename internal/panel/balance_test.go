package panel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mobilework2api-panel/internal/mwauth"
	"mobilework2api-panel/internal/pool"
)

func TestPanelBalanceEndpointAndCache(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mw2yunxi/api/tokensmgr/api/tokensCheck/getRemainTokenPoint" {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer tok1" {
			t.Errorf("auth=%q", r.Header.Get("Authorization"))
		}
		_, _ = w.Write([]byte(`{"code":200,"msg":"执行成功","data":{"totaltokenPoint":3000.0,"usedTokenPoint":null,"remianTokenPoint":2954.4701}}`))
	}))
	defer srv.Close()
	pl := pool.New("")
	pl.Add(mwauth.NewCredential("u1", "tok1", time.Now().Add(time.Hour)))
	oc := mwauth.NewOAuthClient(mwauth.OAuthConfig{OAuthBase: srv.URL, HTTP: srv.Client()})
	pn := New(Config{Pool: pl, OAuth: oc, APIKey: "k"})

	get := func(path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer k")
		rec := httptest.NewRecorder()
		pn.ServeHTTP(rec, req)
		return rec
	}
	rec := get("/panel/api/accounts/u1/balance")
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK     bool    `json:"ok"`
		Remain float64 `json:"remain"`
		Total  float64 `json:"total"`
		Used   float64 `json:"used"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.OK || resp.Remain != 2954.4701 || resp.Total != 3000 || resp.Used < 45 || resp.Used > 46 {
		t.Fatalf("resp=%+v", resp)
	}
	// 第二次走缓存，不再打上游
	if rec2 := get("/panel/api/accounts/u1/balance"); rec2.Code != 200 {
		t.Fatalf("second status=%d", rec2.Code)
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls=%d want 1 (cached)", calls.Load())
	}
	// 批量接口同样命中缓存
	rec = get("/panel/api/balances")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"uid":"u1"`) || !strings.Contains(rec.Body.String(), `"remain":2954.4701`) {
		t.Fatalf("balances status=%d body=%s", rec.Code, rec.Body.String())
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls=%d want 1 after batch", calls.Load())
	}
}

func TestPanelBalanceNotFound(t *testing.T) {
	pn := New(Config{Pool: pool.New(""), APIKey: "k"})
	req := httptest.NewRequest(http.MethodGet, "/panel/api/accounts/nope/balance", nil)
	req.Header.Set("Authorization", "Bearer k")
	rec := httptest.NewRecorder()
	pn.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}
