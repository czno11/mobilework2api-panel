package upstream

import (
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultCapability = "longshortmem"
	capabilityWidth   = 24
)

// CapabilityPadded 对齐 capability ljust(24, "0")。
func (c *Client) capabilityPadded() string {
	cap := c.Capability
	if strings.TrimSpace(cap) == "" {
		cap = DefaultCapability
	}
	if len(cap) < capabilityWidth {
		cap += strings.Repeat("0", capabilityWidth-len(cap))
	}
	return cap
}

// SignedHeaders 生成三签名头（appid/csid → X-Server-Param，X-CurTime，X-CheckSum）。
// 每次重试必须重新调用（csid 随机且时间戳刷新）。
func (c *Client) SignedHeaders() http.Header {
	appid := c.AppID
	cap := c.capabilityPadded()
	randHex := randomHexBytes(16)
	csid := appid + cap + randHex
	qAppID, _ := json.Marshal(appid)
	qCSID, _ := json.Marshal(csid)
	// 与 proxy json.dumps({"appid":..., "csid":...}, sort_keys=True) 输出一致（含空格）。
	paramJSON := fmt.Sprintf(`{"appid": %s, "csid": %s}`, qAppID, qCSID)
	xServerParam := base64.StdEncoding.EncodeToString([]byte(paramJSON))
	xCurTime := strconv.FormatInt(time.Now().Unix(), 10)
	sum := md5.Sum([]byte(c.AppKey + xCurTime + xServerParam))
	xCheckSum := hex.EncodeToString(sum[:])
	h := http.Header{}
	h.Set("Content-Type", "application/json; charset=utf-8")
	h.Set("Accept", "text/event-stream, application/json")
	h.Set("X-Server-Param", xServerParam)
	h.Set("X-CurTime", xCurTime)
	h.Set("X-CheckSum", xCheckSum)
	return h
}

func randomHexBytes(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		// 极端失败回落时间戳（保持 csid 唯一性即可）。
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

// MobileWork App moma 网关专属头（model-proxy.mjs 的 cr 常量）。
const (
	momaDomain   = "研发设计领域"
	momaIndustry = "科创管理领域"
	momaScene    = "研发需求管理"
)

func encodeURIComponent(s string) string { return url.QueryEscape(s) }

// setMomaHeaders 按官方 App 的 moma 模式设置请求头（不发送三签名头）。
func (c *Client) setMomaHeaders(req *http.Request, token string) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream, application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-Ai-Domain", encodeURIComponent(momaDomain))
	req.Header.Set("X-Ai-Industry", encodeURIComponent(momaIndustry))
	req.Header.Set("X-Ai-Scene-Name", encodeURIComponent(momaScene))
	req.Header.Set("X-Ai-App-Name", "MobileWork")
	if strings.TrimSpace(c.UpstreamHost) != "" {
		req.Host = c.UpstreamHost
	}
}
