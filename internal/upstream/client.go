// Package upstream 封装 mobilework 上游聊天接口：
// 签名头、请求体改写（plugins/model/max_tokens/stream）、SSE 透传与聚合、
// 6 类错误分类、KeepAlive 传输。
package upstream

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	DefaultModel     = "GLM5.2"
	DefaultMaxTokens = 32768
)

// DefaultAllowedModels auto-router 默认允许模型表。
var DefaultAllowedModels = []string{"jiutian/jiutian-lan-236b", "deepseek/deepseek-v4-flash", "z.ai/glm-5.2"}

// ErrBaseNotConfigured 上游 chat base 未配置（gateway.chat_base 为空）。
var ErrBaseNotConfigured = errors.New("upstream base not configured: set gateway.chat_base")

// Client mobilework upstream 客户端。
type Client struct {
	HTTP     *http.Client // 短 RPC（refresh 等外部调用方）；ChatHTTP 用于 chat
	ChatHTTP *http.Client

	AppID        string
	AppKey       string
	Capability   string
	ChatBase     string // 完整 chat endpoint（如 http://<ip:port>/llm）
	UpstreamHost string // Host 头虚拟主机路由

	DefaultModel     string
	DefaultMaxTokens int
	AllowedModels    []string
	ModelAliases     map[string]string

	// Moma 为 true 时使用 MobileWork App 的 moma 网关模式：
	// Authorization: Bearer <token> + X-Ai-Domain/Industry/Scene-Name/App-Name 头（无签名头）。
	// false 时使用原始网关三签名头（AppID/AppKey/Capability）。
	Moma bool

	// 超时装配（装配期写入，运行期读）。
	HeaderTimeout time.Duration // 首字节（响应头）
	IdleTimeout   time.Duration // SSE 流中空闲
}

// New 构造默认 Client（连接池/KeepAlive/代理直连）。
func New() *Client {
	tr := newTransport()
	return &Client{
		HTTP:             &http.Client{Timeout: 120 * time.Second, Transport: tr},
		ChatHTTP:         &http.Client{Timeout: 0, Transport: tr},
		DefaultModel:     DefaultModel,
		DefaultMaxTokens: DefaultMaxTokens,
		AllowedModels:    append([]string(nil), DefaultAllowedModels...),
	}
}

// chatEndpoint 归一化 chat 端点：与官方 App gatewayTarget 一致，
// 未以 /chat/completions 结尾时自动补全。
func (c *Client) chatEndpoint() string {
	base := strings.TrimRight(strings.TrimSpace(c.ChatBase), "/")
	if strings.HasSuffix(base, "/chat/completions") {
		return base
	}
	return base + "/chat/completions"
}

func (c *Client) chatHTTP() *http.Client {
	if c != nil && c.ChatHTTP != nil {
		return c.ChatHTTP
	}
	if c != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) requireBase() error {
	if c == nil || strings.TrimSpace(c.ChatBase) == "" {
		return ErrBaseNotConfigured
	}
	return nil
}

// ChatStreamContext 发一次 chat 请求（强制 stream=true 的请求体由 PrepareRequest 生成）。
// 返回 200 的 SSE body（外包空闲监控）或错误分类 *Error。
func (c *Client) ChatStreamContext(ctx context.Context, token string, body []byte) (io.ReadCloser, int, []byte, error) {
	if err := c.requireBase(); err != nil {
		return nil, 0, nil, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.chatEndpoint(), strings.NewReader(string(body)))
	if err != nil {
		cancel()
		return nil, 0, nil, err
	}
	if c.Moma {
		c.setMomaHeaders(req, token)
	} else {
		h := c.SignedHeaders()
		for k, vals := range h {
			for _, v := range vals {
				req.Header.Set(k, v)
			}
		}
		req.Header.Set("Authorization", token)
		if strings.TrimSpace(c.UpstreamHost) != "" {
			req.Host = c.UpstreamHost
		}
	}
	resp, err := c.chatHTTP().Do(req)
	if err != nil {
		cancel()
		roundTripCloseIdle(c.chatHTTP().Transport)
		return nil, 0, nil, classifyTransportErr(err)
	}
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		cancel()
		roundTripCloseIdle(c.chatHTTP().Transport)
		uerr := ClassifyHTTP(resp.StatusCode, raw, parseRetryAfter(resp.Header))
		return nil, resp.StatusCode, raw, uerr
	}
	rc := monitorBody(resp.Body, c.IdleTimeout, cancel)
	return rc, http.StatusOK, nil, nil
}
