package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"mobilework2api-panel/internal/livecfg"
)

func TestAnthropicToOpenAIRequest(t *testing.T) {
	body := map[string]any{
		"model":          "moma-deepseek-v4-1-flash",
		"max_tokens":     float64(128),
		"system":         []any{map[string]any{"type": "text", "text": "sys1"}, map[string]any{"type": "text", "text": "sys2"}},
		"stop_sequences": []any{"END"},
		"top_p":          0.9,
		"tools":          []any{map[string]any{"name": "get_weather", "description": "w", "input_schema": map[string]any{"type": "object"}}},
		"tool_choice":    map[string]any{"type": "tool", "name": "get_weather"},
		"messages": []any{
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "hi"},
				map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "AAAA"}},
			}},
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "tool_use", "id": "toolu_1", "name": "get_weather", "input": map[string]any{"city": "SH"}},
			}},
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "toolu_1", "content": "sunny"},
			}},
		},
	}
	out, stream := anthropicToOpenAI(body)
	if stream {
		t.Fatal("stream should default false")
	}
	if out["model"] != "moma-deepseek-v4-1-flash" || out["max_tokens"].(float64) != 128 || out["temperature"].(float64) != 0.7 || out["top_p"].(float64) != 0.9 {
		t.Fatalf("payload head wrong: %+v", out)
	}
	if _, ok := out["stop"].([]any); !ok {
		t.Fatalf("stop_sequences not mapped: %+v", out["stop"])
	}
	tc := out["tool_choice"].(map[string]any)
	if tc["type"] != "function" || tc["function"].(map[string]any)["name"] != "get_weather" {
		t.Fatalf("tool_choice=%+v", tc)
	}
	tools := out["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["function"].(map[string]any)["name"] != "get_weather" {
		t.Fatalf("tools=%+v", tools)
	}
	msgs := out["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("messages len=%d: %+v", len(msgs), msgs)
	}
	if msgs[0].(map[string]any)["role"] != "system" || msgs[0].(map[string]any)["content"] != "sys1\nsys2" {
		t.Fatalf("system msg=%+v", msgs[0])
	}
	u1 := msgs[1].(map[string]any)
	parts := u1["content"].([]any)
	if len(parts) != 2 || parts[1].(map[string]any)["type"] != "image_url" {
		t.Fatalf("user image content=%+v", parts)
	}
	a1 := msgs[2].(map[string]any)
	if a1["role"] != "assistant" || a1["tool_calls"] == nil {
		t.Fatalf("assistant tool_calls=%+v", a1)
	}
	fn := a1["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)
	if !strings.Contains(fn["arguments"].(string), `"city"`) {
		t.Fatalf("tool args=%v", fn["arguments"])
	}
	u2 := msgs[3].(map[string]any)
	if got, _ := u2["content"].(string); !strings.Contains(got, "[Tool Result for toolu_1]") || !strings.Contains(got, "sunny") {
		t.Fatalf("tool result content=%v", u2["content"])
	}
}

func TestConvertAnthropicResponse(t *testing.T) {
	agg := map[string]any{
		"id": "cmpl-1", "model": "deepseek-v4.1-flash-1017",
		"choices": []map[string]any{{
			"message": map[string]any{
				"content": "hello",
				"tool_calls": []map[string]any{{
					"id": "call_1", "type": "function",
					"function": map[string]any{"name": "get_weather", "arguments": `{"city":"SH"}`},
				}},
			},
			"finish_reason": "tool_calls",
		}},
		"usage": map[string]any{"prompt_tokens": float64(10), "completion_tokens": float64(5), "total_tokens": float64(15)},
	}
	resp := convertAnthropicResponse(agg, "moma-deepseek-v4-1-flash")
	if resp["type"] != "message" || resp["role"] != "assistant" || resp["stop_reason"] != "tool_use" || resp["model"] != "moma-deepseek-v4-1-flash" {
		t.Fatalf("resp=%+v", resp)
	}
	if !strings.HasPrefix(resp["id"].(string), "msg_") {
		t.Fatalf("id=%v", resp["id"])
	}
	content := resp["content"].([]any)
	if len(content) != 2 || content[0].(map[string]any)["text"] != "hello" || content[1].(map[string]any)["type"] != "tool_use" {
		t.Fatalf("content=%+v", content)
	}
	input := content[1].(map[string]any)["input"].(map[string]any)
	if input["city"] != "SH" {
		t.Fatalf("input=%+v", input)
	}
	usage := resp["usage"].(map[string]any)
	if usage["input_tokens"].(int64) != 10 || usage["output_tokens"].(int64) != 5 {
		t.Fatalf("usage=%+v", usage)
	}
}

func doAnthropicRequest(h http.Handler, body string, useAPIKey bool) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if useAPIKey {
		req.Header.Set("x-api-key", "k")
	} else {
		req.Header.Set("Authorization", "Bearer k")
	}
	h.ServeHTTP(rec, req)
	return rec
}

func TestAnthropicEndpointNonStream(t *testing.T) {
	sse := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"model\":\"deepseek-v4.1-flash-1017\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"+
			"data: {\"id\":\"c1\",\"model\":\"deepseek-v4.1-flash-1017\",\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n"+
			"data: {\"id\":\"c1\",\"model\":\"deepseek-v4.1-flash-1017\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n"+
			"data: [DONE]\n\n")
	}
	e := newTestEnv(t, sse)
	h := NewHandler(Config{Pool: e.pool, Upstream: e.up, OAuth: e.oauth, APIKey: "k", RotateBackoffBase: time.Millisecond,
		Live: livecfg.New(livecfg.Snapshot{APIKey: "k", SoftCooldown: 600 * time.Second})})
	rec := doAnthropicRequest(h, `{"model":"moma-deepseek-v4-1-flash","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`, true)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["type"] != "message" || resp["role"] != "assistant" || resp["stop_reason"] != "end_turn" {
		t.Fatalf("resp=%+v", resp)
	}
	if resp["model"] != "moma-deepseek-v4-1-flash" {
		t.Fatalf("model=%v", resp["model"])
	}
	content := resp["content"].([]any)
	if len(content) != 1 || content[0].(map[string]any)["text"] != "hi" {
		t.Fatalf("content=%+v", content)
	}
	usage := resp["usage"].(map[string]any)
	if usage["input_tokens"].(float64) != 10 || usage["output_tokens"].(float64) != 5 {
		t.Fatalf("usage=%+v", usage)
	}
}

func TestAnthropicEndpointStreamTextAndTool(t *testing.T) {
	sse := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunks := []string{
			`{"id":"c1","model":"deepseek-v4.1-flash-1017","choices":[{"delta":{"content":"Hel"}}]}`,
			`{"id":"c1","model":"deepseek-v4.1-flash-1017","choices":[{"delta":{"content":"lo"}}]}`,
			`{"id":"c1","model":"deepseek-v4.1-flash-1017","choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":"}}]}}]}`,
			`{"id":"c1","model":"deepseek-v4.1-flash-1017","choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"SH\"}"}}]}}]}`,
			`{"id":"c1","model":"deepseek-v4.1-flash-1017","choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			`{"id":"c1","model":"deepseek-v4.1-flash-1017","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":8,"total_tokens":18}}`,
		}
		for _, c := range chunks {
			_, _ = io.WriteString(w, "data: "+c+"\n\n")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}
	e := newTestEnv(t, sse)
	h := NewHandler(Config{Pool: e.pool, Upstream: e.up, OAuth: e.oauth, APIKey: "k", RotateBackoffBase: time.Millisecond,
		Live: livecfg.New(livecfg.Snapshot{APIKey: "k", SoftCooldown: 600 * time.Second})})
	rec := doAnthropicRequest(h, `{"model":"moma-deepseek-v4-1-flash","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, false)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "text/event-stream") {
		t.Fatalf("content-type=%q", ct)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"event: message_start", "\"type\":\"message_start\"",
		"event: content_block_start", "\"type\":\"text\"", "\"text\":\"\"",
		"event: content_block_delta", "\"text\":\"Hel\"", "\"text\":\"lo\"",
		"\"type\":\"tool_use\"", "\"name\":\"get_weather\"",
		"\"type\":\"input_json_delta\"",
		"event: content_block_stop",
		"event: message_delta", "\"stop_reason\":\"tool_use\"",
		"event: message_stop",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("stream body missing %q\nbody=%s", want, body)
		}
	}
	if strings.Contains(body, "event: error") {
		t.Fatalf("unexpected error event: %s", body)
	}
}

func TestAnthropicEndpointAuthAndErrors(t *testing.T) {
	e := newTestEnv(t, func(w http.ResponseWriter, r *http.Request) { sseResponse(w) })
	h := NewHandler(Config{Pool: e.pool, Upstream: e.up, OAuth: e.oauth, APIKey: "k",
		Live: livecfg.New(livecfg.Snapshot{APIKey: "k", SoftCooldown: 600 * time.Second, HiddenModels: livecfg.NormalizeHiddenModels([]string{"m2"})})})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"m1","max_tokens":10,"messages":[]}`))
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"type":"authentication_error"`) {
		t.Fatalf("unauth status=%d body=%s", rec.Code, rec.Body.String())
	}
	// hidden model should return Anthropic error JSON (m2 hidden in newTestEnv live snapshot)
	rec = doAnthropicRequest(h, `{"model":"m2","max_tokens":10,"messages":[]}`, true)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"type":"error"`) {
		t.Fatalf("hidden status=%d body=%s", rec.Code, rec.Body.String())
	}
}
