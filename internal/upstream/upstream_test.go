package upstream

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestSignedHeadersFormulaAndPerAttemptVariation(t *testing.T) {
	c := New()
	c.AppID = "app1"
	c.AppKey = "secret"
	c.Capability = "longshortmem"
	h1 := c.SignedHeaders()
	h2 := c.SignedHeaders()
	if h1.Get("X-CurTime") == "" || h1.Get("X-Server-Param") == "" || h1.Get("X-CheckSum") == "" {
		t.Fatal("missing signed headers")
	}
	if h1.Get("X-Server-Param") == h2.Get("X-Server-Param") {
		t.Fatal("csid should vary per call")
	}
	decoded, err := base64.StdEncoding.DecodeString(h1.Get("X-Server-Param"))
	if err != nil {
		t.Fatal(err)
	}
	var param struct {
		AppID string `json:"appid"`
		CSID  string `json:"csid"`
	}
	if err := json.Unmarshal(decoded, &param); err != nil {
		t.Fatal(err)
	}
	if param.AppID != "app1" || !strings.HasPrefix(param.CSID, "app1longshortmem000000") || len(param.CSID) != len("app1")+24+32 {
		t.Fatalf("bad server param: %+v csid=%q", param, param.CSID)
	}
	sum := md5.Sum([]byte("secret" + h1.Get("X-CurTime") + h1.Get("X-Server-Param")))
	if got := hex.EncodeToString(sum[:]); got != h1.Get("X-CheckSum") {
		t.Fatalf("checksum=%q want %q", h1.Get("X-CheckSum"), got)
	}
}

func TestPrepareRequestDefaultsAndForceStream(t *testing.T) {
	c := New()
	c.AllowedModels = []string{"m1", "m2"}
	out, clientStream, err := c.PrepareRequest([]byte(`{"messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if clientStream {
		t.Fatal("client stream should be false")
	}
	var body map[string]any
	if err := json.Unmarshal(out, &body); err != nil {
		t.Fatal(err)
	}
	if body["model"] != DefaultModel || body["max_tokens"].(float64) != DefaultMaxTokens || body["stream"] != true || body["enable_moderation"] != false {
		t.Fatalf("unexpected body: %+v", body)
	}
	plugins := body["plugins"].([]any)
	p0 := plugins[0].(map[string]any)
	if p0["id"] != "auto-router" {
		t.Fatalf("plugins=%+v", plugins)
	}
	allowed := p0["allowed_models"].([]any)
	if len(allowed) != 2 || allowed[0] != "m1" || allowed[1] != "m2" {
		t.Fatalf("allowed=%v", allowed)
	}
	// 客户端显式传值应保留，stream=true 记录为 true
	out2, cs2, err := c.PrepareRequest([]byte(`{"model":"user-model","max_tokens":123,"stream":true,"plugins":[{"id":"x"}],"enable_moderation":true,"messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !cs2 {
		t.Fatal("client stream should be true")
	}
	var body2 map[string]any
	_ = json.Unmarshal(out2, &body2)
	if body2["model"] != "user-model" || body2["max_tokens"].(float64) != 123 || body2["enable_moderation"] != true {
		t.Fatalf("client values overwritten: %+v", body2)
	}
	pl := body2["plugins"].([]any)
	if pl[0].(map[string]any)["id"] != "x" {
		t.Fatalf("client plugins overwritten: %+v", pl)
	}
}

func TestChatStreamSendsSignedHeadersHostAndParsesStream(t *testing.T) {
	var gotAuth, gotHost, gotPath string
	var gotHeaders http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotHost = r.Host
		gotPath = r.URL.Path
		gotHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"model\":\"m\",\"choices\":[{\"delta\":{\"content\":\"你好\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	c := New()
	c.ChatBase = srv.URL + "/llm"
	c.ChatHTTP = srv.Client()
	c.AppID, c.AppKey = "app", "key"
	c.UpstreamHost = "moma.hq.cmcc"
	rc, status, _, err := c.ChatStreamContext(context.Background(), "raw-token", []byte(`{"messages":[]}`))
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	defer rc.Close()
	raw, _ := io.ReadAll(rc)
	if !strings.Contains(string(raw), "你好") {
		t.Fatalf("body=%q", raw)
	}
	if gotPath != "/llm/chat/completions" {
		t.Errorf("path=%q want /llm/chat/completions", gotPath)
	}
	if gotAuth != "raw-token" {
		t.Errorf("Authorization=%q want raw token (no Bearer prefix)", gotAuth)
	}
	if gotHost != "moma.hq.cmcc" {
		t.Errorf("Host=%q want moma.hq.cmcc", gotHost)
	}
	if gotHeaders.Get("X-Server-Param") == "" || gotHeaders.Get("X-CurTime") == "" || gotHeaders.Get("X-CheckSum") == "" {
		t.Errorf("missing signed headers: %v", gotHeaders)
	}
}

func TestChatStreamErrorsClassified(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   ErrKind
	}{
		{401, `{"message":"unauthorized"}`, ErrAuth},
		{429, `{"message":"rate limit"}`, ErrRate},
		{500, `{"message":"boom"}`, ErrServer},
		{400, `{"message":"bad"}`, ErrBadRequest},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		c := New()
		c.ChatBase = srv.URL
		c.ChatHTTP = srv.Client()
		_, status, body, err := c.ChatStreamContext(context.Background(), "t", []byte(`{}`))
		var ue *Error
		if !errors.As(err, &ue) || ue.Kind != tc.want || status != tc.status {
			t.Errorf("status=%d err=%v want kind %v", tc.status, err, tc.want)
		}
		if string(body) != tc.body {
			t.Errorf("body=%q want %q", body, tc.body)
		}
		srv.Close()
	}
}

func TestChatStreamTimeoutClassification(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(500 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	c := New()
	c.ChatBase = srv.URL
	c.ChatHTTP = &http.Client{Timeout: 50 * time.Millisecond, Transport: srv.Client().Transport}
	_, _, _, err := c.ChatStreamContext(context.Background(), "t", []byte(`{}`))
	var ue *Error
	if !errors.As(err, &ue) || ue.Kind != ErrTimeout {
		t.Fatalf("err=%v want ErrTimeout", err)
	}
}

func TestBaseNotConfigured(t *testing.T) {
	c := New()
	if _, _, _, err := c.ChatStreamContext(context.Background(), "t", []byte(`{}`)); !errors.Is(err, ErrBaseNotConfigured) {
		t.Fatalf("err=%v want ErrBaseNotConfigured", err)
	}
}

func TestValidateSSEStreamRejectsJSONErrorAndEmpty(t *testing.T) {
	for _, body := range []string{`{"error":"upstream json error"}`, "", "data: [DONE]\n\n"} {
		rc, err := ValidateSSEStream(io.NopCloser(strings.NewReader(body)))
		if err == nil {
			if rc != nil {
				_ = rc.Close()
			}
			t.Errorf("body=%q expected error", body)
		} else if !errors.Is(err, ErrEmptyStream) {
			t.Errorf("body=%q err=%v", body, err)
		}
	}
	raw := "event: x\ndata: {\"id\":\"a\"}\n\ndata: [DONE]\n\n"
	rc, err := ValidateSSEStream(io.NopCloser(strings.NewReader(raw)))
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != raw {
		t.Fatalf("prefix lost: %q", got)
	}
}

func TestAggregateSSEContentToolCallsAndUsage(t *testing.T) {
	stream := strings.Join([]string{
		`data: {"id":"cmpl-1","model":"z.ai/glm-5.2","choices":[{"delta":{"role":"assistant"}}]}`,
		`data: {"id":"cmpl-1","model":"z.ai/glm-5.2","choices":[{"delta":{"reasoning_content":"think "}}]}`,
		`data: {"id":"cmpl-1","model":"z.ai/glm-5.2","choices":[{"delta":{"content":"Hello "}}]}`,
		`data: {"id":"cmpl-1","model":"z.ai/glm-5.2","choices":[{"delta":{"content":"world"}}]}`,
		`data: {"id":"cmpl-1","model":"z.ai/glm-5.2","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":"}}]}}]}`,
		`data: {"id":"cmpl-1","model":"z.ai/glm-5.2","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"SH\"}"}}]}}]}`,
		`data: {"id":"cmpl-1","model":"z.ai/glm-5.2","choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
		`data: {"id":"cmpl-1","model":"z.ai/glm-5.2","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`,
		`data: [DONE]`,
		``,
	}, "\n\n")
	resp, err := AggregateSSE(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if resp["id"] != "cmpl-1" || resp["model"] != "z.ai/glm-5.2" {
		t.Fatalf("resp=%+v", resp)
	}
	choice := resp["choices"].([]map[string]any)[0]
	if choice["finish_reason"] != "tool_calls" {
		t.Fatalf("finish=%v", choice["finish_reason"])
	}
	msg := choice["message"].(map[string]any)
	if msg["content"] != "Hello world" {
		t.Fatalf("content=%v", msg["content"])
	}
	if msg["reasoning_content"] != "think " {
		t.Fatalf("reasoning_content=%v", msg["reasoning_content"])
	}
	tcs := msg["tool_calls"].([]map[string]any)
	if len(tcs) != 1 {
		t.Fatalf("tool_calls=%+v", tcs)
	}
	fn := tcs[0]["function"].(map[string]any)
	if tcs[0]["id"] != "call_1" || fn["name"] != "get_weather" || fn["arguments"] != `{"city":"SH"}` {
		t.Fatalf("tc=%+v", tcs[0])
	}
	usage := resp["usage"].(map[string]any)
	if usage["total_tokens"].(float64) != 15 {
		t.Fatalf("usage=%v", usage)
	}
}

func TestAggregateSSEEmpty(t *testing.T) {
	if _, err := AggregateSSE(bytes.NewReader([]byte("not sse"))); !errors.Is(err, ErrEmptyStream) {
		t.Fatalf("err=%v want ErrEmptyStream", err)
	}
}

func TestMomaModeHeadersAndAliasAndEndpoint(t *testing.T) {
	var gotHeaders http.Header
	var gotPath, gotAuth, gotHost string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeaders = r.Header.Clone()
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotHost = r.Host
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"a\",\"choices\":[]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	c := New()
	c.ChatBase = srv.URL + "/llm/v1"
	c.ChatHTTP = srv.Client()
	c.Moma = true
	c.ModelAliases = map[string]string{"moma-deepseek-v4-1-flash": "DeepSeek-V4.1-Flash"}
	out, _, err := c.PrepareRequest([]byte(`{"model":"moma-deepseek-v4-1-flash","messages":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	var sent map[string]any
	_ = json.Unmarshal(out, &sent)
	if sent["model"] != "DeepSeek-V4.1-Flash" {
		t.Fatalf("alias not rewritten: %v", sent["model"])
	}
	rc, status, _, err := c.ChatStreamContext(context.Background(), "tok", out)
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	_ = rc.Close()
	if gotPath != "/llm/v1/chat/completions" {
		t.Errorf("path=%q want /llm/v1/chat/completions", gotPath)
	}
	if gotAuth != "Bearer tok" {
		t.Errorf("Authorization=%q want Bearer tok", gotAuth)
	}
	if gotHeaders.Get("X-Server-Param") != "" || gotHeaders.Get("X-CheckSum") != "" {
		t.Errorf("moma mode must not send signed headers")
	}
	if gotHeaders.Get("X-Ai-App-Name") != "MobileWork" || gotHeaders.Get("X-Ai-Domain") == "" || gotHeaders.Get("X-Ai-Industry") == "" || gotHeaders.Get("X-Ai-Scene-Name") == "" {
		t.Errorf("missing moma headers: %v", gotHeaders)
	}
	if gotHeaders.Get("X-Ai-Domain") != url.QueryEscape("研发设计领域") {
		t.Errorf("X-Ai-Domain=%q", gotHeaders.Get("X-Ai-Domain"))
	}
	if gotHost != strings.TrimPrefix(srv.URL, "http://") {
		t.Errorf("Host=%q want URL host", gotHost)
	}
	if gotBody["enable_moderation"] != false || gotBody["stream"] != true {
		t.Errorf("body rewrite wrong: %+v", gotBody)
	}
}

func TestParseRateResetCNandEN(t *testing.T) {
	cn := `{"code":429,"message":"将在 2030-01-02 03:04:05 UTC+8 重置"}`
	got, ok := ParseRateReset(cn)
	if !ok || got.Format("2006-01-02 15:04:05") != "2030-01-02 03:04:05" {
		t.Fatalf("cn parse got=%v ok=%v", got, ok)
	}
	en := `rate limited, will reset at 2030-01-02 03:04:05 UTC+8`
	got, ok = ParseRateReset(en)
	if !ok || got.Format("2006-01-02 15:04:05") != "2030-01-02 03:04:05" {
		t.Fatalf("en parse got=%v ok=%v", got, ok)
	}
	if _, ok := ParseRateReset("no time here"); ok {
		t.Fatal("unexpected parse")
	}
}
