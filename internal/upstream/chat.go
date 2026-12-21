package upstream

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// PrepareRequest 改写客户端 OpenAI 请求体为 mobilework 上游形态：
//   - model 缺失/空 → default_model
//   - max_tokens 缺失 → default_max_tokens
//   - plugins 缺失 → auto-router + allowed_models
//   - enable_moderation 缺失 → false
//   - stream 强制 true（记录客户端原始 stream）
func (c *Client) PrepareRequest(raw []byte) ([]byte, bool, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		return nil, false, fmt.Errorf("invalid JSON body: %w", err)
	}
	if body == nil {
		return nil, false, errors.New("request body must be a JSON object")
	}
	clientStream, _ := body["stream"].(bool)

	if m, ok := body["model"]; !ok || strings.TrimSpace(fmt.Sprint(m)) == "" {
		model := c.DefaultModel
		if model == "" {
			model = DefaultModel
		}
		body["model"] = model
	}
	if model, ok := body["model"].(string); ok {
		if mapped, ok := c.ModelAliases[model]; ok && strings.TrimSpace(mapped) != "" {
			body["model"] = mapped
		}
	}
	if v, ok := body["max_tokens"]; !ok || v == nil {
		mt := c.DefaultMaxTokens
		if mt <= 0 {
			mt = DefaultMaxTokens
		}
		body["max_tokens"] = mt
	}
	if _, ok := body["plugins"]; !ok {
		allowed := c.AllowedModels
		if len(allowed) == 0 {
			allowed = DefaultAllowedModels
		}
		body["plugins"] = []map[string]any{{"id": "auto-router", "allowed_models": allowed}}
	}
	if _, ok := body["enable_moderation"]; !ok {
		body["enable_moderation"] = false
	}
	body["stream"] = true
	out, err := json.Marshal(body)
	if err != nil {
		return nil, false, err
	}
	return out, clientStream, nil
}

// ValidateSSEStream 校验 200 响应确实是 SSE：读取到首个可解析 data 行后才返回
// 可安全转发/聚合的流（保留已读字节）；空流或 JSON 错误体返回 ErrEmptyStream。
func ValidateSSEStream(rc io.ReadCloser) (io.ReadCloser, error) {
	if rc == nil {
		return nil, ErrEmptyStream
	}
	br := bufio.NewReaderSize(rc, 64<<10)
	var prefix bytes.Buffer
	for {
		line, err := br.ReadString('\n')
		if len(line) > 0 {
			prefix.WriteString(line)
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if payload == "[DONE]" {
					_ = rc.Close()
					return nil, fmt.Errorf("%w: only [DONE]", ErrEmptyStream)
				}
				var obj map[string]any
				if json.Unmarshal([]byte(payload), &obj) == nil {
					return &ssePrefixedReader{r: io.MultiReader(bytes.NewReader(prefix.Bytes()), br), rc: rc}, nil
				}
			}
		}
		if err != nil {
			_ = rc.Close()
			if errors.Is(err, io.EOF) {
				return nil, ErrEmptyStream
			}
			return nil, err
		}
	}
}

type ssePrefixedReader struct {
	r  io.Reader
	rc io.ReadCloser
}

func (s *ssePrefixedReader) Read(p []byte) (int, error) { return s.r.Read(p) }
func (s *ssePrefixedReader) Close() error               { return s.rc.Close() }
