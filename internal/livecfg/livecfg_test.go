package livecfg

import "testing"

func TestNormalizeHiddenModels(t *testing.T) {
	if got := NormalizeHiddenModels(nil); got != nil {
		t.Errorf("nil → %v, want nil", got)
	}
	if got := NormalizeHiddenModels([]string{}); got != nil {
		t.Errorf("empty → %v, want nil", got)
	}
	if got := NormalizeHiddenModels([]string{"  ", ""}); got != nil {
		t.Errorf("all blank → %v, want nil", got)
	}
	got := NormalizeHiddenModels([]string{"  glm-5.2  ", "deepseek-v3"})
	if len(got) != 2 {
		t.Fatalf("got %v want 2 entries", got)
	}
	if _, ok := got["glm-5.2"]; !ok {
		t.Errorf("missing trimmed glm-5.2 in %v", got)
	}
	if _, ok := got["deepseek-v3"]; !ok {
		t.Errorf("missing deepseek-v3 in %v", got)
	}
}
