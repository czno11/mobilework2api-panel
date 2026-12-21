package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDefaultsAndGatewayNormalize(t *testing.T) {
	c := Default()
	if c.Listen != ":7863" || c.AuthDir != "./auths" || c.StateFile != "./data/state.json" {
		t.Fatalf("unexpected defaults: %+v", c)
	}
	if c.Gateway.Capability != "longshortmem" || c.Gateway.OAuthBase != "https://mobilework.10086.cn" || c.Gateway.OAuthPrefix != "/mw2yunxi/api/rbacmgr/api" || c.Gateway.MWVersion != "MW-V1.0.1" {
		t.Fatalf("gateway defaults wrong: %+v", c.Gateway)
	}
	if c.Models.DefaultModel != "moma-deepseek-v4-1-flash" || c.Models.DefaultMaxTokens != 32768 || len(c.Models.List) != 2 {
		t.Fatalf("models defaults wrong: %+v", c.Models)
	}
	if c.Models.Aliases["moma-deepseek-v4-1-flash"] != "DeepSeek-V4.1-Flash" || !c.Gateway.Moma {
		t.Fatalf("moma defaults wrong: alias=%v moma=%v", c.Models.Aliases, c.Gateway.Moma)
	}
	if c.Upstream.TimeoutSeconds != 300 || c.Upstream.HeaderTimeoutSeconds != 60 || c.Upstream.IdleTimeoutSeconds != 60 {
		t.Fatalf("upstream defaults wrong: %+v", c.Upstream)
	}
	if c.Pool.Strategy != "weighted_random" || c.Pool.MaxInFlight != 8 {
		t.Fatalf("pool defaults wrong: %+v", c.Pool)
	}
}

func TestParseConfigGatewayAndModels(t *testing.T) {
	raw := []byte(`{
		"gateway":{"appid":"app","appkey":"key","chat_base":"http://10.0.0.1:8080/llm","upstream_host":"moma.hq.cmcc"},
		"models":{"list":["a","b"],"hidden":["b"],"default_model":"M1","default_max_tokens":1234},
		"pool":{"strategy":"round_robin","max_in_flight":4},
		"cooldown":{"soft_rate":"30s","soft_rate_max":"1m","auth_dead":"45s"},
		"upstream":{"timeout_seconds":10,"header_timeout_seconds":5,"idle_timeout_seconds":7}
	}`)
	c, err := ParseConfig(raw)
	if err != nil {
		t.Fatal(err)
	}
	if c.Gateway.AppID != "app" || c.Gateway.AppKey != "key" || c.Gateway.ChatBase != "http://10.0.0.1:8080/llm" || c.Gateway.UpstreamHost != "moma.hq.cmcc" {
		t.Fatalf("gateway=%+v", c.Gateway)
	}
	if len(c.Models.List) != 2 || c.Models.List[0] != "a" || c.Models.DefaultModel != "M1" || c.Models.DefaultMaxTokens != 1234 {
		t.Fatalf("models=%+v", c.Models)
	}
	if c.Pool.Strategy != "round_robin" || c.Pool.MaxInFlight != 4 {
		t.Fatalf("pool=%+v", c.Pool)
	}
	if c.SoftRateDur != 30*time.Second || c.SoftRateMaxDur != time.Minute || c.AuthDeadDur != 45*time.Second {
		t.Fatalf("cooldown parse wrong: %v %v %v", c.SoftRateDur, c.SoftRateMaxDur, c.AuthDeadDur)
	}
	if c.Upstream.TimeoutSeconds != 10 || c.Upstream.HeaderTimeoutSeconds != 5 || c.Upstream.IdleTimeoutSeconds != 7 {
		t.Fatalf("upstream=%+v", c.Upstream)
	}
}

func TestParseConfigRejectsInvalidStrategy(t *testing.T) {
	if _, err := ParseConfig([]byte(`{"pool":{"strategy":"bogus"}}`)); err == nil {
		t.Fatal("invalid strategy should error")
	}
}

func TestEnvOverrides(t *testing.T) {
	t.Setenv("MW2A_LISTEN", "127.0.0.1:9000")
	t.Setenv("MW2A_GATEWAY_APPID", "envapp")
	t.Setenv("MW2A_GATEWAY_APPKEY", "envkey")
	t.Setenv("MW2A_GATEWAY_CHAT_BASE", "http://env/llm")
	t.Setenv("MW2A_DNS", "1.1.1.1, 8.8.8.8")
	c, err := Load("")
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != "127.0.0.1:9000" || c.Gateway.AppID != "envapp" || c.Gateway.AppKey != "envkey" || c.Gateway.ChatBase != "http://env/llm" {
		t.Fatalf("env override failed: %+v %+v", c.Listen, c.Gateway)
	}
	if len(c.DNSServers) != 2 || c.DNSServers[0] != "1.1.1.1" {
		t.Fatalf("dns=%v", c.DNSServers)
	}
}

func TestLoadExampleConfig(t *testing.T) {
	raw, err := os.ReadFile("../../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseConfig(raw); err != nil {
		t.Fatalf("example config parse: %v", err)
	}
}

func TestWriteDefaultCreatesConfig(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "config.json")
	key, err := WriteDefault(fp)
	if err != nil || key == "" {
		t.Fatalf("WriteDefault err=%v key=%q", err, key)
	}
	c, err := Load(fp)
	if err != nil {
		t.Fatal(err)
	}
	if c.APIKey != key {
		t.Fatalf("api_key=%q want %q", c.APIKey, key)
	}
}

func TestRestartRequiredFields(t *testing.T) {
	c := Default()
	c.Gateway.ChatBase = "http://x/llm"
	fields := restartRequiredFields(c)
	want := map[string]bool{
		"listen": true, "auth_dir": true, "state_file": true,
		"gateway.chat_base": true, "models.list": true, "server.read_timeout": true,
	}
	got := map[string]bool{}
	for _, f := range fields {
		got[f] = true
	}
	for k := range want {
		if !got[k] {
			t.Errorf("missing restart-required field %s", k)
		}
	}
}
