package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"mobilework2api-panel/internal/logfmt"
	"mobilework2api-panel/internal/mwauth"
	"mobilework2api-panel/internal/reqlog"
	"mobilework2api-panel/internal/session"
	"mobilework2api-panel/internal/upstream"
)

// ---- Anthropic Messages API ↔ OpenAI Chat Completions 转换 ----
// 参考 ~/Documents/Code/proxy/proxy.py 的 anthropic_to_openai 与 SSE 转换逻辑。

func anthropicToOpenAI(body map[string]any) (map[string]any, bool) {
	messages := make([]any, 0)
	if sys := body["system"]; sys != nil {
		system := ""
		switch s := sys.(type) {
		case string:
			system = s
		case []any:
			parts := make([]string, 0, len(s))
			for _, p := range s {
				if m, ok := p.(map[string]any); ok {
					if t, ok := m["text"].(string); ok {
						parts = append(parts, t)
					}
				} else if p != nil {
					parts = append(parts, fmt.Sprint(p))
				}
			}
			system = strings.Join(parts, "\n")
		}
		if system != "" {
			messages = append(messages, map[string]any{"role": "system", "content": system})
		}
	}

	if rawMsgs, ok := body["messages"].([]any); ok {
		for _, rm := range rawMsgs {
			msg, _ := rm.(map[string]any)
			if msg == nil {
				continue
			}
			role, _ := msg["role"].(string)
			if role == "" {
				role = "user"
			}
			content := msg["content"]
			blocks, isBlocks := content.([]any)
			if !isBlocks {
				messages = append(messages, map[string]any{"role": role, "content": content})
				continue
			}
			textParts := make([]string, 0)
			var imageParts []any
			var toolCalls []any
			for _, rb := range blocks {
				block, _ := rb.(map[string]any)
				if block == nil {
					continue
				}
				btype, _ := block["type"].(string)
				switch btype {
				case "text":
					if t, ok := block["text"].(string); ok {
						textParts = append(textParts, t)
					}
				case "tool_use":
					input := block["input"]
					if input == nil {
						input = map[string]any{}
					}
					args, _ := json.Marshal(input)
					id, _ := block["id"].(string)
					if id == "" {
						id = genAnthropicID("toolu")
					}
					name, _ := block["name"].(string)
					toolCalls = append(toolCalls, map[string]any{
						"id":   id,
						"type": "function",
						"function": map[string]any{
							"name":      name,
							"arguments": string(args),
						},
					})
				case "tool_result":
					toolID, _ := block["tool_use_id"].(string)
					if toolID == "" {
						toolID = "unknown"
					}
					resText := ""
					switch res := block["content"].(type) {
					case string:
						resText = res
					case []any:
						parts := make([]string, 0, len(res))
						for _, rp := range res {
							if m, ok := rp.(map[string]any); ok {
								if t, ok := m["text"].(string); ok {
									parts = append(parts, t)
								}
							} else if rp != nil {
								parts = append(parts, fmt.Sprint(rp))
							}
						}
						resText = strings.Join(parts, "\n")
					default:
						if res != nil {
							resText = fmt.Sprint(res)
						}
					}
					textParts = append(textParts, fmt.Sprintf("[Tool Result for %s]:\n%s", toolID, resText))
				case "image":
					src, _ := block["source"].(map[string]any)
					if src == nil {
						continue
					}
					st, _ := src["type"].(string)
					switch st {
					case "base64":
						media, _ := src["media_type"].(string)
						if media == "" {
							media = "image/png"
						}
						data, _ := src["data"].(string)
						imageParts = append(imageParts, map[string]any{
							"type":      "image_url",
							"image_url": map[string]any{"url": "data:" + media + ";base64," + data},
						})
					case "url":
						u, _ := src["url"].(string)
						imageParts = append(imageParts, map[string]any{
							"type":      "image_url",
							"image_url": map[string]any{"url": u},
						})
					}
				default:
					log.Printf("WARN: [anthropic] 忽略不支持的 content block 类型: %s", btype)
				}
			}
			openaiMsg := map[string]any{"role": role}
			if len(imageParts) > 0 {
				parts := make([]any, 0, 1+len(imageParts))
				if joined := strings.Join(textParts, "\n"); joined != "" {
					parts = append(parts, map[string]any{"type": "text", "text": joined})
				}
				parts = append(parts, imageParts...)
				openaiMsg["content"] = parts
			} else if len(textParts) > 0 {
				openaiMsg["content"] = strings.Join(textParts, "\n")
			} else {
				openaiMsg["content"] = nil
			}
			if len(toolCalls) > 0 {
				openaiMsg["tool_calls"] = toolCalls
			}
			messages = append(messages, openaiMsg)
		}
	}

	stream := false
	if b, ok := body["stream"].(bool); ok {
		stream = b
	}
	payload := map[string]any{
		"messages":    messages,
		"stream":      stream,
		"temperature": 0.7,
	}
	if m, ok := body["model"].(string); ok && strings.TrimSpace(m) != "" {
		payload["model"] = m
	}
	if mt, ok := body["max_tokens"]; ok && mt != nil {
		payload["max_tokens"] = mt
	}
	if t, ok := body["temperature"]; ok && t != nil {
		payload["temperature"] = t
	}
	if p, ok := body["top_p"]; ok && p != nil {
		payload["top_p"] = p
	}
	if ss, ok := body["stop_sequences"].([]any); ok && len(ss) > 0 {
		payload["stop"] = ss
	}
	if tc, ok := body["tool_choice"].(map[string]any); ok {
		switch t, _ := tc["type"].(string); t {
		case "auto":
			payload["tool_choice"] = "auto"
		case "any":
			payload["tool_choice"] = "required"
		case "tool":
			if name, _ := tc["name"].(string); name != "" {
				payload["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": name}}
			}
		}
	}
	if tools, ok := body["tools"].([]any); ok && len(tools) > 0 {
		openAITools := make([]any, 0, len(tools))
		for _, rt := range tools {
			t, _ := rt.(map[string]any)
			if t == nil {
				continue
			}
			fn := t
			if f, ok := t["function"].(map[string]any); ok {
				fn = f
			}
			schema := fn["input_schema"]
			if schema == nil {
				schema = fn["parameters"]
			}
			if schema == nil {
				schema = map[string]any{}
			}
			openAITools = append(openAITools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        fn["name"],
					"description": stringOr(fn["description"], ""),
					"parameters":  schema,
				},
			})
		}
		payload["tools"] = openAITools
	}
	return payload, stream
}

func stringOr(v any, def string) string {
	if s, ok := v.(string); ok {
		return s
	}
	return def
}

func genAnthropicID(prefix string) string {
	return prefix + "_" + session.NewMessageID()
}

func mapStopReason(finish string) string {
	switch finish {
	case "tool_calls":
		return "tool_use"
	case "length":
		return "max_tokens"
	default:
		return "end_turn"
	}
}

func convertAnthropicResponse(agg map[string]any, requestedModel string) map[string]any {
	content := make([]any, 0)
	stopReason := "end_turn"
	msgText := ""
	var toolCalls []any
	finishReason := ""
	if choices, ok := agg["choices"].([]map[string]any); ok && len(choices) > 0 {
		ch := choices[0]
		if msg, ok := ch["message"].(map[string]any); ok {
			if t, ok := msg["content"].(string); ok {
				msgText = t
			}
			if tcs, ok := msg["tool_calls"].([]map[string]any); ok {
				toolCalls = make([]any, 0, len(tcs))
				for _, tc := range tcs {
					toolCalls = append(toolCalls, tc)
				}
			}
		}
		if fr, ok := ch["finish_reason"].(string); ok {
			finishReason = fr
		}
	} else if choices, ok := agg["choices"].([]any); ok && len(choices) > 0 {
		if ch, ok := choices[0].(map[string]any); ok {
			if msg, ok := ch["message"].(map[string]any); ok {
				msgText, _ = msg["content"].(string)
				if tcs, ok := msg["tool_calls"].([]any); ok {
					toolCalls = tcs
				}
			}
			finishReason, _ = ch["finish_reason"].(string)
		}
	}
	if msgText != "" {
		content = append(content, map[string]any{"type": "text", "text": msgText})
	}
	for _, raw := range toolCalls {
		tc, _ := raw.(map[string]any)
		if tc == nil {
			continue
		}
		id, _ := tc["id"].(string)
		if id == "" {
			id = genAnthropicID("toolu")
		}
		name := ""
		argsStr := "{}"
		if fn, ok := tc["function"].(map[string]any); ok {
			name, _ = fn["name"].(string)
			if a, ok := fn["arguments"].(string); ok && strings.TrimSpace(a) != "" {
				argsStr = a
			}
		}
		var input any = map[string]any{}
		dec := json.NewDecoder(strings.NewReader(argsStr))
		dec.UseNumber()
		if err := dec.Decode(&input); err != nil {
			input = map[string]any{}
		}
		content = append(content, map[string]any{
			"type":  "tool_use",
			"id":    id,
			"name":  name,
			"input": input,
		})
	}
	if finishReason != "" {
		stopReason = mapStopReason(finishReason)
	}
	usage := map[string]any{"input_tokens": 0, "output_tokens": 0}
	if u, ok := agg["usage"].(map[string]any); ok {
		usage["input_tokens"] = usageInt(u, "input_tokens", "prompt_tokens")
		usage["output_tokens"] = usageInt(u, "output_tokens", "completion_tokens")
		if details, ok := u["prompt_tokens_details"].(map[string]any); ok {
			if cached, ok := numberValue(details["cached_tokens"]); ok && cached > 0 {
				usage["cache_read_input_tokens"] = cached
			}
		}
	}
	model := requestedModel
	if model == "" {
		model, _ = agg["model"].(string)
	}
	return map[string]any{
		"id":            genAnthropicID("msg"),
		"type":          "message",
		"role":          "assistant",
		"model":         model,
		"content":       content,
		"stop_reason":   stopReason,
		"stop_sequence": nil,
		"usage":         usage,
	}
}

func usageInt(u map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := numberValue(u[k]); ok {
			return v
		}
	}
	return 0
}

func anthropicErrorType(status int) string {
	switch {
	case status == http.StatusBadRequest || status == http.StatusUnprocessableEntity:
		return "invalid_request_error"
	case status == http.StatusUnauthorized:
		return "authentication_error"
	case status == http.StatusForbidden:
		return "permission_error"
	case status == http.StatusNotFound:
		return "not_found_error"
	case status == http.StatusRequestEntityTooLarge:
		return "request_too_large"
	case status == http.StatusTooManyRequests:
		return "rate_limit_error"
	case status == 529:
		return "overloaded_error"
	case status >= 500:
		return "api_error"
	default:
		return "invalid_request_error"
	}
}

func writeAnthropicError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{
		"type": "error",
		"error": map[string]any{
			"type":    anthropicErrorType(status),
			"message": msg,
		},
	})
}

func writeAnthropicEvent(w io.Writer, flusher http.Flusher, event string, data any) error {
	buf := &bytes.Buffer{}
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(data); err != nil {
		return err
	}
	raw := bytes.TrimRight(buf.Bytes(), "\n")
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw); err != nil {
		return err
	}
	if flusher != nil {
		flusher.Flush()
	}
	return nil
}

// messages POST /v1/messages：Anthropic Messages API 兼容入口。
func (h *Handler) messages(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, "read body: "+err.Error())
		return
	}
	var raw map[string]any
	if err := json.Unmarshal(body, &raw); err != nil || raw == nil {
		writeAnthropicError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	openAI, _ := anthropicToOpenAI(raw)
	model, _ := raw["model"].(string)
	if strings.TrimSpace(model) == "" {
		model = h.cfg.Upstream.DefaultModel
	}
	prepared, err := json.Marshal(openAI)
	if err != nil {
		writeAnthropicError(w, http.StatusBadRequest, err.Error())
		return
	}
	h.serveChat(w, r, prepared, model, protoAnthropic)
}

// writeSuccessAnthropic 把上游 OpenAI SSE 响应转换/聚合为 Anthropic 格式。
func (h *Handler) writeSuccessAnthropic(w http.ResponseWriter, r *http.Request, acct *mwauth.Credential, rc io.ReadCloser, clientStream bool, started time.Time, requestedModel string, lastErr **upstream.Error) (bool, map[string]any, time.Duration, string) {
	if !clientStream {
		agg, err := upstream.AggregateSSE(rc)
		_ = rc.Close()
		if err != nil {
			ue := &upstream.Error{Kind: upstream.ErrServer, Status: http.StatusBadGateway, Msg: err.Error(), Err: err}
			applyErrorPolicy(h, acct.ID, ue)
			*lastErr = ue
			return false, nil, 0, ""
		}
		var respUsage map[string]any
		if u, ok := agg["usage"].(map[string]any); ok {
			respUsage = u
		}
		writeJSON(w, http.StatusOK, convertAnthropicResponse(agg, requestedModel))
		return true, respUsage, 0, reqlog.OutcomeSuccess
	}

	validated, err := upstream.ValidateSSEStream(rc)
	if err != nil {
		ue := &upstream.Error{Kind: upstream.ErrServer, Status: http.StatusBadGateway, Msg: err.Error(), Err: err}
		applyErrorPolicy(h, acct.ID, ue)
		*lastErr = ue
		return false, nil, 0, ""
	}
	defer validated.Close()
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}

	msgID := genAnthropicID("msg")
	if err := writeAnthropicEvent(w, flusher, "message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": msgID, "type": "message", "role": "assistant", "content": []any{},
			"model": requestedModel, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": 0, "output_tokens": 0},
		},
	}); err != nil {
		return true, nil, 0, reqlog.OutcomeInterrupted
	}

	toolMap := map[int]*anthropicStreamTool{}
	nextBlock := 0
	textStarted := false
	textBlock := -1
	finishReason := ""
	var respUsage map[string]any
	var ttfb time.Duration
	sawData := false

	br := bufio.NewReaderSize(validated, 64<<10)
	for {
		line, rerr := br.ReadString('\n')
		if len(line) > 0 {
			if ttfb == 0 {
				ttfb = time.Since(started)
			}
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if payload == "[DONE]" {
					break
				}
				var obj map[string]any
				if payload != "" && json.Unmarshal([]byte(payload), &obj) == nil {
					sawData = true
					if u, ok := obj["usage"].(map[string]any); ok && len(u) > 0 {
						respUsage = u
					}
					choices, _ := obj["choices"].([]any)
					if len(choices) > 0 {
						if ch, ok := choices[0].(map[string]any); ok {
							if fr, _ := ch["finish_reason"].(string); fr != "" {
								finishReason = fr
							}
							if delta, ok := ch["delta"].(map[string]any); ok {
								if text, ok := delta["content"].(string); ok && text != "" {
									if !textStarted {
										textBlock = nextBlock
										nextBlock++
										textStarted = true
										if err := writeAnthropicEvent(w, flusher, "content_block_start", map[string]any{
											"type": "content_block_start", "index": textBlock,
											"content_block": map[string]any{"type": "text", "text": ""},
										}); err != nil {
											return true, respUsage, ttfb, reqlog.OutcomeInterrupted
										}
									}
									if err := writeAnthropicEvent(w, flusher, "content_block_delta", map[string]any{
										"type": "content_block_delta", "index": textBlock,
										"delta": map[string]any{"type": "text_delta", "text": text},
									}); err != nil {
										return true, respUsage, ttfb, reqlog.OutcomeInterrupted
									}
								}
								if tcs, ok := delta["tool_calls"].([]any); ok {
									for _, rawTC := range tcs {
										tc, _ := rawTC.(map[string]any)
										if tc == nil {
											continue
										}
										idx := 0
										if v, ok := numberValue(tc["index"]); ok {
											idx = int(v)
										}
										st := toolMap[idx]
										if st == nil {
											st = &anthropicStreamTool{blockIdx: -1}
											toolMap[idx] = st
										}
										if id, _ := tc["id"].(string); id != "" {
											st.id = id
										}
										argsFrag := ""
										if fn, ok := tc["function"].(map[string]any); ok {
											if name, _ := fn["name"].(string); name != "" {
												st.name = name
											}
											argsFrag, _ = fn["arguments"].(string)
										}
										if st.blockIdx < 0 {
											st.argsBuf.WriteString(argsFrag)
											if st.name != "" {
												if err := openAnthropicToolBlock(w, flusher, st, &nextBlock); err != nil {
													return true, respUsage, ttfb, reqlog.OutcomeInterrupted
												}
											}
										} else if argsFrag != "" {
											if err := writeAnthropicEvent(w, flusher, "content_block_delta", map[string]any{
												"type": "content_block_delta", "index": st.blockIdx,
												"delta": map[string]any{"type": "input_json_delta", "partial_json": argsFrag},
											}); err != nil {
												return true, respUsage, ttfb, reqlog.OutcomeInterrupted
											}
										}
									}
								}
							}
						}
					}
				}
			}
		}
		if rerr != nil {
			if rerr != io.EOF && r.Context().Err() == nil {
				log.Printf("WARN: [server] anthropic stream read %s: %v", logfmt.UID8(acct.ID), rerr)
				return true, respUsage, ttfb, reqlog.OutcomeStreamError
			}
			if r.Context().Err() != nil {
				return true, respUsage, ttfb, reqlog.OutcomeInterrupted
			}
			break
		}
	}
	if !sawData {
		return true, respUsage, ttfb, reqlog.OutcomeStreamError
	}

	// 兜底：name 始终未到的工具块也要开启
	keys := make([]int, 0, len(toolMap))
	for k := range toolMap {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	for _, k := range keys {
		st := toolMap[k]
		if st.blockIdx < 0 {
			if err := openAnthropicToolBlock(w, flusher, st, &nextBlock); err != nil {
				return true, respUsage, ttfb, reqlog.OutcomeInterrupted
			}
		}
	}
	if textStarted {
		if err := writeAnthropicEvent(w, flusher, "content_block_stop", map[string]any{
			"type": "content_block_stop", "index": textBlock,
		}); err != nil {
			return true, respUsage, ttfb, reqlog.OutcomeInterrupted
		}
	}
	// 按块索引排序后关闭工具块
	blocks := make([]*anthropicStreamTool, 0, len(toolMap))
	for _, st := range toolMap {
		if st.blockIdx >= 0 {
			blocks = append(blocks, st)
		}
	}
	sort.Slice(blocks, func(i, j int) bool { return blocks[i].blockIdx < blocks[j].blockIdx })
	for _, st := range blocks {
		if err := writeAnthropicEvent(w, flusher, "content_block_stop", map[string]any{
			"type": "content_block_stop", "index": st.blockIdx,
		}); err != nil {
			return true, respUsage, ttfb, reqlog.OutcomeInterrupted
		}
	}
	outTokens := usageInt(respUsage, "output_tokens", "completion_tokens")
	if err := writeAnthropicEvent(w, flusher, "message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": mapStopReason(finishReason), "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": outTokens},
	}); err != nil {
		return true, respUsage, ttfb, reqlog.OutcomeInterrupted
	}
	if err := writeAnthropicEvent(w, flusher, "message_stop", map[string]any{"type": "message_stop"}); err != nil {
		return true, respUsage, ttfb, reqlog.OutcomeInterrupted
	}
	return true, respUsage, ttfb, reqlog.OutcomeSuccess
}

type anthropicStreamTool struct {
	id       string
	name     string
	argsBuf  strings.Builder
	blockIdx int
}

func openAnthropicToolBlock(w io.Writer, flusher http.Flusher, st *anthropicStreamTool, nextBlock *int) error {
	if st.id == "" {
		st.id = genAnthropicID("toolu")
	}
	st.blockIdx = *nextBlock
	*nextBlock = *nextBlock + 1
	if err := writeAnthropicEvent(w, flusher, "content_block_start", map[string]any{
		"type": "content_block_start", "index": st.blockIdx,
		"content_block": map[string]any{
			"type": "tool_use", "id": st.id, "name": st.name, "input": map[string]any{},
		},
	}); err != nil {
		return err
	}
	if st.argsBuf.Len() > 0 {
		if err := writeAnthropicEvent(w, flusher, "content_block_delta", map[string]any{
			"type": "content_block_delta", "index": st.blockIdx,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": st.argsBuf.String()},
		}); err != nil {
			return err
		}
		st.argsBuf.Reset()
	}
	return nil
}

var _ = errors.Is
