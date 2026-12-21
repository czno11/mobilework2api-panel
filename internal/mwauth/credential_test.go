package mwauth

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseNewFormatAndSaveAtomic(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "mw-user1.json")
	raw := `{"auth":{"accessToken":"tok1","obtainedAt":1730000000000,"expiresAt":1730172800000},"account":{"id":"user1","loginType":"password","label":"U1"}}`
	a, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if a.AccessTokenValue() != "tok1" || a.ID != "user1" || a.LoginType != "password" || a.Label != "U1" {
		t.Fatalf("unexpected %+v", a)
	}
	if a.ExpiresAt != 1730172800000 {
		t.Fatalf("expiresAt=%d", a.ExpiresAt)
	}
	a.FilePath = fp
	a.AccessToken = "tok2"
	if err := a.SaveAtomic(); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(fp)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("perm=%o want 600", st.Mode().Perm())
	}
	b, err := Parse(mustRead(t, fp))
	if err != nil {
		t.Fatal(err)
	}
	if b.AccessToken != "tok2" || b.ID != "user1" {
		t.Fatalf("roundtrip mismatch: %+v", b)
	}
}

func TestParseDesktopReportTokenAndPreserveMetadata(t *testing.T) {
	dir := t.TempDir()
	fp := filepath.Join(dir, "mw-desktop.json")
	raw := `{"token":"tokD","accessTokenExpiresAt":1730172800000,"savedAt":1730000000000,"subject":"subj","userId":"u9","authSessionId":"sess"}`
	if err := os.WriteFile(fp, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if a.AccessToken != "tokD" || a.ID != "" || a.ExpiresAt != 1730172800000 {
		t.Fatalf("unexpected %+v", a)
	}
	a.ID = "desktop"
	a.FilePath = fp
	a.AccessToken = "tokD2"
	a.ExpiresAt = 1730259200000
	if err := a.SaveAtomic(); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(mustRead(t, fp), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["token"] != "tokD2" || doc["subject"] != "subj" || doc["userId"] != "u9" || doc["authSessionId"] != "sess" {
		t.Fatalf("desktop metadata not preserved: %+v", doc)
	}
	if _, ok := doc["accessTokenExpiresAt"]; !ok {
		t.Fatal("missing accessTokenExpiresAt")
	}
	if _, ok := doc["savedAt"]; !ok {
		t.Fatal("missing savedAt")
	}
}

func TestParseSecondsExpiryFallback(t *testing.T) {
	raw := `{"accessToken":"tok","accessTokenExpiresAt":1730172800}`
	a, err := Parse([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if a.ExpiresAt != 1730172800000 {
		t.Fatalf("expiresAt=%d want 1730172800000", a.ExpiresAt)
	}
	if _, err := Parse([]byte(`{"auth":{"accessToken":""},"account":{"id":"x"}}`)); err == nil {
		t.Fatal("empty accessToken should error")
	}
}

func TestLoadDirScansBothPrefixes(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("mw-a.json", `{"auth":{"accessToken":"t1","expiresAt":1730000000000},"account":{"id":"a","loginType":"password"}}`)
	write("mobilework-b.json", `{"auth":{"accessToken":"t2","expiresAt":1730000000000},"account":{"id":"b","loginType":"sms"}}`)
	write("mw-bad.json", `not json`)
	write("other.json", `{"accessToken":"t3"}`)
	list, err := LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("got %d creds want 2", len(list))
	}
	ids := map[string]bool{list[0].ID: true, list[1].ID: true}
	if !ids["a"] || !ids["b"] {
		t.Fatalf("ids=%v", ids)
	}
}

func TestNeedsRenewAndDead(t *testing.T) {
	now := time.Now()
	a := NewCredential("u", "tok", now.Add(30*time.Minute))
	if !a.NeedsRenew(now, time.Hour) {
		t.Fatal("expiring in 30m should need renew with 1h margin")
	}
	b := NewCredential("u", "tok", now.Add(2*time.Hour))
	if b.NeedsRenew(now, time.Hour) {
		t.Fatal("expiring in 2h should not need renew")
	}
	a.markDead(now)
	if !a.IsDead(now) || a.IsDead(now.Add(31*time.Minute)) {
		t.Fatal("dead window wrong")
	}
	a.clearDead()
	if a.IsDead(now) {
		t.Fatal("clearDead failed")
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
