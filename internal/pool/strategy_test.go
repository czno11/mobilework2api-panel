package pool

import (
	"testing"
	"time"

	"mobilework2api-panel/internal/mwauth"
)

func TestStrategyNormalizeAndSwitch(t *testing.T) {
	p := New("")
	a := &mwauth.Credential{ID: "a"}
	b := &mwauth.Credential{ID: "b"}
	c := &mwauth.Credential{ID: "c"}
	p.Add(a)
	p.Add(b)
	p.Add(c)

	if err := p.SetScheduling("round_robin", nil); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for i := 0; i < 6; i++ {
		got := p.Pick()
		if got == nil {
			t.Fatal("pick returned nil")
		}
		seen[got.ID]++
	}
	for _, id := range []string{"a", "b", "c"} {
		if seen[id] != 2 {
			t.Fatalf("round_robin counts=%v want each 2", seen)
		}
	}

	if err := p.SetScheduling("sequential_exhaust", []string{"c", "a", "b"}); err != nil {
		t.Fatal(err)
	}
	if got := p.Pick(); got == nil || got.ID != "c" {
		t.Fatalf("ordered pick=%v want c", got)
	}
	// 当前指针 c 被 tried 时推进到下一个 a
	if got := p.PickExcluding(map[string]bool{"c": true}); got == nil || got.ID != "a" {
		t.Fatalf("ordered pick after tried c=%v want a", got)
	}
	if err := p.SetScheduling("bogus", nil); err == nil {
		t.Fatal("invalid strategy should error")
	}
}

func TestSequentialWaitsForCooling(t *testing.T) {
	p := New("")
	p.Add(&mwauth.Credential{ID: "x"})
	p.Add(&mwauth.Credential{ID: "y"})
	if err := p.SetScheduling("sequential_exhaust", []string{"x", "y"}); err != nil {
		t.Fatal(err)
	}
	p.Cooldown("x", CoolSoft, time.Hour, "test")
	if got := p.Pick(); got == nil || got.ID != "y" {
		t.Fatalf("only y healthy, got %v", got)
	}
	p.Cooldown("y", CoolSoft, time.Hour, "test")
	if got := p.Pick(); got != nil {
		t.Fatalf("all cooling: ordered strategy must wait instead of fallback, got %s", got.ID)
	}
}

func TestWeightedIdleCompensation(t *testing.T) {
	p := New("")
	p.SetWeights(0.5, 5)
	a := &mwauth.Credential{ID: "a"}
	b := &mwauth.Credential{ID: "b"}
	p.Add(a)
	p.Add(b)
	now := time.Now()
	p.mu.Lock()
	ea, eb := p.byUID["a"], p.byUID["b"]
	ea.lastUsed = now.Add(-10 * time.Hour)
	eb.lastUsed = now
	wa, wb := p.weightOf(ea, now), p.weightOf(eb, now)
	p.mu.Unlock()
	if wa != 6 || wb != 1 {
		t.Fatalf("weights=%v,%v want 6,1", wa, wb)
	}
}
