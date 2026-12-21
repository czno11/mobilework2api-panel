package mwauth

import "math"

// TrackPoint tianai-captcha 轨迹点。
type TrackPoint struct {
	X    float64 `json:"x"`
	Y    int     `json:"y"`
	T    int     `json:"t"`
	Type string  `json:"type"`
}

// Track tianai-captcha 1.5.5 的轨迹结构（smoothstep 24 点）。
type Track struct {
	BgImageWidth        int          `json:"bgImageWidth"`
	BgImageHeight       int          `json:"bgImageHeight"`
	TemplateImageWidth  int          `json:"templateImageWidth"`
	TemplateImageHeight int          `json:"templateImageHeight"`
	StartTime           int          `json:"startTime"`
	StopTime            int          `json:"stopTime"`
	Left                float64      `json:"left"`
	Top                 int          `json:"top"`
	TrackList           []TrackPoint `json:"trackList"`
	Data                any          `json:"data"`
}

// BuildTrack 生成 tianai-captcha 轨迹：24 点 smoothstep 缓动，首点 x=0、末点 x=finalX。
func BuildTrack(finalX float64, y int) Track {
	const steps = 24
	pts := make([]TrackPoint, 0, steps)
	for i := 0; i < steps; i++ {
		f := float64(i) / float64(steps-1)
		eased := f * f * (3 - 2*f)
		pts = append(pts, TrackPoint{
			X:    math.Round(finalX*eased*100) / 100,
			Y:    y,
			T:    50 + int(math.Round(f*1050)),
			Type: "MOVE",
		})
	}
	return Track{
		BgImageWidth:        600,
		BgImageHeight:       360,
		TemplateImageWidth:  110,
		TemplateImageHeight: 360,
		StartTime:           0,
		StopTime:            1100,
		Left:                finalX,
		Top:                 y,
		TrackList:           pts,
		Data:                nil,
	}
}
