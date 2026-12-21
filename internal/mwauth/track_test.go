package mwauth

import (
	"encoding/json"
	"testing"
)

func TestBuildTrackShape(t *testing.T) {
	tr := BuildTrack(100, 4)
	if tr.BgImageWidth != 600 || tr.BgImageHeight != 360 || tr.TemplateImageWidth != 110 || tr.TemplateImageHeight != 360 {
		t.Fatalf("dims wrong: %+v", tr)
	}
	if tr.StartTime != 0 || tr.StopTime != 1100 || tr.Left != 100 || tr.Top != 4 {
		t.Fatalf("track fields wrong: %+v", tr)
	}
	if len(tr.TrackList) != 24 {
		t.Fatalf("points=%d want 24", len(tr.TrackList))
	}
	if tr.TrackList[0].X != 0 || tr.TrackList[0].T != 50 || tr.TrackList[0].Type != "MOVE" || tr.TrackList[0].Y != 4 {
		t.Fatalf("first point wrong: %+v", tr.TrackList[0])
	}
	last := tr.TrackList[23]
	if last.X != 100 || last.T != 1100 || last.Y != 4 {
		t.Fatalf("last point wrong: %+v", last)
	}
	// 第 13 个点 f=12/23，smoothstep ≈ 0.5327 → 53.26
	mid := tr.TrackList[12]
	if mid.X < 53.2 || mid.X > 53.3 {
		t.Fatalf("mid point X=%v want ~53.26", mid.X)
	}
	raw, err := json.Marshal(tr)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"bgImageWidth", "bgImageHeight", "templateImageWidth", "templateImageHeight", "startTime", "stopTime", "left", "top", "trackList", "data"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing json key %s", k)
		}
	}
}
