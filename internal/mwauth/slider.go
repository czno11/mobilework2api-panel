package mwauth

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/jpeg"
	_ "image/png"
	"math"
	"strings"

	xdraw "golang.org/x/image/draw"
)

const (
	// 6 个命中关键参数（不可改成 Sobel/NCC）：
	//   alpha 前景阈值 < 60
	//   边缘判定 4 邻域有 <60 或外圈
	//   背景边缘算子 = 中心差分梯度幅值
	//   匹配 = 无加权求和
	//   平滑 = ±8 共 17 点滑动平均
	//   候选 = 平滑峰 + 原始 top3 去重
	alphaThreshold = 60
	sliderHalfWin  = 8
)

// Captcha tianai-captcha 滑块挑战（图片为 data URL 或纯 base64）。
type Captcha struct {
	BackgroundImage       string `json:"backgroundImage"`
	TemplateImage         string `json:"templateImage"`
	BackgroundImageWidth  int    `json:"backgroundImageWidth"`
	BackgroundImageHeight int    `json:"backgroundImageHeight"`
	TemplateImageWidth    int    `json:"templateImageWidth"`
	TemplateImageHeight   int    `json:"templateImageHeight"`
}

type point struct{ X, Y int }

func stripDataURL(s string) string {
	if strings.HasPrefix(s, "data:") {
		if i := strings.IndexByte(s, ','); i >= 0 {
			return s[i+1:]
		}
	}
	return s
}

func decodeDataURLImage(s string) (image.Image, error) {
	raw, err := base64.StdEncoding.DecodeString(stripDataURL(strings.TrimSpace(s)))
	if err != nil {
		return nil, err
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	return img, nil
}

// SolveSlider 解 tianai-captcha 滑块，返回候选缺口 x 列表（去重，最多 4 个）。
func SolveSlider(captcha Captcha) ([]int, error) {
	if strings.TrimSpace(captcha.BackgroundImage) == "" || strings.TrimSpace(captcha.TemplateImage) == "" {
		return nil, errors.New("captcha images are empty")
	}
	bg, err := decodeDataURLImage(captcha.BackgroundImage)
	if err != nil {
		return nil, fmt.Errorf("decode background: %w", err)
	}
	tmpl, err := decodeDataURLImage(captcha.TemplateImage)
	if err != nil {
		return nil, fmt.Errorf("decode template: %w", err)
	}
	W := captcha.BackgroundImageWidth
	if W <= 0 {
		W = bg.Bounds().Dx()
	}
	H := captcha.BackgroundImageHeight
	if H <= 0 {
		H = bg.Bounds().Dy()
	}
	TW := captcha.TemplateImageWidth
	if TW <= 0 {
		TW = tmpl.Bounds().Dx()
	}
	TH := captcha.TemplateImageHeight
	if TH <= 0 {
		TH = tmpl.Bounds().Dy()
	}
	if W < TW || H < TH || TW <= 0 || TH <= 0 {
		return nil, fmt.Errorf("invalid captcha dimensions: bg=%dx%d tmpl=%dx%d", W, H, TW, TH)
	}

	bgNRGBA := toNRGBA(bg, W, H)
	tmplAlpha := alphaPlane(tmpl, TW, TH)

	bgGray := make([]byte, W*H)
	for y := 0; y < H; y++ {
		for x := 0; x < W; x++ {
			c := bgNRGBA.NRGBAAt(x, y)
			// Pillow convert("L") 用 ITU-R 601-2 定点权重。
			l := (int(c.R)*19595 + int(c.G)*38470 + int(c.B)*7471 + 32768) >> 16
			bgGray[y*W+x] = byte(l)
		}
	}

	bgEdge := centerDiffGradientMagnitude(bgGray, W, H)
	pts := extractAlphaBorder(tmplAlpha, TW, TH, alphaThreshold)

	maxX := W - TW
	scores := make([]float64, maxX+1)
	for _, p := range pts {
		rowOff := p.Y * W
		for x := 0; x <= maxX; x++ {
			scores[x] += bgEdge[rowOff+x+p.X]
		}
	}
	smooth := movingAverage(scores, sliderHalfWin)
	return topCandidates(smooth, scores, 4), nil
}

func toNRGBA(src image.Image, w, h int) *image.NRGBA {
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	if src.Bounds().Dx() == w && src.Bounds().Dy() == h {
		xdraw.Draw(dst, dst.Bounds(), src, src.Bounds().Min, xdraw.Src)
	} else {
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), xdraw.Src, nil)
	}
	return dst
}

func alphaPlane(src image.Image, w, h int) []byte {
	// 缩放到声明尺寸后取 alpha 通道（Pillow split()[-1] 语义）。
	rgba := toNRGBA(src, w, h)
	out := make([]byte, w*h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			out[y*w+x] = rgba.NRGBAAt(x, y).A
		}
	}
	return out
}

func alphaAt(alpha []byte, x, y, tw, th int) byte {
	if x < 0 || y < 0 || x >= tw || y >= th {
		return 0
	}
	return alpha[y*tw+x]
}

func extractAlphaBorder(alpha []byte, tw, th int, thresh byte) []point {
	pts := make([]point, 0)
	for y := 0; y < th; y++ {
		for x := 0; x < tw; x++ {
			if alpha[y*tw+x] < thresh {
				continue
			}
			edge := x == 0 || y == 0 || x == tw-1 || y == th-1
			if !edge {
				for _, d := range [][2]int{{-1, 0}, {1, 0}, {0, -1}, {0, 1}} {
					if alphaAt(alpha, x+d[0], y+d[1], tw, th) < thresh {
						edge = true
						break
					}
				}
			}
			if edge {
				pts = append(pts, point{x, y})
			}
		}
	}
	return pts
}

func centerDiffGradientMagnitude(gray []byte, w, h int) []float64 {
	out := make([]float64, w*h)
	for y := 1; y < h-1; y++ {
		row := y * w
		for x := 1; x < w-1; x++ {
			gx := float64(gray[row+x+1]) - float64(gray[row+x-1])
			gy := float64(gray[row+w+x]) - float64(gray[row-w+x])
			out[row+x] = math.Sqrt(gx*gx + gy*gy)
		}
	}
	return out
}

func movingAverage(scores []float64, halfWindow int) []float64 {
	n := len(scores)
	smooth := make([]float64, n)
	for x := 0; x < n; x++ {
		sum := 0.0
		cnt := 0
		for d := -halfWindow; d <= halfWindow; d++ {
			i := x + d
			if i >= 0 && i < n {
				sum += scores[i]
				cnt++
			}
		}
		if cnt > 0 {
			smooth[x] = sum / float64(cnt)
		}
	}
	return smooth
}

func topCandidates(smooth, scores []float64, n int) []int {
	best := 0
	bestV := -1.0
	for x, v := range smooth {
		if v > bestV {
			bestV = v
			best = x
		}
	}
	// 原始 scores top3（降序取前 3 的索引）
	type pair struct {
		idx int
		val float64
	}
	all := make([]pair, len(scores))
	for i, v := range scores {
		all[i] = pair{i, v}
	}
	// 稳定降序：值相同保持索引升序（与 Python sorted(range, key=scores, reverse=True) 的稳定语义近似）。
	for i := 1; i < len(all); i++ {
		for j := i; j > 0; j-- {
			if all[j].val > all[j-1].val || (all[j].val == all[j-1].val && all[j].idx < all[j-1].idx) {
				all[j], all[j-1] = all[j-1], all[j]
			} else {
				break
			}
		}
	}
	merged := []int{best}
	for i := 0; i < len(all) && i < 3; i++ {
		merged = append(merged, all[i].idx)
	}
	seen := map[int]bool{}
	out := make([]int, 0, n)
	for _, v := range merged {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	if len(out) > n {
		out = out[:n]
	}
	return out
}

var _ = color.Gray{}
