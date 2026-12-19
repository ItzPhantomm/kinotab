package capture

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"math"

	"github.com/kinotab/kinotab/core/config"
	"github.com/kinotab/kinotab/core/inspector"
)

// DecodeImage decodes PNG or JPEG bytes into a mutable RGBA buffer.
func DecodeImage(raw []byte) (*image.RGBA, error) {
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode image: %w", err)
	}
	return toRGBA(img), nil
}

// EncodePNG encodes an RGBA buffer as PNG bytes.
func EncodePNG(img image.Image) ([]byte, error) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ApplyWatermark paints a subtle, luminance-adaptive KinoTab corner pill
// directly onto the post-compositor image buffer (never mutating DOM/CSS).
func ApplyWatermark(src *image.RGBA, pos config.WatermarkPosition, label string) *image.RGBA {
	if pos == config.WatermarkOff || src == nil {
		return src
	}
	dst := cloneRGBA(src)
	b := dst.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 120 || h < 80 {
		return dst
	}
	if label == "" {
		label = "KinoTab"
	}

	scale := 1
	if w >= 1200 {
		scale = 2
	}
	tw, th := measureText(label, scale)
	iconSize := 7 * scale
	padX := 5 * scale
	padY := 4 * scale
	gap := 4 * scale
	margin := 8 * scale
	pillW := padX*2 + iconSize + gap + tw
	pillH := padY*2 + th

	var rx, ry int
	switch pos {
	case config.WatermarkTopLeft:
		rx, ry = b.Min.X+margin, b.Min.Y+margin
	case config.WatermarkTopRight:
		rx, ry = b.Max.X-margin-pillW, b.Min.Y+margin
	case config.WatermarkBottomLeft:
		rx, ry = b.Min.X+margin, b.Max.Y-margin-pillH
	default: // bottom-right
		rx, ry = b.Max.X-margin-pillW, b.Max.Y-margin-pillH
	}
	pill := image.Rect(rx, ry, rx+pillW, ry+pillH).Intersect(b)
	if pill.Empty() {
		return dst
	}

	// Sample average corner luminance so watermark stays readable on both light and dark UIs.
	luma := meanLuminance(dst, pill)
	var bgCol, fgCol, accentCol color.RGBA
	if luma < 128 {
		// Dark UI -> frosted light pill
		bgCol = color.RGBA{R: 248, G: 250, B: 252, A: 148}
		fgCol = color.RGBA{R: 15, G: 23, B: 42, A: 225}
		accentCol = color.RGBA{R: 2, G: 132, B: 199, A: 235}
	} else {
		// Light UI -> translucent slate pill
		bgCol = color.RGBA{R: 15, G: 23, B: 42, A: 140}
		fgCol = color.RGBA{R: 248, G: 250, B: 252, A: 232}
		accentCol = color.RGBA{R: 56, G: 189, B: 248, A: 240}
	}

	drawRoundedRect(dst, pill, pill.Dy()/2, bgCol)

	// Minimal geometric tab-shutter glyph (no external SVG/font needed).
	ix := pill.Min.X + padX
	iy := pill.Min.Y + (pill.Dy()-iconSize)/2
	iconRect := image.Rect(ix, iy, ix+iconSize, iy+iconSize)
	drawRectBorder(dst, iconRect, scale, accentCol)
	dot := image.Rect(ix+iconSize/3, iy+iconSize/3, ix+iconSize-iconSize/3, iy+iconSize-iconSize/3)
	if dot.Empty() {
		dot = image.Rect(ix+scale, iy+scale, ix+scale*2, iy+scale*2)
	}
	drawRoundedRect(dst, dot, 0, accentCol)

	tx := ix + iconSize + gap
	ty := pill.Min.Y + (pill.Dy()-th)/2
	drawText(dst, tx, ty, label, fgCol, scale)
	return dst
}

// AnnotateRefs draws subtle post-compositor bounding boxes and @eN badges for vision agents.
func AnnotateRefs(src *image.RGBA, refs []inspector.ElementRef, dpr float64) *image.RGBA {
	if src == nil || len(refs) == 0 {
		return src
	}
	if dpr <= 0 {
		dpr = 1
	}
	dst := cloneRGBA(src)
	boxCol := color.RGBA{R: 14, G: 165, B: 233, A: 205}
	tagBg := color.RGBA{R: 15, G: 23, B: 42, A: 220}
	tagFg := color.RGBA{R: 248, G: 250, B: 252, A: 255}
	for _, el := range refs {
		r := image.Rect(
			int(math.Round(el.Box.X*dpr)),
			int(math.Round(el.Box.Y*dpr)),
			int(math.Round((el.Box.X+el.Box.Width)*dpr)),
			int(math.Round((el.Box.Y+el.Box.Height)*dpr)),
		).Intersect(dst.Bounds())
		if r.Empty() {
			continue
		}
		drawRectBorder(dst, r, 1, boxCol)
		tw, th := measureText(el.Ref, 1)
		tx := r.Min.X
		ty := r.Min.Y - th - 4
		if ty < dst.Bounds().Min.Y {
			ty = r.Min.Y
		}
		tagRect := image.Rect(tx, ty, tx+tw+6, ty+th+4).Intersect(dst.Bounds())
		drawRoundedRect(dst, tagRect, 2, tagBg)
		drawText(dst, tagRect.Min.X+3, tagRect.Min.Y+2, el.Ref, tagFg, 1)
	}
	return dst
}

func meanLuminance(img *image.RGBA, r image.Rectangle) float64 {
	var sum float64
	var count float64
	for y := r.Min.Y; y < r.Max.Y; y += 2 {
		for x := r.Min.X; x < r.Max.X; x += 2 {
			c := img.RGBAAt(x, y)
			sum += 0.2126*float64(c.R) + 0.7152*float64(c.G) + 0.0722*float64(c.B)
			count++
		}
	}
	if count == 0 {
		return 255
	}
	return sum / count
}

func toRGBA(src image.Image) *image.RGBA {
	if rgba, ok := src.(*image.RGBA); ok {
		return cloneRGBA(rgba)
	}
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

func cloneRGBA(src *image.RGBA) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}
