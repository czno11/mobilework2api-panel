package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"mobilework2api-panel/internal/livecfg"
	"mobilework2api-panel/internal/mwauth"
	"mobilework2api-panel/internal/pool"
	"mobilework2api-panel/internal/reqlog"
	"mobilework2api-panel/internal/session"
	"mobilework2api-panel/internal/upstream"
	"mobilework2api-panel/internal/usage"
)

type testEnv struct {
	srv      *httptest.Server
	pool     *pool.Pool
	up       *upstream.Client
	oauth    *mwauth.OAuthClient
	handler  *Handler
	lastBody atomic.Value
	lastPath atomic.Value
	lastAuth atomic.Value
	lastHost atomic.Value
}

func newTestEnv(t *testing.T, chatHandler func(w http.ResponseWriter, r *http.Request)) *testEnv {
	t.Helper()
	e := &testEnv{}
	prefix := mwauth.DefaultOAuthPrefix
	mux := http.NewServeMux()
	mux.HandleFunc("/llm/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		e.lastBody.Store(string(body))
		e.lastPath.Store(r.URL.Path)
		e.lastAuth.Store(r.Header.Get("Authorization"))
		e.lastHost.Store(r.Host)
		chatHandler(w, r)
	})
	mux.HandleFunc("POST "+prefix+"/gm/oauth/code", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":{"code":"oc"}}`))
	})
	mux.HandleFunc("POST "+prefix+"/mw/auth/oauth2/token", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":{"access_token":"newtok","expires_in":172800}}`))
	})
	e.srv = httptest.NewServer(mux)
	t.Cleanup(e.srv.Close)

	e.up = upstream.New()
	e.up.ChatBase = e.srv.URL + "/llm/chat/completions"
	e.up.AppID = "app"
	e.up.AppKey = "key"
	e.up.ChatHTTP = e.srv.Client()
	e.up.HTTP = e.srv.Client()
	e.up.UpstreamHost = ""
	e.up.AllowedModels = []string{"m1", "m2"}
	e.oauth = mwauth.NewOAuthClient(mwauth.OAuthConfig{OAuthBase: e.srv.URL, HTTP: e.srv.Client()})
	e.pool = pool.New("")
	cred := mwauth.NewCredential("u1", "tok1", time.Now().Add(24*time.Hour))
	e.pool.Add(cred)
	e.handler = NewHandler(Config{
		Pool: e.pool, Upstream: e.up, OAuth: e.oauth, APIKey: "k",
		ModelsList: []string{"m1", "m2"}, ModelsHidden: []string{"m2"},
		Live: livecfg.New(livecfg.Snapshot{
			APIKey: "k", HiddenModels: livecfg.NormalizeHiddenModels([]string{"m2"}),
			SoftCooldown: 600 * time.Second, RecordClientInfo: true,
		}),
	})
	return e
}

func sseResponse(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, "data: {\"id\":\"cmpl-1\",\"model\":\"m1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"id\":\"cmpl-1\",\"model\":\"m1\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
}

func doRequest(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if path != "/healthz" {
		req.Header.Set("Authorization", "Bearer k")
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	h.ServeHTTP(rec, req)
	return rec
}

func TestNonStreamAggregatesAndRewritesBody(t *testing.T) {
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) { sseResponse(w) })
	rec := doRequest(e.handler, http.MethodPost, "/v1/chat/completions", `{"messages":[{"role":"user","content":"hi"}]}`)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	choice := resp["choices"].([]any)[0].(map[string]any)
	if choice["message"].(map[string]any)["content"] != "hi" {
		t.Fatalf("resp=%v", resp)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(e.lastBody.Load().(string)), &sent); err != nil {
		t.Fatal(err)
	}
	if sent["stream"] != true || sent["model"] != upstream.DefaultModel || sent["max_tokens"].(float64) != upstream.DefaultMaxTokens || sent["enable_moderation"] != false {
		t.Fatalf("upstream body=%+v", sent)
	}
	plugins := sent["plugins"].([]any)[0].(map[string]any)
	if plugins["id"] != "auto-router" {
		t.Fatalf("plugins=%+v", plugins)
	}
	if e.lastPath.Load().(string) != "/llm/chat/completions" || e.lastAuth.Load().(string) != "tok1" {
		t.Fatalf("path=%v auth=%v", e.lastPath.Load(), e.lastAuth.Load())
	}
}

func TestStreamPassthrough(t *testing.T) {
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) { sseResponse(w) })
	rec := doRequest(e.handler, http.MethodPost, "/v1/chat/completions", `{"model":"m1","stream":true,"messages":[]}`)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content-type=%q", ct)
	}
	if !strings.Contains(rec.Body.String(), `"content":"hi"`) || !strings.Contains(rec.Body.String(), "[DONE]") {
		t.Fatalf("body=%q", rec.Body.String())
	}
}

func TestUpstream200JSONErrorBecomes502(t *testing.T) {
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"error":"bad upstream response"}`)
	})
	for _, stream := range []bool{false, true} {
		body := `{"model":"m1","messages":[]}`
		if stream {
			body = `{"model":"m1","stream":true,"messages":[]}`
		}
		rec := doRequest(e.handler, http.MethodPost, "/v1/chat/completions", body)
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("stream=%v status=%d want 502 body=%s", stream, rec.Code, rec.Body.String())
		}
	}
}

func Test401RenewsAndRetriesSameAccount(t *testing.T) {
	var calls atomic.Int32
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"message":"token expired"}`)
			return
		}
		sseResponse(w)
	})
	rec := doRequest(e.handler, http.MethodPost, "/v1/chat/completions", `{"model":"m1","messages":[]}`)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls=%d want 2", calls.Load())
	}
	if got := e.lastAuth.Load().(string); got != "newtok" {
		t.Fatalf("retry Authorization=%q want newtok", got)
	}
}

func Test429CoolsAccount(t *testing.T) {
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"message":"rate limited"}`)
	})
	rec := doRequest(e.handler, http.MethodPost, "/v1/chat/completions", `{"model":"m1","messages":[]}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	st, _ := e.pool.Status("u1")
	if !st.Cooling || st.CoolKind != "soft_rate" {
		t.Fatalf("pool status=%+v", st)
	}
}

func Test5xxFeedsBreakerAndReturns502(t *testing.T) {
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"message":"boom"}`)
	})
	rec := doRequest(e.handler, http.MethodPost, "/v1/chat/completions", `{"model":"m1","messages":[]}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	st, _ := e.pool.Status("u1")
	if st.BreakerFails == 0 && !st.Cooling {
		t.Fatalf("breaker not fed: %+v", st)
	}
}

func TestModelsHiddenAndStaticList(t *testing.T) {
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) { sseResponse(w) })
	rec := doRequest(e.handler, http.MethodGet, "/v1/models", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "m1") || strings.Contains(rec.Body.String(), "m2") {
		t.Fatalf("models status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doRequest(e.handler, http.MethodPost, "/v1/chat/completions", `{"model":"m2","messages":[]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "model_not_found") {
		t.Fatalf("hidden status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestNoAccountReturns503(t *testing.T) {
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) { sseResponse(w) })
	e.pool.Remove("u1")
	rec := doRequest(e.handler, http.MethodPost, "/v1/chat/completions", `{"model":"m1","messages":[]}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestHealthzAndAuth(t *testing.T) {
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) { sseResponse(w) })
	rec := doRequest(e.handler, http.MethodGet, "/healthz", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"service":"mobilework2api"`) {
		t.Fatalf("healthz status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doRequest(e.handler, http.MethodGet, "/v1/models", "")
	// 无密钥请求
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rec = httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status=%d", rec.Code)
	}
}

func newHandlerWithSession(t *testing.T, e *testEnv) (*session.Router, *Handler) {
	t.Helper()
	r := session.New(session.Config{
		Available:         e.pool.AvailableUIDs,
		AvailableForModel: e.pool.AvailableUIDsForModel,
	})
	h := NewHandler(Config{
		Pool: e.pool, Upstream: e.up, OAuth: e.oauth, Session: r, APIKey: "k",
		StickyCount: r.Count, ModelsList: []string{"m1", "m2"},
		Live: livecfg.New(livecfg.Snapshot{APIKey: "k", SoftCooldown: 600 * time.Second}),
	})
	return r, h
}

func TestStickySessionBindsSameAccount(t *testing.T) {
	var auths []string
	var mu = make(chan struct{}, 1)
	mu <- struct{}{}
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		<-mu
		auths = append(auths, r.Header.Get("Authorization"))
		mu <- struct{}{}
		sseResponse(w)
	})
	e.pool.Add(mwauth.NewCredential("u2", "tok2", time.Now().Add(24*time.Hour)))
	r, h := newHandlerWithSession(t, e)
	rec := doRequest(h, http.MethodPost, "/v1/chat/completions", `{"model":"m1","conversation_id":"conv-1","messages":[]}`)
	if rec.Code != 200 {
		t.Fatalf("first status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doRequest(h, http.MethodPost, "/v1/chat/completions", `{"model":"m1","conversation_id":"conv-1","messages":[]}`)
	if rec.Code != 200 {
		t.Fatalf("second status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(auths) != 2 || auths[0] != auths[1] {
		t.Fatalf("sticky should bind same account: auths=%v", auths)
	}
	if r.Count() != 1 {
		t.Fatalf("session bindings=%d want 1", r.Count())
	}
}

func TestMultiAccountRotationOn5xx(t *testing.T) {
	var tokens []string
	var mu = make(chan struct{}, 1)
	mu <- struct{}{}
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get("Authorization")
		<-mu
		tokens = append(tokens, tok)
		mu <- struct{}{}
		if tok == "ta" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"boom"}`)
			return
		}
		sseResponse(w)
	})
	// 用有序策略强制先选 a
	e.pool = pool.New("")
	e.pool.Add(mwauth.NewCredential("a", "ta", time.Now().Add(24*time.Hour)))
	e.pool.Add(mwauth.NewCredential("b", "tb", time.Now().Add(24*time.Hour)))
	if err := e.pool.SetScheduling("sequential_exhaust", []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	h := NewHandler(Config{Pool: e.pool, Upstream: e.up, OAuth: e.oauth, APIKey: "k", RotateBackoffBase: time.Millisecond,
		Live: livecfg.New(livecfg.Snapshot{APIKey: "k", SoftCooldown: 600 * time.Second})})
	rec := doRequest(h, http.MethodPost, "/v1/chat/completions", `{"model":"m1","messages":[]}`)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(tokens) != 2 || tokens[0] != "ta" || tokens[1] != "tb" {
		t.Fatalf("tokens=%v want [ta tb]", tokens)
	}
	st, _ := e.pool.Status("a")
	if st.BreakerFails == 0 {
		t.Fatalf("account a breaker not fed: %+v", st)
	}
}

func TestUsageRecordedNonStreamAndStream(t *testing.T) {
	streamWithUsage := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"model\":\"m1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"+
			"data: {\"id\":\"c1\",\"model\":\"m1\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
			"data: {\"id\":\"c1\",\"model\":\"m1\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n"+
			"data: [DONE]\n\n")
	}
	e := newTestEnv(t, streamWithUsage)
	h := NewHandler(Config{Pool: e.pool, Upstream: e.up, OAuth: e.oauth, APIKey: "k",
		Usage: usage.New(""), Live: livecfg.New(livecfg.Snapshot{APIKey: "k", SoftCooldown: 600 * time.Second})})
	rec := doRequest(h, http.MethodPost, "/v1/chat/completions", `{"model":"m1","messages":[]}`)
	if rec.Code != 200 {
		t.Fatalf("non-stream status=%d body=%s", rec.Code, rec.Body.String())
	}
	st, _ := e.pool.Status("u1")
	if st.TokenUsage.PromptTokens != 10 || st.TokenUsage.CompletionTokens != 5 || st.TokenUsage.TotalTokens != 15 {
		t.Fatalf("non-stream usage=%+v", st.TokenUsage)
	}
	rec = doRequest(h, http.MethodPost, "/v1/chat/completions", `{"model":"m1","stream":true,"messages":[]}`)
	if rec.Code != 200 {
		t.Fatalf("stream status=%d body=%s", rec.Code, rec.Body.String())
	}
	st, _ = e.pool.Status("u1")
	if st.TokenUsage.PromptTokens != 20 || st.TokenUsage.CompletionTokens != 10 || st.TokenUsage.TotalTokens != 30 {
		t.Fatalf("stream usage=%+v", st.TokenUsage)
	}
}

func TestRotateBackoffRange(t *testing.T) {
	base := 20 * time.Millisecond
	d0 := rotateBackoff(base, 0)
	if d0 < 15*time.Millisecond || d0 > 25*time.Millisecond {
		t.Fatalf("d0=%v out of ±25%% range", d0)
	}
	d10 := rotateBackoff(base, 10)
	if d10 > 10*time.Second || d10 < 6*time.Second {
		t.Fatalf("d10=%v cap/jitter wrong", d10)
	}
}

func Test429BodyResetTimeParsed(t *testing.T) {
	reset := time.Now().Add(20 * time.Minute).In(upstream.SoftRateResetLoc()).Truncate(time.Second)
	body := `{"code":429,"message":"将在 ` + reset.Format("2006-01-02 15:04:05") + ` UTC+8 重置"}`
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, body)
	})
	h := NewHandler(Config{Pool: e.pool, Upstream: e.up, OAuth: e.oauth, APIKey: "k",
		SoftCooldown: 10 * time.Minute,
		Live:         livecfg.New(livecfg.Snapshot{APIKey: "k", SoftCooldown: 10 * time.Minute})})
	rec := doRequest(h, http.MethodPost, "/v1/chat/completions", `{"model":"m1","messages":[]}`)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	st, _ := e.pool.Status("u1")
	if d := st.Until.Sub(reset); d < -2*time.Second || d > 2*time.Second {
		t.Fatalf("until=%v want ~%v", st.Until, reset)
	}
}

func TestStreamBrokenRecordsStreamError(t *testing.T) {
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"model\":\"m1\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		if fl != nil {
			fl.Flush()
		}
		panic(http.ErrAbortHandler)
	})
	recLog := reqlog.New(reqlog.Config{})
	h := NewHandler(Config{Pool: e.pool, Upstream: e.up, OAuth: e.oauth, APIKey: "k",
		RequestLog: recLog, RotateBackoffBase: time.Millisecond,
		Live: livecfg.New(livecfg.Snapshot{APIKey: "k", SoftCooldown: 600 * time.Second})})
	rec := doRequest(h, http.MethodPost, "/v1/chat/completions", `{"model":"m1","stream":true,"messages":[]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	snap := recLog.Snapshot()
	if len(snap.Recent) == 0 {
		t.Fatal("no request event recorded")
	}
	if got := snap.Recent[len(snap.Recent)-1].Outcome; got != reqlog.OutcomeStreamError {
		t.Fatalf("outcome=%q want stream_error", got)
	}
}
