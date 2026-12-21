// Package server 暴露 OpenAI 兼容 HTTP 接口（mobilework 上游）。
package server

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mobilework2api-panel/internal/httpauth"
	"mobilework2api-panel/internal/livecfg"
	"mobilework2api-panel/internal/logfmt"
	"mobilework2api-panel/internal/mwauth"
	"mobilework2api-panel/internal/pool"
	"mobilework2api-panel/internal/reqlog"
	"mobilework2api-panel/internal/session"
	"mobilework2api-panel/internal/upstream"
	"mobilework2api-panel/internal/usage"
)

// ServiceName 网关身份标识。
const ServiceName = "mobilework2api"

// chatProto 入站协议（输出格式）。
type chatProto int

const (
	protoOpenAI chatProto = iota
	protoAnthropic
)

// Config handler 依赖。
type Config struct {
	Pool              *pool.Pool
	Upstream          *upstream.Client
	OAuth             *mwauth.OAuthClient
	APIKey            string
	Live              *livecfg.Holder
	MaxRotate         int
	RotateBackoffBase time.Duration
	Session           *session.Router
	StickyCount       func() int
	RedisMode         string
	SoftCooldown      time.Duration
	AuthDeadCooldown  time.Duration
	RefreshSkew       time.Duration

	Panel http.Handler

	Usage            *usage.Recorder
	RequestLog       *reqlog.Recorder
	RecordClientInfo bool

	ModelsList   []string
	ModelsHidden []string
}

// Handler 主路由。
type Handler struct {
	cfg Config
	mux *http.ServeMux
}

// NewHandler 构建 handler。
func NewHandler(cfg Config) *Handler {
	if cfg.MaxRotate <= 0 {
		cfg.MaxRotate = 3
	}
	if cfg.RotateBackoffBase <= 0 {
		cfg.RotateBackoffBase = 500 * time.Millisecond
	}
	if cfg.SoftCooldown <= 0 {
		cfg.SoftCooldown = 600 * time.Second
	}
	if cfg.RefreshSkew <= 0 {
		cfg.RefreshSkew = time.Hour
	}
	if cfg.AuthDeadCooldown <= 0 {
		cfg.AuthDeadCooldown = 30 * time.Minute
	}
	h := &Handler{cfg: cfg, mux: http.NewServeMux()}
	h.mux.HandleFunc("POST /v1/chat/completions", h.withAuth(h.chatCompletions))
	h.mux.HandleFunc("POST /v1/messages", h.withAnthropicAuth(h.messages))
	h.mux.HandleFunc("GET /v1/models", h.withAuth(h.models))
	h.mux.HandleFunc("GET /status", h.withAuth(h.status))
	h.mux.HandleFunc("GET /healthz", h.healthz)
	if cfg.Panel != nil {
		h.mux.Handle("/panel/", cfg.Panel)
	}
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) loadLive() livecfg.Snapshot {
	if h.cfg.Live != nil {
		return h.cfg.Live.Load()
	}
	return livecfg.Snapshot{
		APIKey:           h.cfg.APIKey,
		SoftCooldown:     h.cfg.SoftCooldown,
		RecordClientInfo: h.cfg.RecordClientInfo,
		HiddenModels:     livecfg.NormalizeHiddenModels(h.cfg.ModelsHidden),
	}
}

func (h *Handler) softCooldown() time.Duration {
	if d := h.loadLive().SoftCooldown; d > 0 {
		return d
	}
	if h.cfg.SoftCooldown > 0 {
		return h.cfg.SoftCooldown
	}
	return 600 * time.Second
}

func (h *Handler) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !httpauth.VerifyBearer(r, h.loadLive().APIKey) {
			writeOpenAIError(w, http.StatusUnauthorized, "invalid_api_key", "missing or invalid API key", "")
			return
		}
		next(w, r)
	}
}

func (h *Handler) withAnthropicAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !httpauth.VerifyAPIKey(r, h.loadLive().APIKey) {
			writeAnthropicError(w, http.StatusUnauthorized, "missing or invalid API key")
			return
		}
		next(w, r)
	}
}

func (h *Handler) healthz(w http.ResponseWriter, r *http.Request) {
	total, healthy, _, _, _ := h.cfg.Pool.CountsDetailed()
	status := http.StatusOK
	if !h.cfg.Pool.ServableNow() {
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("X-Service", ServiceName)
	writeJSON(w, status, map[string]any{
		"healthy": healthy,
		"total":   total,
		"service": ServiceName,
	})
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	total, healthy, cooling, disabled, inFlightFull := h.cfg.Pool.CountsDetailed()
	sticky := 0
	if h.cfg.StickyCount != nil {
		sticky = h.cfg.StickyCount()
	}
	redisMode := h.cfg.RedisMode
	if redisMode == "" {
		redisMode = "noop"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"accounts":        h.cfg.Pool.List(),
		"total":           total,
		"healthy":         healthy,
		"cooling":         cooling,
		"disabled":        disabled,
		"in_flight_full":  inFlightFull,
		"sticky_sessions": sticky,
		"redis_mode":      redisMode,
		"model_locks":     h.cfg.Pool.ModelLockView(),
	})
}

func (h *Handler) models(w http.ResponseWriter, r *http.Request) {
	list := h.cfg.ModelsList
	if len(list) == 0 {
		list = upstream.DefaultAllowedModels
	}
	hidden := h.loadLive().HiddenModels
	data := make([]map[string]any, 0, len(list))
	for _, id := range list {
		if _, isHidden := hidden[id]; isHidden {
			continue
		}
		data = append(data, map[string]any{
			"id":       id,
			"object":   "model",
			"created":  0,
			"owned_by": "mobilework",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

func (h *Handler) chatCompletions(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "read body: "+err.Error(), "")
		return
	}
	var peek struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	if json.Unmarshal(body, &peek) != nil {
		writeOpenAIError(w, http.StatusBadRequest, "invalid_request", "invalid JSON body", "")
		return
	}
	if peek.Model == "" {
		peek.Model = h.cfg.Upstream.DefaultModel
	}
	h.serveChat(w, r, body, peek.Model, protoOpenAI)
}

// serveChat 通用对话主流程：OpenAI / Anthropic 两种入站协议共用选号、轮转、粘性、
// 用量记录与上游调用；body 为准备发给上游的 OpenAI 兼容请求体。
func (h *Handler) serveChat(w http.ResponseWriter, r *http.Request, body []byte, requestedModel string, proto chatProto) {
	start := time.Now()
	if _, isHidden := h.loadLive().HiddenModels[requestedModel]; isHidden {
		if proto == protoAnthropic {
			writeAnthropicError(w, http.StatusBadRequest, "model not available: "+requestedModel)
		} else {
			writeOpenAIError(w, http.StatusBadRequest, "model_not_found", "model not available: "+requestedModel, "")
		}
		return
	}
	sessKey := session.ExtractKey(body)
	prepared, clientStream, err := h.cfg.Upstream.PrepareRequest(body)
	if err != nil {
		if proto == protoAnthropic {
			writeAnthropicError(w, http.StatusBadRequest, err.Error())
		} else {
			writeOpenAIError(w, http.StatusBadRequest, "invalid_request", err.Error(), "")
		}
		return
	}

	event := reqlog.Event{
		Time: start, RequestID: reqlog.NewRequestID(), Path: r.URL.Path,
		Model: requestedModel, Outcome: reqlog.OutcomeSuccess,
	}
	if h.cfg.RecordClientInfo {
		event.ClientIP = extractClientIP(r)
		event.UserAgent = truncate(r.UserAgent(), 200)
	}
	attempts := 0
	var stats attemptStats
	if h.cfg.RequestLog != nil {
		h.cfg.RequestLog.Begin()
	}
	defer func() {
		event.DurationMs = time.Since(start).Milliseconds()
		if event.DurationMs < 1 {
			event.DurationMs = 1
		}
		event.Attempts = attempts
		if event.Status == 0 {
			event.Status = http.StatusOK
		}
		event.OK = event.Status >= 200 && event.Status < 300 && event.Outcome == reqlog.OutcomeSuccess
		if h.cfg.RequestLog != nil {
			h.cfg.RequestLog.Record(event)
		}
		logChatRow(event)
	}()

	tried := map[string]bool{}
	stickyUID := ""
	stickyTried := false
	var lastErr *upstream.Error
	for attempts < h.cfg.MaxRotate {
		var acct *mwauth.Credential
		if h.cfg.Session != nil && sessKey != "" && !stickyTried {
			if uid, ok := h.cfg.Session.LookupForModel(sessKey, requestedModel); ok && !tried[uid] {
				acct = h.cfg.Pool.PickByUIDForModel(uid, requestedModel)
				if acct != nil {
					stickyUID = uid
					stickyTried = true
				}
			}
		}
		if acct == nil {
			acct = h.cfg.Pool.PickExcludingForModel(tried, requestedModel)
		}
		if acct == nil {
			break
		}
		uid := acct.ID
		tried[uid] = true
		if !h.cfg.Pool.Acquire(uid) {
			continue
		}
		attempts++
		event.Account = logfmt.UID8(uid)
		stats = attemptStats{}
		ok := h.tryAccount(w, r, acct, prepared, clientStream, requestedModel, start, &lastErr, &stats, proto)
		h.cfg.Pool.Release(uid)
		if ok {
			event.Status = http.StatusOK
			if stats.outcome != "" {
				event.Outcome = stats.outcome
			}
			event.TTFBMs = stats.ttfb.Milliseconds()
			if stats.usage != nil {
				if v, ok := numberValue(stats.usage["prompt_tokens"]); ok {
					event.PromptTokens = v
				}
				if v, ok := numberValue(stats.usage["completion_tokens"]); ok {
					event.CompletionTokens = v
				}
				if v, ok := numberValue(stats.usage["total_tokens"]); ok {
					event.TotalTokens = v
				}
			}
			h.cfg.Pool.NoteSuccess(uid)
			if h.cfg.Session != nil && sessKey != "" {
				h.cfg.Session.Bind(sessKey, uid)
			}
			return
		}
		if stickyUID != "" && uid == stickyUID {
			if h.cfg.Session != nil && sessKey != "" {
				h.cfg.Session.Unbind(sessKey)
			}
			stickyUID = ""
		}
		if lastErr != nil && lastErr.Kind == upstream.ErrBadRequest {
			event.Status = lastErr.Status
			event.Outcome = reqlog.OutcomeHTTPError
			writeUpstreamErrorProto(w, proto, lastErr)
			return
		}
		if lastErr != nil && lastErr.Kind == upstream.ErrAuth {
			// token 已续期仍 401：账号凭证失效，硬冷却等待人工/后台恢复。
			h.cfg.Pool.CooldownFor(uid, pool.CoolHard, h.cfg.AuthDeadCooldown, "token dead")
		}
		if attempts < h.cfg.MaxRotate {
			if !sleepCtx(r.Context(), rotateBackoff(h.cfg.RotateBackoffBase, attempts-1)) {
				event.Outcome = reqlog.OutcomeInterrupted
				return
			}
		}
	}
	if lastErr != nil {
		// 全部尝试失败：按上游错误映射 HTTP 状态（502/429/401）。
		event.Status = httpStatusForKind(lastErr.Kind)
		event.Outcome = reqlog.OutcomeHTTPError
		writeUpstreamErrorProto(w, proto, lastErr)
		return
	}
	event.Status = http.StatusServiceUnavailable
	event.Outcome = reqlog.OutcomeHTTPError
	if proto == protoAnthropic {
		writeAnthropicError(w, http.StatusServiceUnavailable, "all accounts are temporarily unavailable, please retry later")
		return
	}
	writeOpenAIError(w, http.StatusServiceUnavailable, "no_healthy_account",
		"all accounts are temporarily unavailable, please retry later",
		"no healthy account available in pool; check /status or retry later")
}

type attemptStats struct {
	usage   map[string]any
	ttfb    time.Duration
	outcome string
}

const rotateBackoffMax = 8 * time.Second

// rotateBackoff 计算第 i 次换号退避：base × 2^i，封顶 8s，±25% 抖动。
func rotateBackoff(base time.Duration, i int) time.Duration {
	if i < 0 {
		i = 0
	}
	d := base
	for j := 0; j < i && d < rotateBackoffMax; j++ {
		d *= 2
	}
	if d > rotateBackoffMax {
		d = rotateBackoffMax
	}
	jitter := 0.75 + rand.Float64()*0.5
	return time.Duration(float64(d) * jitter)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// tryAccount 在单个账号上发起请求（含 401 强制续期重放一次）。成功时已写响应并返回 true。
func (h *Handler) tryAccount(w http.ResponseWriter, r *http.Request, acct *mwauth.Credential, prepared []byte, clientStream bool, model string, started time.Time, lastErr **upstream.Error, stats *attemptStats, proto chatProto) bool {
	uid := acct.ID
	token := acct.AccessTokenValue()
	if token == "" {
		h.recordAttempt(uid, model, started, 0, nil, false, 0)
		*lastErr = &upstream.Error{Kind: upstream.ErrAuth, Status: http.StatusUnauthorized, Msg: "empty access token"}
		return false
	}
	if acct.NeedsRenew(time.Now(), h.cfg.RefreshSkew) && h.cfg.OAuth != nil {
		if _, err := acct.Renew(r.Context(), h.cfg.OAuth); err != nil {
			if errors.Is(err, mwauth.ErrTokenDead) {
				h.recordAttempt(uid, model, started, 0, nil, false, 0)
				*lastErr = &upstream.Error{Kind: upstream.ErrAuth, Status: http.StatusUnauthorized, Msg: err.Error(), Err: err}
				return false
			}
			log.Printf("WARN: [server] renew %s: %v", logfmt.UID8(uid), err)
		} else {
			token = acct.AccessTokenValue()
		}
	}
	for attempt := 0; attempt < 2; attempt++ {
		rc, _, _, err := h.cfg.Upstream.ChatStreamContext(r.Context(), token, prepared)
		if err == nil {
			var ok bool
			var respUsage map[string]any
			var ttfb time.Duration
			var outcome string
			if proto == protoAnthropic {
				ok, respUsage, ttfb, outcome = h.writeSuccessAnthropic(w, r, acct, rc, clientStream, started, model, lastErr)
			} else {
				ok, respUsage, ttfb, outcome = h.writeSuccess(w, r, acct, rc, clientStream, started, lastErr)
			}
			recordOK := ok && outcome != reqlog.OutcomeStreamError
			h.recordAttempt(uid, model, started, ttfb, respUsage, recordOK, 0)
			if ok {
				stats.usage = respUsage
				stats.ttfb = ttfb
				stats.outcome = outcome
			}
			return ok
		}
		var ue *upstream.Error
		if !errors.As(err, &ue) {
			ue = &upstream.Error{Kind: upstream.ErrTransport, Err: err}
		}
		if ue.Kind == upstream.ErrAuth && attempt == 0 && h.cfg.OAuth != nil && acct.AccessTokenValue() != "" {
			// 401 兜底：强制续期一次后重放（同一账号），仍失败不再循环。
			if newTok, rerr := acct.ForceRenew(r.Context(), h.cfg.OAuth); rerr == nil && newTok != "" {
				token = newTok
				continue
			} else if errors.Is(rerr, mwauth.ErrTokenDead) {
				ue.Msg = rerr.Error()
			}
		}
		applyErrorPolicy(h, uid, ue)
		h.recordAttempt(uid, model, started, 0, nil, false, 0)
		*lastErr = ue
		return false
	}
	return false
}

func (h *Handler) writeSuccess(w http.ResponseWriter, r *http.Request, acct *mwauth.Credential, rc io.ReadCloser, clientStream bool, started time.Time, lastErr **upstream.Error) (bool, map[string]any, time.Duration, string) {
	if !clientStream {
		resp, err := upstream.AggregateSSE(rc)
		_ = rc.Close()
		if err != nil {
			ue := &upstream.Error{Kind: upstream.ErrServer, Status: http.StatusBadGateway, Msg: err.Error(), Err: err}
			applyErrorPolicy(h, acct.ID, ue)
			*lastErr = ue
			return false, nil, 0, ""
		}
		var respUsage map[string]any
		if u, ok := resp["usage"].(map[string]any); ok {
			respUsage = u
		}
		writeJSON(w, http.StatusOK, resp)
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
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	if flusher != nil {
		flusher.Flush()
	}
	br := bufio.NewReaderSize(validated, 64<<10)
	var (
		respUsage map[string]any
		ttfb      time.Duration
	)
	for {
		line, rerr := br.ReadString('\n')
		if len(line) > 0 {
			if ttfb == 0 {
				ttfb = time.Since(started)
			}
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "data:") {
				payload := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if payload != "" && payload != "[DONE]" {
					var obj map[string]any
					if json.Unmarshal([]byte(payload), &obj) == nil {
						if u, ok := obj["usage"].(map[string]any); ok && len(u) > 0 {
							respUsage = u
						}
					}
				}
			}
			if _, werr := w.Write([]byte(line)); werr != nil {
				return true, respUsage, ttfb, reqlog.OutcomeInterrupted // 客户端断开：不算上游失败
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if rerr != nil {
			if rerr != io.EOF && r.Context().Err() == nil {
				log.Printf("WARN: [server] stream read %s: %v", logfmt.UID8(acct.ID), rerr)
				return true, respUsage, ttfb, reqlog.OutcomeStreamError
			}
			if r.Context().Err() != nil {
				return true, respUsage, ttfb, reqlog.OutcomeInterrupted
			}
			break
		}
	}
	return true, respUsage, ttfb, reqlog.OutcomeSuccess
}

// recordAttempt 把一次账号尝试写入 pool 累计器与 usage 分桶（含失败尝试）。
func (h *Handler) recordAttempt(uid, model string, started time.Time, ttfb time.Duration, respUsage map[string]any, ok bool, _ int) {
	latencyMs := time.Since(started).Milliseconds()
	if latencyMs < 1 {
		latencyMs = 1
	}
	delta := pool.TokenUsageDelta{Model: model, HasLatencyMs: true, LatencyMs: latencyMs}
	ud := usage.Delta{LatencyMs: latencyMs, HasLatency: true}
	if ttfb > 0 {
		ud.HasTPS = true
	}
	if respUsage != nil {
		pt, hasPT := numberValue(respUsage["prompt_tokens"])
		ct, hasCT := numberValue(respUsage["completion_tokens"])
		tt, hasTT := numberValue(respUsage["total_tokens"])
		if hasPT {
			delta.HasPromptTokens, delta.PromptTokens = true, pt
			ud.HasPromptTokens, ud.PromptTokens = true, pt
		}
		if hasCT {
			delta.HasCompletionTokens, delta.CompletionTokens = true, ct
			ud.HasCompletion, ud.CompletionTokens = true, ct
		}
		if hasTT {
			delta.HasTotalTokens, delta.TotalTokens = true, tt
			ud.HasTotal, ud.TotalTokens = true, tt
		}
		// 前缀缓存命中（OpenAI prompt_tokens_details.cached_tokens 等）
		if details, ok := respUsage["prompt_tokens_details"].(map[string]any); ok {
			if hit, ok := numberValue(details["cached_tokens"]); ok && hasPT {
				ud.HasCacheTokens = true
				ud.CacheHitTokens = hit
				ud.CacheMissTokens = pt - hit
				if ud.CacheMissTokens < 0 {
					ud.CacheMissTokens = 0
				}
			}
		}
		ud.HasCredit = false
	}
	h.cfg.Pool.RecordTokenUsage(uid, delta)
	if h.cfg.Usage != nil {
		h.cfg.Usage.Add(time.Now(), uid, model, ud, ok)
	}
}

func numberValue(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		return int64(n), true
	case json.Number:
		i, err := n.Int64()
		return i, err == nil
	case int:
		return int64(n), true
	case int64:
		return n, true
	}
	return 0, false
}

func applyErrorPolicy(h *Handler, uid string, ue *upstream.Error) {
	switch ue.Kind {
	case upstream.ErrRate:
		var resetAt time.Time
		if parsed, ok := upstream.ParseRateReset(ue.Msg); ok {
			resetAt = parsed
		} else if ue.RetryAfter > 0 {
			resetAt = time.Now().Add(ue.RetryAfter)
		}
		h.cfg.Pool.CooldownSoftRate(uid, h.softCooldown(), resetAt, ue.Msg)
	case upstream.ErrServer:
		h.cfg.Pool.NoteError(uid)
	case upstream.ErrTimeout, upstream.ErrTransport:
		h.cfg.Pool.NoteFailures(uid)
	case upstream.ErrAuth, upstream.ErrBadRequest, upstream.ErrNone:
		// ErrAuth 由调用方冷却；BadRequest 不罚号。
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeOpenAIError(w http.ResponseWriter, status int, code, message, hint string) {
	errObj := map[string]any{
		"code":    code,
		"message": message,
		"type":    "api_error",
	}
	if hint != "" {
		errObj["gateway_hint"] = hint
	}
	writeJSON(w, status, map[string]any{"error": errObj})
}

func writeUpstreamError(w http.ResponseWriter, ue *upstream.Error) {
	status := httpStatusForKind(ue.Kind)
	if ue.Status >= 400 && ue.Status < 500 {
		status = ue.Status
	}
	code := "upstream_" + ue.Kind.String()
	msg := ue.Msg
	if msg == "" {
		msg = ue.Error()
	}
	hint := ""
	if ue.RetryAfter > 0 {
		hint = "retry after " + ue.RetryAfter.String()
	}
	writeOpenAIError(w, status, code, msg, hint)
}

func writeUpstreamErrorProto(w http.ResponseWriter, proto chatProto, ue *upstream.Error) {
	if proto == protoAnthropic {
		status := httpStatusForKind(ue.Kind)
		if ue.Status >= 400 && ue.Status < 500 {
			status = ue.Status
		}
		msg := ue.Msg
		if msg == "" {
			msg = ue.Error()
		}
		writeAnthropicError(w, status, msg)
		return
	}
	writeUpstreamError(w, ue)
}

func httpStatusForKind(k upstream.ErrKind) int {
	switch k {
	case upstream.ErrAuth:
		return http.StatusUnauthorized
	case upstream.ErrRate:
		return http.StatusTooManyRequests
	case upstream.ErrBadRequest:
		return http.StatusBadRequest
	default:
		return http.StatusBadGateway
	}
}

func extractClientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if i := strings.IndexByte(xff, ','); i >= 0 {
			return strings.TrimSpace(xff[:i])
		}
		return strings.TrimSpace(xff)
	}
	return strings.TrimSpace(r.Header.Get("X-Real-IP"))
}

func truncate(s string, max int) string {
	if len(s) > max {
		return s[:max]
	}
	return s
}

// 对话表格日志：每请求一行写入 chatLogOut（main 注入 stdout + 面板环形缓冲）。
var (
	chatLogOut io.Writer = io.Discard
	chatLogMu  sync.Mutex
	chatLogSeq atomic.Int64
)

// SetChatLogOutput 接线聊天日志输出目标。
func SetChatLogOutput(w io.Writer) {
	if w != nil {
		chatLogOut = w
	}
}

func logChatRow(e reqlog.Event) {
	chatLogMu.Lock()
	w := chatLogOut
	chatLogMu.Unlock()
	if w == nil || w == io.Discard {
		return
	}
	n := chatLogSeq.Add(1)
	_, _ = fmt.Fprintf(w, "| #%03d | %s | %s | %d | uid=%s | dur=%dms | ttfb=%dms | toks=%d |\n",
		n, e.Model, e.Outcome, e.Status, e.Account, e.DurationMs, e.TTFBMs,
		e.TotalTokens)
}

var _ = strings.TrimSpace
