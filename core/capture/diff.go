package capture

import (
	"fmt"
	"image"
	"image/color"
	"math"
)

// DiffResult summarizes raw-buffer differences between two unwatermarked captures.
type DiffResult struct {
	Width         int     `json:"width"`
	Height        int     `json:"height"`
	TotalPixels   int     `json:"total_pixels"`
	ChangedPixels int     `json:"changed_pixels"`
	ChangedPct    float64 `json:"changed_pct"`
	ChangedBox    *struct {
		X      int `json:"x"`
		Y      int `json:"y"`
		Width  int `json:"width"`
		Height int `json:"height"`
	} `json:"changed_box,omitempty"`
	DiffImage *image.RGBA `json:"-"`
}

// DiffImages compares two RGBA buffers pixel-by-pixel with an optional per-channel threshold.
// Call this on raw unwatermarked frames so brand stamps never introduce diff noise.
func DiffImages(before, after *image.RGBA, threshold int) (*DiffResult, error) {
	if before == nil || after == nil {
		return nil, fmt.Errorf("both images are required for diff")
	}
	bw, bh := before.Bounds().Dx(), before.Bounds().Dy()
	aw, ah := after.Bounds().Dx(), after.Bounds().Dy()
	w, h := bw, bh
	if aw > w {
		w = aw
	}
	if ah > h {
		h = ah
	}
	if threshold < 0 {
		threshold = 0
	}

	diffImg := image.NewRGBA(image.Rect(0, 0, w, h))
	var changed int
	minX, minY, maxX, maxY := w, h, -1, -1

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			inB := x < bw && y < bh
			inA := x < aw && y < ah
			var cb, ca color.RGBA
			if inB {
				cb = before.RGBAAt(before.Bounds().Min.X+x, before.Bounds().Min.Y+y)
			}
			if inA {
				ca = after.RGBAAt(after.Bounds().Min.X+x, after.Bounds().Min.Y+y)
			}
			isDiff := (inB != inA) ||
				absDiff(cb.R, ca.R) > threshold ||
				absDiff(cb.G, ca.G) > threshold ||
				absDiff(cb.B, ca.B) > threshold ||
				absDiff(cb.A, ca.A) > threshold

			if isDiff {
				changed++
				if x < minX {
					minX = x
				}
				if y < minY {
					minY = y
				}
				if x > maxX {
					maxX = x
				}
				if y > maxY {
					maxY = y
				}
				// Highlight changed pixels in vivid magenta over dimmed base.
				diffImg.SetRGBA(x, y, color.RGBA{R: 236, G: 72, B: 153, A: 255})
			} else {
				// Mute unchanged pixels so bugs jump out immediately.
				luma := uint8(0.299*float64(ca.R) + 0.587*float64(ca.G) + 0.114*float64(ca.B))
				muted := uint8(float64(luma)*0.35 + 18)
				diffImg.SetRGBA(x, y, color.RGBA{R: muted, G: muted, B: muted, A: 255})
			}
		}
	}

	total := w * h
	pct := 0.0
	if total > 0 {
		pct = math.Round((float64(changed)/float64(total))*10000) / 100
	}
	res := &DiffResult{
		Width:         w,
		Height:        h,
		TotalPixels:   total,
		ChangedPixels: changed,
		ChangedPct:    pct,
		DiffImage:     diffImg,
	}
	if changed > 0 {
		res.ChangedBox = &struct {
			X      int `json:"x"`
			Y      int `json:"y"`
			Width  int `json:"width"`
			Height int `json:"height"`
		}{
			X:      minX,
			Y:      minY,
			Width:  maxX - minX + 1,
			Height: maxY - minY + 1,
		}
	}
	return res, nil
}

func absDiff(a, b uint8) int {
	if a > b {
		return int(a - b)
	}
	return int(b - a)
}
