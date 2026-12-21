package mwauth

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
)

func TestSliderCoreFunctions(t *testing.T) {
	// alpha 边缘：3x3 全透 → 外圈全部算边缘，中心不算
	alpha := []byte{
		100, 100, 100,
		100, 255, 100,
		100, 100, 100,
	}
	pts := extractAlphaBorder(alpha, 3, 3, 60)
	if len(pts) != 8 {
		t.Fatalf("border pts=%d want 8 (%v)", len(pts), pts)
	}
	// 中心差分梯度：0,10,30,60 → x=1: 30-0=30；x=2: 60-10=50
	gray := []byte{0, 10, 30, 60}
	g := centerDiffGradientMagnitude(gray, 4, 1)
	for _, v := range g {
		if v != 0 {
			t.Fatalf("1-row gradient must be zero, got %v", g)
		}
	}
	gray2 := []byte{
		0, 0, 0,
		0, 10, 30,
		0, 20, 60,
	}
	g2 := centerDiffGradientMagnitude(gray2, 3, 3)
	// center (1,1): gx=30-0=30, gy=20-0=20 -> sqrt(1300)
	if g2[4] != 36.05551275463989 {
		t.Fatalf("center grad=%v", g2[4])
	}
	// 滑动平均：常数序列保持常数
	s := movingAverage([]float64{1, 1, 1, 1}, 8)
	if s[0] != 1 || s[3] != 1 {
		t.Fatalf("movingAverage=%v", s)
	}
	// topCandidates：平滑峰 + 原始 top3 去重
	smooth := []float64{0, 5, 0, 4, 0}
	scores := []float64{1, 9, 2, 8, 3}
	cands := topCandidates(smooth, scores, 4)
	if len(cands) != 3 || cands[0] != 1 || cands[1] != 3 || cands[2] != 4 {
		t.Fatalf("candidates=%v want [1 3 4]", cands)
	}
}

func TestSolveSliderSynthetic(t *testing.T) {
	// 构造：背景 200x100，左半黑右半白（垂直边缘在 x=100 附近）；
	// 模板 20x50，仅 x=0 列 alpha=255，其余透明 → 边缘点全部 x=0。
	// 匹配峰值应落在缺口附近（x ≈ 90..100 区间内）。
	bg := image.NewNRGBA(image.Rect(0, 0, 200, 100))
	for y := 0; y < 100; y++ {
		for x := 0; x < 200; x++ {
			v := uint8(0)
			if x >= 100 {
				v = 220
			}
			bg.SetNRGBA(x, y, color.NRGBA{R: v, G: v, B: v, A: 255})
		}
	}
	tmpl := image.NewNRGBA(image.Rect(0, 0, 20, 50))
	for y := 15; y < 35; y++ {
		tmpl.SetNRGBA(0, y, color.NRGBA{R: 255, G: 255, B: 255, A: 255})
	}
	enc := func(img image.Image) string {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
	}
	cands, err := SolveSlider(Captcha{
		BackgroundImage: enc(bg), TemplateImage: enc(tmpl),
		BackgroundImageWidth: 200, BackgroundImageHeight: 100,
		TemplateImageWidth: 20, TemplateImageHeight: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) == 0 {
		t.Fatal("no candidates")
	}
	if cands[0] < 80 || cands[0] > 100 {
		t.Fatalf("top candidate=%d want near notch 90..100 (all=%v)", cands[0], cands)
	}
}

func TestSolveSliderGoldenSample(t *testing.T) {
	path := filepath.Join("testdata", "slider_sample.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("golden sample absent: %v", err)
	}
	var sample struct {
		Captcha  Captcha `json:"captcha"`
		Expected []int   `json:"expected"`
	}
	if err := json.Unmarshal(raw, &sample); err != nil {
		t.Fatal(err)
	}
	got, err := SolveSlider(sample.Captcha)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(sample.Expected) {
		t.Fatalf("candidates=%v want %v", got, sample.Expected)
	}
	for i := range got {
		if got[i] != sample.Expected[i] {
			t.Fatalf("candidates=%v want %v", got, sample.Expected)
		}
	}
}
