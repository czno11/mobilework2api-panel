package upstream

import (
	"crypto/tls"
	"net"
	"net/http"
	"time"
)

const (
	dialTimeout         = 10 * time.Second
	tlsHandshakeTimeout = 10 * time.Second
	idleConnTimeout     = 30 * time.Second
	// responseHeaderTimeout 聊天 SSE 首字节前（响应头）默认上限（可被 config 覆盖）。
	responseHeaderTimeout = 60 * time.Second
	// 连接池：proxy 侧 pool_connections=20 / pool_maxsize=50。
	maxIdleConns        = 50
	maxIdleConnsPerHost = 50
)

// newDialer 出站拨号器：10s 建连超时 + 激进 TCP keepalive
// （空闲 10s / 间隔 10s / 8 次，防中间设备 60s 静默 RST）。
func newDialer() *net.Dialer {
	return &net.Dialer{
		Timeout: dialTimeout,
		KeepAliveConfig: net.KeepAliveConfig{
			Enable:   true,
			Idle:     10 * time.Second,
			Interval: 10 * time.Second,
			Count:    8,
		},
	}
}

// newTransport 构造共享出站 Transport：禁用 h2、TLS 握手超时、连接池 20/50 语义、
// 不吃环境代理（内网上游直连）。
func newTransport() *http.Transport {
	d := newDialer()
	return &http.Transport{
		DialContext:           d.DialContext,
		TLSNextProto:          make(map[string]func(authority string, c *tls.Conn) http.RoundTripper),
		TLSHandshakeTimeout:   tlsHandshakeTimeout,
		MaxIdleConns:          maxIdleConns,
		MaxIdleConnsPerHost:   maxIdleConnsPerHost,
		IdleConnTimeout:       idleConnTimeout,
		ResponseHeaderTimeout: responseHeaderTimeout,
		Proxy:                 nil,
	}
}

func roundTripCloseIdle(rt http.RoundTripper) {
	if ci, ok := rt.(interface{ CloseIdleConnections() }); ok {
		ci.CloseIdleConnections()
	}
}
