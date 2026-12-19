package capture

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/kinotab/kinotab/core/cdp"
	"github.com/kinotab/kinotab/core/config"
)

// BurstOptions configures 14fps (or custom) motion burst capture.
type BurstOptions struct {
	TargetFPS  int
	Duration   time.Duration
	MaxFrames  int
	MaxBytes   int64
	Quality    int
	MaxWidth   int
	MaxHeight  int
	Mode       string // "paced" or "events"
	Watermark  config.WatermarkPosition
	SaveFrames bool
	BuildSheet bool
	ExportFmt  string // "", "webp", "gif", "mp4"
	OutDir     string
}

// FrameMeta describes a captured burst frame in frames.json.
type FrameMeta struct {
	Index     int    `json:"index"`
	File      string `json:"file,omitempty"`
	ElapsedMS int64  `json:"elapsed_ms"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Changed   bool   `json:"changed"`
	Hash      string `json:"hash"`
}

// BurstManifest records honest timing metrics for a motion burst run.
type BurstManifest struct {
	Engine        string      `json:"engine"`
	Mode          string      `json:"mode"`
	TargetFPS     int         `json:"target_fps"`
	AchievedFPS   float64     `json:"achieved_fps"`
	DurationMS    int64       `json:"duration_ms"`
	FrameCount    int         `json:"frame_count"`
	DroppedFrames int         `json:"dropped_frames"`
	FilmstripPath string      `json:"filmstrip_path,omitempty"`
	MotionPath    string      `json:"motion_path,omitempty"`
	ManifestPath  string      `json:"manifest_path"`
	Frames        []FrameMeta `json:"frames"`
	Note          string      `json:"note,omitempty"`
}

type rawFrame struct {
	data      []byte
	elapsedMS int64
	hash      string
}

// CaptureBurst records live motion frames using CDP Page.startScreencast
// with immediate ack pacing and bounded memory, falling back to screenshot polling
// if the attached engine emits zero screencast frames.
func CaptureBurst(ctx context.Context, client *cdp.Client, sessionID string, opts BurstOptions) (*BurstManifest, error) {
	if opts.TargetFPS <= 0 {
		opts.TargetFPS = 14
	}
	if opts.TargetFPS > 30 {
		opts.TargetFPS = 30
	}
	if opts.Duration <= 0 {
		opts.Duration = time.Second
	}
	if opts.MaxFrames <= 0 {
		opts.MaxFrames = 120
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = 64 * 1024 * 1024
	}
	if opts.Quality <= 0 || opts.Quality > 100 {
		opts.Quality = 78
	}
	if opts.MaxWidth <= 0 {
		opts.MaxWidth = 720
	}
	if opts.MaxHeight <= 0 {
		opts.MaxHeight = 1280
	}
	if opts.Mode == "" {
		opts.Mode = "paced"
	}
	if opts.OutDir == "" {
		return nil, fmt.Errorf("burst output directory is required")
	}
	if err := os.MkdirAll(opts.OutDir, 0o700); err != nil {
		return nil, err
	}

	frames, dropped, engineMode, note, err := streamScreencast(ctx, client, sessionID, opts)
	if err != nil || len(frames) == 0 {
		// Fallback for older/restricted attached engines that don't fire screencast frames.
		polled, pDropped, pErr := pollScreenshots(ctx, client, sessionID, opts)
		if pErr == nil && len(polled) > 0 {
			frames = polled
			dropped = pDropped
			engineMode = "poll-fallback"
			if err != nil {
				note = fmt.Sprintf("screencast unavailable (%v); used screenshot polling fallback", err)
			} else {
				note = "compositor emitted no screencast frames; captured via polling fallback"
			}
		} else if err != nil {
			return nil, err
		}
	}

	durationMS := opts.Duration.Milliseconds()
	if len(frames) > 0 && frames[len(frames)-1].elapsedMS > durationMS {
		durationMS = frames[len(frames)-1].elapsedMS
	}
	achievedFPS := 0.0
	if durationMS > 0 {
		achievedFPS = math.Round((float64(len(frames))/(float64(durationMS)/1000.0))*100) / 100
	}

	manifest := &BurstManifest{
		Engine:        engineMode,
		Mode:          opts.Mode,
		TargetFPS:     opts.TargetFPS,
		AchievedFPS:   achievedFPS,
		DurationMS:    durationMS,
		FrameCount:    len(frames),
		DroppedFrames: dropped,
		Note:          note,
		Frames:        make([]FrameMeta, 0, len(frames)),
	}

	decoded := make([]*image.RGBA, 0, len(frames))
	prevHash := ""
	needDiskFrames := opts.SaveFrames || opts.ExportFmt != ""
	var frameFiles []string

	for i, rf := range frames {
		img, derr := DecodeImage(rf.data)
		if derr != nil {
			continue
		}
		changed := rf.hash != prevHash
		prevHash = rf.hash
		label := fmt.Sprintf("KinoTab · +%dms · f%02d/%d", rf.elapsedMS, i+1, opts.TargetFPS)
		stamped := ApplyWatermark(img, opts.Watermark, label)

		meta := FrameMeta{
			Index:     i + 1,
			ElapsedMS: rf.elapsedMS,
			Width:     img.Bounds().Dx(),
			Height:    img.Bounds().Dy(),
			Changed:   changed,
			Hash:      rf.hash[:12],
		}
		if needDiskFrames {
			name := fmt.Sprintf("frame_%03d.jpg", i+1)
			full := filepath.Join(opts.OutDir, name)
			f, ferr := os.Create(full)
			if ferr == nil {
				_ = jpeg.Encode(f, stamped, &jpeg.Options{Quality: opts.Quality})
				_ = f.Close()
				meta.File = name
				frameFiles = append(frameFiles, full)
			}
		}
		manifest.Frames = append(manifest.Frames, meta)
		if opts.BuildSheet {
			decoded = append(decoded, img)
		}
	}

	if opts.BuildSheet && len(decoded) > 0 {
		labels := make([]string, len(manifest.Frames))
		for i, fm := range manifest.Frames {
			labels[i] = fmt.Sprintf("+%dms", fm.ElapsedMS)
		}
		sheet := BuildFilmstrip(decoded, labels, opts.Watermark, fmt.Sprintf("KinoTab · %d frames · %.1f fps", len(decoded), manifest.AchievedFPS))
		if sheetBytes, err := EncodePNG(sheet); err == nil {
			sheetPath := filepath.Join(opts.OutDir, "filmstrip.png")
			if os.WriteFile(sheetPath, sheetBytes, 0o600) == nil {
				manifest.FilmstripPath = sheetPath
			}
		}
	}

	if opts.ExportFmt != "" && len(frameFiles) > 0 {
		outPath, err := ExportMotion(frameFiles, opts.OutDir, opts.ExportFmt, opts.TargetFPS)
		if err == nil {
			manifest.MotionPath = outPath
		} else {
			manifest.Note = appendNote(manifest.Note, "motion export skipped: "+err.Error())
		}
		// If user didn't ask to keep individual frame JPEGs, delete temp frame files.
		if !opts.SaveFrames {
			for _, fp := range frameFiles {
				_ = os.Remove(fp)
			}
			for i := range manifest.Frames {
				manifest.Frames[i].File = ""
			}
		}
	}

	manifestPath := filepath.Join(opts.OutDir, "frames.json")
	manifest.ManifestPath = manifestPath
	if b, err := json.MarshalIndent(manifest, "", "  "); err == nil {
		_ = os.WriteFile(manifestPath, b, 0o600)
	}
	return manifest, nil
}

func streamScreencast(ctx context.Context, client *cdp.Client, sessionID string, opts BurstOptions) ([]rawFrame, int, string, string, error) {
	everyNth := 1
	// Typical compositor runs at 60Hz; tune everyNthFrame lightly so phone CPU isn't flooded.
	if opts.TargetFPS <= 15 {
		everyNth = 2
	}
	var mu sync.Mutex
	var latest *rawFrame
	var frames []rawFrame
	var totalBytes int64
	var dropped int
	start := time.Now()
	prevHash := ""

	unsub := client.On("Page.screencastFrame", func(evt cdp.Event) {
		var p struct {
			Data      string `json:"data"`
			SessionID int    `json:"sessionId"`
		}
		if err := json.Unmarshal(evt.Params, &p); err != nil {
			return
		}
		// Acknowledge immediately so Chromium keeps emitting compositor frames.
		go func(sid int) {
			ackCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = client.SessionCall(ackCtx, sessionID, "Page.screencastFrameAck", map[string]any{
				"sessionId": sid,
			}, nil)
		}(p.SessionID)

		data, err := base64.StdEncoding.DecodeString(p.Data)
		if err != nil {
			return
		}
		sum := sha256.Sum256(data)
		rf := &rawFrame{
			data:      data,
			elapsedMS: time.Since(start).Milliseconds(),
			hash:      hex.EncodeToString(sum[:]),
		}

		mu.Lock()
		defer mu.Unlock()
		latest = rf
		if opts.Mode == "events" {
			if rf.hash == prevHash {
				return
			}
			if len(frames) >= opts.MaxFrames || totalBytes+int64(len(rf.data)) > opts.MaxBytes {
				dropped++
				return
			}
			prevHash = rf.hash
			totalBytes += int64(len(rf.data))
			frames = append(frames, *rf)
		}
	})
	defer unsub()

	err := client.SessionCall(ctx, sessionID, "Page.startScreencast", map[string]any{
		"format":        "jpeg",
		"quality":       opts.Quality,
		"maxWidth":      opts.MaxWidth,
		"maxHeight":     opts.MaxHeight,
		"everyNthFrame": everyNth,
	}, nil)
	if err != nil {
		return nil, 0, "screencast", "", err
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = client.SessionCall(stopCtx, sessionID, "Page.stopScreencast", nil, nil)
	}()

	interval := time.Duration(float64(time.Second) / float64(opts.TargetFPS))
	deadline := time.NewTimer(opts.Duration)
	defer deadline.Stop()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

loop:
	for {
		select {
		case <-ctx.Done():
			break loop
		case <-deadline.C:
			break loop
		case <-ticker.C:
			if opts.Mode == "paced" {
				mu.Lock()
				if latest != nil {
					if len(frames) >= opts.MaxFrames || totalBytes+int64(len(latest.data)) > opts.MaxBytes {
						dropped++
					} else {
						sample := *latest
						sample.elapsedMS = time.Since(start).Milliseconds()
						totalBytes += int64(len(sample.data))
						frames = append(frames, sample)
					}
				}
				mu.Unlock()
			}
		}
	}

	mu.Lock()
	defer mu.Unlock()
	return frames, dropped, "screencast", "", nil
}

func pollScreenshots(ctx context.Context, client *cdp.Client, sessionID string, opts BurstOptions) ([]rawFrame, int, error) {
	interval := time.Duration(float64(time.Second) / float64(opts.TargetFPS))
	deadline := time.Now().Add(opts.Duration)
	start := time.Now()
	var frames []rawFrame
	var totalBytes int64
	var dropped int

	for time.Now().Before(deadline) && len(frames) < opts.MaxFrames {
		tickStart := time.Now()
		var resp struct {
			Data string `json:"data"`
		}
		err := client.SessionCall(ctx, sessionID, "Page.captureScreenshot", map[string]any{
			"format":  "jpeg",
			"quality": opts.Quality,
		}, &resp)
		if err != nil {
			if len(frames) == 0 {
				return nil, dropped, err
			}
			dropped++
			continue
		}
		data, err := base64.StdEncoding.DecodeString(resp.Data)
		if err != nil {
			dropped++
			continue
		}
		if totalBytes+int64(len(data)) > opts.MaxBytes {
			dropped++
			break
		}
		sum := sha256.Sum256(data)
		frames = append(frames, rawFrame{
			data:      data,
			elapsedMS: time.Since(start).Milliseconds(),
			hash:      hex.EncodeToString(sum[:]),
		})
		totalBytes += int64(len(data))
		sleep := interval - time.Since(tickStart)
		if sleep > 0 {
			select {
			case <-ctx.Done():
				return frames, dropped, nil
			case <-time.After(sleep):
			}
		}
	}
	return frames, dropped, nil
}

// BuildFilmstrip stitches burst frames into a single crisp contact-sheet PNG
// so vision AI models inspect an entire animation burst in one image token call.
func BuildFilmstrip(frames []*image.RGBA, labels []string, watermarkPos config.WatermarkPosition, footerLabel string) *image.RGBA {
	n := len(frames)
	if n == 0 {
		return image.NewRGBA(image.Rect(0, 0, 1, 1))
	}
	cols := 7
	if n <= 4 {
		cols = n
	} else if n <= 6 {
		cols = 3
	} else if n <= 9 {
		cols = 3
	} else if n <= 12 {
		cols = 4
	} else if n <= 14 {
		cols = 7
	} else {
		cols = 5
	}
	rows := (n + cols - 1) / cols

	cellW := 220
	srcW := frames[0].Bounds().Dx()
	srcH := frames[0].Bounds().Dy()
	if srcW <= 0 || srcH <= 0 {
		srcW, srcH = 390, 844
	}
	cellH := int(float64(cellW) * float64(srcH) / float64(srcW))
	if cellH > 320 {
		cellH = 320
		cellW = int(float64(cellH) * float64(srcW) / float64(srcH))
	}
	gap := 8
	footerH := 28
	sheetW := cols*cellW + (cols+1)*gap
	sheetH := rows*cellH + (rows+1)*gap + footerH

	canvas := image.NewRGBA(image.Rect(0, 0, sheetW, sheetH))
	bg := color.RGBA{R: 15, G: 23, B: 42, A: 255}
	draw.Draw(canvas, canvas.Bounds(), &image.Uniform{C: bg}, image.Point{}, draw.Src)

	for i, fr := range frames {
		rIdx := i / cols
		cIdx := i % cols
		ox := gap + cIdx*(cellW+gap)
		oy := gap + rIdx*(cellH+gap)
		cellRect := image.Rect(ox, oy, ox+cellW, oy+cellH)
		thumb := scaleNearest(fr, cellW, cellH)
		draw.Draw(canvas, cellRect, thumb, image.Point{}, draw.Src)
		drawRectBorder(canvas, cellRect, 1, color.RGBA{R: 51, G: 65, B: 85, A: 255})

		lbl := fmt.Sprintf("f%02d", i+1)
		if i < len(labels) && labels[i] != "" {
			lbl = labels[i]
		}
		tw, th := measureText(lbl, 1)
		badge := image.Rect(ox+4, oy+4, ox+4+tw+6, oy+4+th+4)
		drawRoundedRect(canvas, badge, 3, color.RGBA{R: 15, G: 23, B: 42, A: 200})
		drawText(canvas, badge.Min.X+3, badge.Min.Y+2, lbl, color.RGBA{R: 248, G: 250, B: 252, A: 255}, 1)
	}

	if footerLabel == "" {
		footerLabel = fmt.Sprintf("KinoTab · %d frames", n)
	}
	drawText(canvas, gap, sheetH-footerH+10, footerLabel, color.RGBA{R: 148, G: 163, B: 184, A: 255}, 1)
	return ApplyWatermark(canvas, watermarkPos, "KinoTab")
}

// ExportMotion encodes saved frame JPEGs into animated WebP, GIF, or MP4 using available host tools.
func ExportMotion(frameFiles []string, outDir, format string, fps int) (string, error) {
	if len(frameFiles) == 0 {
		return "", fmt.Errorf("no frames to encode")
	}
	sorted := append([]string{}, frameFiles...)
	sort.Strings(sorted)
	delayMS := int(math.Round(1000.0 / float64(maxInt(fps, 1))))

	switch format {
	case "webp":
		img2webp := findTool("img2webp")
		if img2webp != "" {
			out := filepath.Join(outDir, "motion.webp")
			args := []string{"-loop", "0", "-d", fmt.Sprintf("%d", delayMS)}
			args = append(args, sorted...)
			args = append(args, "-o", out)
			if err := exec.Command(img2webp, args...).Run(); err == nil {
				return out, nil
			}
		}
		ffmpeg := findTool("ffmpeg")
		if ffmpeg != "" {
			out := filepath.Join(outDir, "motion.webp")
			pattern := filepath.Join(outDir, "frame_%03d.jpg")
			cmd := exec.Command(ffmpeg, "-y", "-framerate", fmt.Sprintf("%d", fps), "-i", pattern, "-loop", "0", out)
			if err := cmd.Run(); err == nil {
				return out, nil
			}
		}
		return "", fmt.Errorf("neither img2webp nor ffmpeg found")

	case "gif":
		ffmpeg := findTool("ffmpeg")
		if ffmpeg == "" {
			return "", fmt.Errorf("ffmpeg not found")
		}
		out := filepath.Join(outDir, "motion.gif")
		pattern := filepath.Join(outDir, "frame_%03d.jpg")
		cmd := exec.Command(ffmpeg, "-y", "-framerate", fmt.Sprintf("%d", fps), "-i", pattern, "-loop", "0", out)
		if err := cmd.Run(); err != nil {
			return "", err
		}
		return out, nil

	case "mp4":
		ffmpeg := findTool("ffmpeg")
		if ffmpeg == "" {
			return "", fmt.Errorf("ffmpeg not found")
		}
		out := filepath.Join(outDir, "motion.mp4")
		pattern := filepath.Join(outDir, "frame_%03d.jpg")
		cmd := exec.Command(ffmpeg, "-y", "-framerate", fmt.Sprintf("%d", fps), "-i", pattern, "-pix_fmt", "yuv420p", "-movflags", "+faststart", out)
		if err := cmd.Run(); err != nil {
			return "", err
		}
		return out, nil

	default:
		return "", fmt.Errorf("unsupported motion format %q (use webp|gif|mp4)", format)
	}
}

func scaleNearest(src *image.RGBA, dstW, dstH int) *image.RGBA {
	sb := src.Bounds()
	sw, sh := sb.Dx(), sb.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := 0; y < dstH; y++ {
		sy := sb.Min.Y + (y*sh)/dstH
		for x := 0; x < dstW; x++ {
			sx := sb.Min.X + (x*sw)/dstW
			dst.SetRGBA(x, y, src.RGBAAt(sx, sy))
		}
	}
	return dst
}

func findTool(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	for _, dir := range []string{"/data/data/com.termux/files/usr/bin", "/usr/local/bin", "/usr/bin"} {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

func appendNote(existing, extra string) string {
	if existing == "" {
		return extra
	}
	return existing + "; " + extra
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
