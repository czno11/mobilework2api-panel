// config.go 加载 JSON 配置 + 环境变量覆盖。
package main

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DefaultModelList 对外模型列表（MobileWork 官方 provider ID）。
var DefaultModelList = []string{"moma-deepseek-v4-1-flash", "moma-glm-v5-3-flash"}

// DefaultModelAliases 对外模型名 → 上游实际 modelId（与官方 App model_rewrite 一致）。
var DefaultModelAliases = map[string]string{
	"moma-deepseek-v4-1-flash": "DeepSeek-V4.1-Flash",
	"moma-glm-v5-3-flash":      "GLM-V5.3-Flash",
}

// Config 顶层配置。
type Config struct {
	Listen     string   `json:"listen"`     // ":7863"
	APIKey     string   `json:"api_key"`    // 空 = 不鉴权
	AuthDir    string   `json:"auth_dir"`   // ./auths
	StateFile  string   `json:"state_file"` // ./data/state.json
	DNSServers []string `json:"dns_servers,omitempty"`

	Logging struct {
		RequestArchiveEnabled bool `json:"request_archive_enabled"`
		RequestRetentionDays  int  `json:"request_retention_days"`
		RequestArchiveMaxMB   int  `json:"request_archive_max_mb"`
		RequestClientInfo     bool `json:"request_client_info"`
	} `json:"logging"`

	Server struct {
		ReadTimeout string `json:"read_timeout"` // "300s"；"0" = 不限制
	} `json:"server"`

	Cooldown struct {
		SoftRate    string `json:"soft_rate"`     // "600s"
		SoftRateMax string `json:"soft_rate_max"` // "2h"
		AuthDead    string `json:"auth_dead"`     // "30m"
	} `json:"cooldown"`

	Gateway struct {
		AppID        string `json:"appid"`
		AppKey       string `json:"appkey"`
		Capability   string `json:"capability"`
		ChatBase     string `json:"chat_base"` // 完整 chat endpoint（如 http://<ip:port>/llm）
		UpstreamHost string `json:"upstream_host"`
		Moma         bool   `json:"moma"`
		OAuthBase    string `json:"oauth_base"`
		OAuthPrefix  string `json:"oauth_prefix"`
		MWVersion    string `json:"mw_version"`
	} `json:"gateway"`

	Models struct {
		List             []string          `json:"list"`
		Hidden           []string          `json:"hidden"`
		Aliases          map[string]string `json:"aliases,omitempty"`
		DefaultModel     string            `json:"default_model"`
		DefaultMaxTokens int               `json:"default_max_tokens"`
	} `json:"models"`

	Upstream struct {
		TimeoutSeconds       int `json:"timeout_seconds"`
		HeaderTimeoutSeconds int `json:"header_timeout_seconds"`
		IdleTimeoutSeconds   int `json:"idle_timeout_seconds"`
	} `json:"upstream"`

	Upstash struct {
		URL   string `json:"url"`
		Token string `json:"token"`
	} `json:"upstash"`

	Pool struct {
		Strategy           string   `json:"strategy"`
		AccountOrder       []string `json:"account_order,omitempty"`
		MaxInFlight        int      `json:"max_in_flight"`
		BreakerThreshold   int      `json:"breaker_threshold"`
		BreakerCooldown    string   `json:"breaker_cooldown"`
		BreakerCooldownMax string   `json:"breaker_cooldown_max"`
		DegradeThreshold   int      `json:"degrade_threshold"`
		DegradeCooldown    string   `json:"degrade_cooldown"`
		DegradeCooldownMax string   `json:"degrade_cooldown_max"`
		IdleWeightPerHour  float64  `json:"idle_weight_per_hour"`
		IdleWeightMax      float64  `json:"idle_weight_max"`
	} `json:"pool"`

	SessionSticky struct {
		Enabled    bool   `json:"enabled"`
		TTL        string `json:"ttl"`
		GCInterval string `json:"gc_interval"`
	} `json:"session_sticky"`

	// 解析后
	SoftRateDur          time.Duration `json:"-"`
	SoftRateMaxDur       time.Duration `json:"-"`
	AuthDeadDur          time.Duration `json:"-"`
	BreakerCooldownDur   time.Duration `json:"-"`
	BreakerCooldownMaxD  time.Duration `json:"-"`
	DegradeCooldownDur   time.Duration `json:"-"`
	DegradeCooldownMaxD  time.Duration `json:"-"`
	SessionTTL           time.Duration `json:"-"`
	SessionGCInterval    time.Duration `json:"-"`
	ServerReadTimeoutDur time.Duration `json:"-"`
}

// Default 默认配置。
func Default() *Config {
	c := &Config{
		Listen:    ":7863",
		APIKey:    "",
		AuthDir:   "./auths",
		StateFile: "./data/state.json",
	}
	c.Cooldown.SoftRate = "600s"
	c.Cooldown.SoftRateMax = "2h"
	c.Cooldown.AuthDead = "30m"
	c.Server.ReadTimeout = "300s"
	c.Logging.RequestArchiveEnabled = true
	c.Logging.RequestRetentionDays = 7
	c.Logging.RequestArchiveMaxMB = 100
	c.Logging.RequestClientInfo = true
	c.Gateway.Capability = "longshortmem"
	c.Gateway.Moma = true
	c.Gateway.OAuthBase = "https://mobilework.10086.cn"
	c.Gateway.OAuthPrefix = "/mw2yunxi/api/rbacmgr/api"
	c.Gateway.MWVersion = "MW-V1.0.1"
	c.Models.List = append([]string(nil), DefaultModelList...)
	c.Models.Aliases = copyStringMap(DefaultModelAliases)
	c.Models.DefaultModel = "moma-deepseek-v4-1-flash"
	c.Models.DefaultMaxTokens = 32768
	c.Upstream.TimeoutSeconds = 300
	c.Upstream.HeaderTimeoutSeconds = 60
	c.Upstream.IdleTimeoutSeconds = 60
	c.Pool.Strategy = "weighted_random"
	c.Pool.MaxInFlight = 8
	c.Pool.BreakerThreshold = 3
	c.Pool.BreakerCooldown = "30m"
	c.Pool.BreakerCooldownMax = "6h"
	c.Pool.DegradeThreshold = 5
	c.Pool.DegradeCooldown = "10m"
	c.Pool.DegradeCooldownMax = "2h"
	c.Pool.IdleWeightPerHour = 0.5
	c.Pool.IdleWeightMax = 5.0
	c.SessionSticky.Enabled = true
	c.SessionSticky.TTL = "30m"
	c.SessionSticky.GCInterval = "5m"
	return c
}

// Load 从文件读，再用 MW2A_* env 覆盖。
func Load(path string) (*Config, error) {
	c := Default()
	if path != "" {
		if st, statErr := os.Stat(path); statErr == nil && st.IsDir() {
			return nil, fmt.Errorf("config %s 是目录而非文件——"+
				"Docker 部署时若宿主机缺少 config.json，bind mount 会创建同名目录。"+
				"请先 `cp config.example.json config.json` 或删除该目录（程序会自动生成配置）", path)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config: %w", err)
		}
		if _, err := ParseConfigInto(raw, c); err != nil {
			return nil, err
		}
	}
	applyEnv(c)
	if err := c.normalize(); err != nil {
		return nil, err
	}
	return c, nil
}

// ParseConfigInto 把 JSON 覆盖到 c 上并 normalize。
func ParseConfigInto(raw []byte, c *Config) (*Config, error) {
	if err := json.Unmarshal(raw, c); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := c.normalize(); err != nil {
		return nil, err
	}
	return c, nil
}

// ParseConfig 基于默认值解析一段配置 JSON。
func ParseConfig(raw []byte) (*Config, error) {
	return ParseConfigInto(raw, Default())
}

// WriteDefault 在 path 落一份推荐配置（首次运行自动生成）。
func WriteDefault(path string) (string, error) {
	raw := make([]byte, 18)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("gen api_key: %w", err)
	}
	key := "sk-" + base64.RawURLEncoding.EncodeToString(raw)
	c := Default()
	c.APIKey = key
	_ = c.normalize()
	out, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return "", fmt.Errorf("marshal config: %w", err)
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("mkdir config dir: %w", err)
		}
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("write config: %w", err)
	}
	defer f.Close()
	if _, err := f.Write(out); err != nil {
		return "", fmt.Errorf("write config: %w", err)
	}
	return key, nil
}

func applyEnv(c *Config) {
	if v := os.Getenv("MW2A_LISTEN"); v != "" {
		c.Listen = v
	}
	if v := os.Getenv("MW2A_API_KEY"); v != "" {
		c.APIKey = v
	}
	if v := os.Getenv("MW2A_AUTH_DIR"); v != "" {
		c.AuthDir = v
	}
	if v := os.Getenv("MW2A_STATE_FILE"); v != "" {
		c.StateFile = v
	}
	if v := os.Getenv("MW2A_SOFT_RATE"); v != "" {
		c.Cooldown.SoftRate = v
	}
	if v := os.Getenv("MW2A_SOFT_RATE_MAX"); v != "" {
		c.Cooldown.SoftRateMax = v
	}
	if v := os.Getenv("MW2A_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Upstream.TimeoutSeconds = n
		}
	}
	if v := os.Getenv("MW2A_HEADER_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Upstream.HeaderTimeoutSeconds = n
		}
	}
	if v := os.Getenv("MW2A_IDLE_TIMEOUT_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			c.Upstream.IdleTimeoutSeconds = n
		}
	}
	if v := os.Getenv("MW2A_GATEWAY_APPID"); v != "" {
		c.Gateway.AppID = v
	}
	if v := os.Getenv("MW2A_GATEWAY_APPKEY"); v != "" {
		c.Gateway.AppKey = v
	}
	if v := os.Getenv("MW2A_GATEWAY_CHAT_BASE"); v != "" {
		c.Gateway.ChatBase = v
	}
	if v := os.Getenv("MW2A_GATEWAY_OAUTH_BASE"); v != "" {
		c.Gateway.OAuthBase = v
	}
	if v := os.Getenv("MW2A_DNS"); v != "" {
		c.DNSServers = splitCSV(v)
	}
}

func (c *Config) normalize() error {
	var err error
	c.Pool.Strategy, err = normalizePoolStrategy(c.Pool.Strategy)
	if err != nil {
		return err
	}
	if c.Logging.RequestRetentionDays <= 0 {
		c.Logging.RequestRetentionDays = 7
	}
	if c.Logging.RequestArchiveMaxMB <= 0 {
		c.Logging.RequestArchiveMaxMB = 100
	}
	if c.Server.ReadTimeout == "" {
		c.Server.ReadTimeout = "300s"
	}
	if c.ServerReadTimeoutDur, err = time.ParseDuration(c.Server.ReadTimeout); err != nil {
		return fmt.Errorf("server.read_timeout: %w", err)
	}
	if c.ServerReadTimeoutDur < 0 {
		return fmt.Errorf("server.read_timeout: 负时长 %q 无意义", c.Server.ReadTimeout)
	}
	if c.SoftRateDur, err = time.ParseDuration(c.Cooldown.SoftRate); err != nil {
		return fmt.Errorf("cooldown.soft_rate: %w", err)
	}
	if c.Cooldown.SoftRateMax == "" {
		c.Cooldown.SoftRateMax = "2h"
	}
	if c.SoftRateMaxDur, err = time.ParseDuration(c.Cooldown.SoftRateMax); err != nil {
		return fmt.Errorf("cooldown.soft_rate_max: %w", err)
	}
	if c.Cooldown.AuthDead == "" {
		c.Cooldown.AuthDead = "30m"
	}
	if c.AuthDeadDur, err = time.ParseDuration(c.Cooldown.AuthDead); err != nil {
		return fmt.Errorf("cooldown.auth_dead: %w", err)
	}
	if c.BreakerCooldownDur, err = time.ParseDuration(c.Pool.BreakerCooldown); err != nil {
		return fmt.Errorf("pool.breaker_cooldown: %w", err)
	}
	if c.BreakerCooldownMaxD, err = time.ParseDuration(c.Pool.BreakerCooldownMax); err != nil {
		return fmt.Errorf("pool.breaker_cooldown_max: %w", err)
	}
	if c.DegradeCooldownDur, err = time.ParseDuration(c.Pool.DegradeCooldown); err != nil {
		return fmt.Errorf("pool.degrade_cooldown: %w", err)
	}
	if c.DegradeCooldownMaxD, err = time.ParseDuration(c.Pool.DegradeCooldownMax); err != nil {
		return fmt.Errorf("pool.degrade_cooldown_max: %w", err)
	}
	if c.SessionTTL, err = time.ParseDuration(c.SessionSticky.TTL); err != nil {
		return fmt.Errorf("session_sticky.ttl: %w", err)
	}
	if c.SessionGCInterval, err = time.ParseDuration(c.SessionSticky.GCInterval); err != nil {
		return fmt.Errorf("session_sticky.gc_interval: %w", err)
	}
	if c.Pool.BreakerThreshold <= 0 {
		c.Pool.BreakerThreshold = 3
	}
	if c.Pool.DegradeThreshold <= 0 {
		c.Pool.DegradeThreshold = 5
	}
	if c.Pool.DegradeCooldown == "" {
		c.Pool.DegradeCooldown = "10m"
	}
	if c.Pool.DegradeCooldownMax == "" {
		c.Pool.DegradeCooldownMax = "2h"
	}
	if c.Pool.IdleWeightPerHour <= 0 {
		c.Pool.IdleWeightPerHour = 0.5
	}
	if c.Pool.IdleWeightMax <= 0 {
		c.Pool.IdleWeightMax = 5.0
	}
	if c.Pool.MaxInFlight < 0 {
		c.Pool.MaxInFlight = 0
	}
	if c.Upstream.TimeoutSeconds <= 0 {
		c.Upstream.TimeoutSeconds = 300
	}
	if c.Upstream.HeaderTimeoutSeconds <= 0 {
		c.Upstream.HeaderTimeoutSeconds = 60
	}
	if c.Upstream.IdleTimeoutSeconds <= 0 {
		c.Upstream.IdleTimeoutSeconds = 60
	}
	if strings.TrimSpace(c.Gateway.Capability) == "" {
		c.Gateway.Capability = "longshortmem"
	}
	if strings.TrimSpace(c.Gateway.OAuthBase) == "" {
		c.Gateway.OAuthBase = "https://mobilework.10086.cn"
	}
	if strings.TrimSpace(c.Gateway.OAuthPrefix) == "" {
		c.Gateway.OAuthPrefix = "/mw2yunxi/api/rbacmgr/api"
	}
	if strings.TrimSpace(c.Gateway.MWVersion) == "" {
		c.Gateway.MWVersion = "MW-V1.0.1"
	}
	if strings.TrimSpace(c.Models.DefaultModel) == "" {
		c.Models.DefaultModel = "moma-deepseek-v4-1-flash"
	}
	if len(c.Models.Aliases) == 0 {
		c.Models.Aliases = copyStringMap(DefaultModelAliases)
	}
	if c.Models.DefaultMaxTokens <= 0 {
		c.Models.DefaultMaxTokens = 32768
	}
	if c.Models.List == nil {
		c.Models.List = append([]string(nil), DefaultModelList...)
	}
	if !strings.HasPrefix(c.Listen, ":") && !strings.Contains(c.Listen, ":") {
		c.Listen = ":" + c.Listen
	}
	return nil
}

func normalizePoolStrategy(s string) (string, error) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return "weighted_random", nil
	}
	switch s {
	case "weighted_random", "round_robin", "sequential_exhaust":
		return s, nil
	default:
		return s, fmt.Errorf("pool.strategy: %q 不是合法策略（weighted_random / round_robin / sequential_exhaust）", s)
	}
}

// splitCSV 逗号分隔 → 去空白、丢空项（MW2A_DNS 用）。
func splitCSV(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func copyStringMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}
