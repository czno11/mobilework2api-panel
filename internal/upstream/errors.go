package upstream

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// ErrKind 精简后的 6 类上游错误分类。
type ErrKind int

const (
	ErrNone       ErrKind = iota
	ErrAuth               // 401
	ErrRate               // 429
	ErrServer             // 5xx 或 200 空流/错误 JSON
	ErrBadRequest         // 4xx 其他
	ErrTimeout            // 超时
	ErrTransport          // 连接/传输错误
)

func (k ErrKind) String() string {
	switch k {
	case ErrNone:
		return "none"
	case ErrAuth:
		return "auth"
	case ErrRate:
		return "rate"
	case ErrServer:
		return "server"
	case ErrBadRequest:
		return "bad_request"
	case ErrTimeout:
		return "timeout"
	case ErrTransport:
		return "transport"
	default:
		return "unknown"
	}
}

// Error 携带分类、HTTP 状态、上游 body 原文与 Retry-After。
type Error struct {
	Kind       ErrKind
	Status     int
	Msg        string
	RetryAfter time.Duration
	Err        error
}

func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.Msg != "" {
		return fmt.Sprintf("upstream %s (status=%d): %s", e.Kind, e.Status, e.Msg)
	}
	if e.Err != nil {
		return fmt.Sprintf("upstream %s: %v", e.Kind, e.Err)
	}
	return fmt.Sprintf("upstream %s (status=%d)", e.Kind, e.Status)
}

func (e *Error) Unwrap() error { return e.Err }

// ErrEmptyStream 上游 200 但没有任何可解析的 SSE data 行（JSON 错误/空流）。
var ErrEmptyStream = errors.New("upstream returned empty or non-SSE stream")

// ClassifyHTTP 按 HTTP 状态与 body 分类错误。
func ClassifyHTTP(status int, body []byte, retryAfter time.Duration) *Error {
	kind := ErrBadRequest
	switch {
	case status == http.StatusUnauthorized:
		kind = ErrAuth
	case status == http.StatusTooManyRequests:
		kind = ErrRate
	case status >= 500:
		kind = ErrServer
	case status >= 400 && status < 500:
		kind = ErrBadRequest
	case status == http.StatusOK:
		kind = ErrNone
	}
	return &Error{Kind: kind, Status: status, Msg: strings.TrimSpace(string(body)), RetryAfter: retryAfter}
}

// Classify 按状态码文本分类（兼容旧调用）。
func Classify(status int, body string) ErrKind {
	return ClassifyHTTP(status, []byte(body), 0).Kind
}

// parseRetryAfter 解析 Retry-After 秒数。
func parseRetryAfter(h http.Header) time.Duration {
	if h == nil {
		return 0
	}
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return 0
	}
	if sec, err := strconv.Atoi(v); err == nil && sec > 0 {
		return time.Duration(sec) * time.Second
	}
	return 0
}

func classifyTransportErr(err error) *Error {
	if err == nil {
		return nil
	}
	kind := ErrTransport
	var ne interface{ Timeout() bool }
	if errors.As(err, &ne) && ne.Timeout() {
		kind = ErrTimeout
	}
	if errors.Is(err, context.DeadlineExceeded) {
		kind = ErrTimeout
	}
	return &Error{Kind: kind, Err: err}
}

// softRateResetLoc 上游限流文案中的重置时间固定按 UTC+8 解释。
var softRateResetLoc = time.FixedZone("UTC+8", 8*60*60)

// SoftRateResetLoc 暴露重置时间的固定时区（供测试断言）。
func SoftRateResetLoc() *time.Location { return softRateResetLoc }

const softRateTimeLayout = "2006-01-02 15:04:05"

var (
	reSoftRateResetCN = regexp.MustCompile(`将在 (.+?) 重置`)
	reSoftRateResetEN = regexp.MustCompile(`(?i)reset at (\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2})`)
)

// ParseRateReset 从限流响应 body 解析「将在 … 重置」时刻（UTC+8）。
func ParseRateReset(body string) (time.Time, bool) {
	m := reSoftRateResetCN.FindStringSubmatch(body)
	if len(m) < 2 {
		m = reSoftRateResetEN.FindStringSubmatch(body)
	}
	if len(m) < 2 {
		return time.Time{}, false
	}
	ts := strings.TrimSpace(m[1])
	ts = strings.TrimSuffix(ts, " UTC+8")
	t, err := time.ParseInLocation(softRateTimeLayout, ts, softRateResetLoc)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}
