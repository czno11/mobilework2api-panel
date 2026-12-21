package upstream

import (
	"bufio"
	"encoding/json"
	"io"
	"sort"
	"strings"
	"time"
)

type aggToolCall struct {
	ID   string
	Name string
	Args strings.Builder
}

// AggregateSSE 把上游流式 SSE 聚合回 OpenAI 非流式结构。
// 空流/无可解析 data 行 → ErrEmptyStream。
func AggregateSSE(r io.Reader) (map[string]any, error) {
	if r == nil {
		return nil, ErrEmptyStream
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	var (
		respID       string
		model        string
		content      strings.Builder
		reasoning    strings.Builder
		toolCalls    = map[int]*aggToolCall{}
		finishReason string
		usage        map[string]any
		sawData      bool
	)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		payload := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if payload == "" {
			continue
		}
		if payload == "[DONE]" {
			break
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(payload), &obj); err != nil {
			continue
		}
		sawData = true
		if id, _ := obj["id"].(string); id != "" && respID == "" {
			respID = id
		}
		if m, _ := obj["model"].(string); m != "" && model == "" {
			model = m
		}
		if u, ok := obj["usage"].(map[string]any); ok && len(u) > 0 {
			usage = u
		}
		choices, _ := obj["choices"].([]any)
		if len(choices) == 0 {
			continue
		}
		ch, _ := choices[0].(map[string]any)
		if ch == nil {
			continue
		}
		if fr, _ := ch["finish_reason"].(string); fr != "" {
			finishReason = fr
		}
		delta, _ := ch["delta"].(map[string]any)
		if delta == nil {
			continue
		}
		if tc, ok := delta["content"].(string); ok && tc != "" {
			content.WriteString(tc)
		}
		if rc, ok := delta["reasoning_content"].(string); ok && rc != "" {
			reasoning.WriteString(rc)
		}
		tcs, _ := delta["tool_calls"].([]any)
		for _, rawTC := range tcs {
			tc, _ := rawTC.(map[string]any)
			if tc == nil {
				continue
			}
			idx := 0
			if v, ok := tc["index"].(float64); ok {
				idx = int(v)
			}
			entry := toolCalls[idx]
			if entry == nil {
				entry = &aggToolCall{}
				toolCalls[idx] = entry
			}
			if id, _ := tc["id"].(string); id != "" {
				entry.ID = id
			}
			if fn, ok := tc["function"].(map[string]any); ok {
				if name, _ := fn["name"].(string); name != "" {
					entry.Name = name
				}
				if args, _ := fn["arguments"].(string); args != "" {
					entry.Args.WriteString(args)
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if !sawData {
		return nil, ErrEmptyStream
	}
	if respID == "" {
		respID = "chatcmpl-" + randomHexBytes(8)
	}
	msg := map[string]any{"role": "assistant", "content": content.String()}
	if reasoning.Len() > 0 {
		msg["reasoning_content"] = reasoning.String()
	}
	if len(toolCalls) > 0 {
		keys := make([]int, 0, len(toolCalls))
		for k := range toolCalls {
			keys = append(keys, k)
		}
		sort.Ints(keys)
		list := make([]map[string]any, 0, len(keys))
		for _, k := range keys {
			tc := toolCalls[k]
			id := tc.ID
			if id == "" {
				id = "call_" + randomHexBytes(8)
			}
			args := tc.Args.String()
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			list = append(list, map[string]any{
				"id":   id,
				"type": "function",
				"function": map[string]any{
					"name":      tc.Name,
					"arguments": args,
				},
			})
		}
		msg["tool_calls"] = list
	}
	if finishReason == "" {
		finishReason = "stop"
	}
	resp := map[string]any{
		"id":      respID,
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       msg,
			"finish_reason": finishReason,
		}},
	}
	if usage != nil {
		resp["usage"] = usage
	}
	return resp, nil
}
