package unit

import (
	"image"
	"image/color"
	"image/draw"
	"testing"

	"github.com/kinotab/kinotab/core/capture"
	"github.com/kinotab/kinotab/core/config"
	"github.com/kinotab/kinotab/core/inspector"
)

func solidRGBA(w, h int, c color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), &image.Uniform{C: c}, image.Point{}, draw.Src)
	return img
}

func TestAdaptiveWatermarkAndPurity(t *testing.T) {
	dark := solidRGBA(390, 844, color.RGBA{R: 15, G: 23, B: 42, A: 255})
	light := solidRGBA(390, 844, color.RGBA{R: 248, G: 250, B: 252, A: 255})

	wd := capture.ApplyWatermark(dark, config.WatermarkBottomRight, "KinoTab")
	wl := capture.ApplyWatermark(light, config.WatermarkBottomRight, "KinoTab")

	// Top-left pixel must remain untouched on bottom-right watermark.
	if wd.RGBAAt(4, 4) != dark.RGBAAt(4, 4) {
		t.Fatalf("top-left pixel unexpectedly mutated on dark image")
	}
	if wl.RGBAAt(4, 4) != light.RGBAAt(4, 4) {
		t.Fatalf("top-left pixel unexpectedly mutated on light image")
	}
	// Watermark region should differ from base on both light & dark images.
	diffDark, err := capture.DiffImages(dark, wd, 0)
	if err != nil || diffDark.ChangedPixels == 0 || diffDark.ChangedPct > 5 {
		t.Fatalf("unexpected dark watermark footprint: %+v err=%v", diffDark, err)
	}
	diffLight, err := capture.DiffImages(light, wl, 0)
	if err != nil || diffLight.ChangedPixels == 0 || diffLight.ChangedPct > 5 {
		t.Fatalf("unexpected light watermark footprint: %+v err=%v", diffLight, err)
	}
	// Off mode must return untouched buffer.
	off := capture.ApplyWatermark(dark, config.WatermarkOff, "KinoTab")
	diffOff, _ := capture.DiffImages(dark, off, 0)
	if diffOff.ChangedPixels != 0 {
		t.Fatalf("watermark=off mutated image")
	}
}

func TestDiffImagesDetectsExactBox(t *testing.T) {
	before := solidRGBA(200, 120, color.RGBA{R: 20, G: 20, B: 20, A: 255})
	after := solidRGBA(200, 120, color.RGBA{R: 20, G: 20, B: 20, A: 255})
	for y := 30; y < 50; y++ {
		for x := 40; x < 70; x++ {
			after.SetRGBA(x, y, color.RGBA{R: 56, G: 189, B: 248, A: 255})
		}
	}
	res, err := capture.DiffImages(before, after, 0)
	if err != nil {
		t.Fatal(err)
	}
	if res.ChangedPixels != 30*20 {
		t.Fatalf("ChangedPixels=%d want=%d", res.ChangedPixels, 30*20)
	}
	if res.ChangedBox == nil || res.ChangedBox.X != 40 || res.ChangedBox.Y != 30 || res.ChangedBox.Width != 30 || res.ChangedBox.Height != 20 {
		t.Fatalf("unexpected ChangedBox: %+v", res.ChangedBox)
	}
}

func TestFilmstrip14FramesAndAnnotate(t *testing.T) {
	frames := make([]*image.RGBA, 14)
	labels := make([]string, 14)
	for i := range frames {
		frames[i] = solidRGBA(180, 320, color.RGBA{R: uint8(i * 15), G: 80, B: 180, A: 255})
		labels[i] = "+71ms"
	}
	sheet := capture.BuildFilmstrip(frames, labels, config.WatermarkBottomRight, "KinoTab · 14 frames · 14.0 fps")
	pngBytes, err := capture.EncodePNG(sheet)
	if err != nil || len(pngBytes) < 1000 {
		t.Fatalf("EncodePNG filmstrip failed: len=%d err=%v", len(pngBytes), err)
	}
	if sheet.Bounds().Dx() < 1000 || sheet.Bounds().Dy() < 400 {
		t.Fatalf("unexpected filmstrip dimensions: %v", sheet.Bounds())
	}

	annotated := capture.AnnotateRefs(frames[0], []inspector.ElementRef{
		{Ref: "@e1", Box: inspector.Rect{X: 10, Y: 20, Width: 80, Height: 30}},
	}, 1)
	d, _ := capture.DiffImages(frames[0], annotated, 0)
	if d.ChangedPixels == 0 {
		t.Fatalf("expected AnnotateRefs to draw overlay box and badge")
	}
}
