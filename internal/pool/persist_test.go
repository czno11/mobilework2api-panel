package pool

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mobilework2api-panel/internal/mwauth"
)

// TestLoadState_IgnoresLegacyCreditFields 旧 state.json 兼容（M1 去积分化）：
// 含 credits/credits_* /last_checkin_day 等旧字段的 state.json 能被正常加载，
// 不报错、账号正常入池，且新状态（Status JSON 与重新落盘的 state.json）不再暴露
// 这些旧字段。
func TestLoadState_IgnoresLegacyCreditFields(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "state.json")
	legacy := `{
  "accounts": {
    "u1": {
      "credits": 100,
      "credits_total": 500,
      "credits_expiring": 50,
      "credits_earliest_expiry": "2099-01-01T00:00:00Z",
      "credits_earliest_remaining": 50,
      "credits_expiry_buckets": [{"date":"2099-01-01","expires_at":"2099-01-01T00:00:00Z","remain":50}],
      "last_checkin_day": "2026-12-01",
      "success_count": 3
    }
  }
}`
	if err := os.WriteFile(fp, []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	p := New(fp)
	defer p.Close()
	p.Add(&mwauth.Credential{ID: "u1"})

	st, ok := p.Status("u1")
	if !ok {
		t.Fatal("legacy account should load and join the pool")
	}
	if st.SuccessCount != 3 {
		t.Errorf("legacy success_count=%d want 3（旧 state 其余字段应正常加载）", st.SuccessCount)
	}
	if got := p.Pick(); got == nil || got.ID != "u1" {
		t.Fatalf("legacy account should be pickable, got %+v", got)
	}

	// Status 对外 JSON 不应暴露任何积分类/签到类旧字段。
	rawStatus, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	for _, field := range []string{
		`"credits"`, `"credits_total"`, `"credits_expiring"`,
		`"credits_earliest_expiry"`, `"credits_earliest_remaining"`,
		`"credits_expiry_buckets"`, `"checkin_done"`, `"last_checkin_day"`,
	} {
		if strings.Contains(string(rawStatus), field) {
			t.Errorf("Status JSON still exposes legacy field %s: %s", field, rawStatus)
		}
	}

	// 触发一次落盘：新 state.json 不应写回任何旧积分类字段。
	p.NoteSuccess("u1")
	p.Flush()
	saved, err := os.ReadFile(fp)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{
		`"credits"`, `"credits_total"`, `"credits_expiring"`,
		`"credits_earliest_expiry"`, `"credits_earliest_remaining"`,
		`"credits_expiry_buckets"`, `"last_checkin_day"`, `"checkin_done"`,
	} {
		if strings.Contains(string(saved), field) {
			t.Errorf("saved state.json still contains legacy field %s: %s", field, saved)
		}
	}
}
