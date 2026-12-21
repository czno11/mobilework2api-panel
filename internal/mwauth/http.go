package mwauth

import (
	"net/http"
	"time"
)

// newDirectHTTPClient 认证网关专用 HTTP client：禁用环境代理（内网直连）、带 cookie jar。
func newDirectHTTPClient(timeout time.Duration) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = nil // 直连，不吃 HTTP(S)_PROXY
	jar, _ := newCookieJar()
	return &http.Client{Timeout: timeout, Transport: tr, Jar: jar}
}
