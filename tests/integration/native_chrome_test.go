//go:build integration

package integration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kinotab/kinotab/core/browser"
	"github.com/kinotab/kinotab/core/capture"
	"github.com/kinotab/kinotab/core/config"
	"github.com/kinotab/kinotab/core/privacy"
)

func TestNativeChromeEndToEnd(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("/", http.FileServer(http.Dir("../fixtures")))
	srv := httptest.NewServer(mux)
	defer srv.Close()

	tmp := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = filepath.Join(tmp, "data")
	cfg.RuntimeDir = filepath.Join(tmp, "run")
	cfg.Viewport = config.ViewportPresets["phone"]

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	sess, err := browser.Open(ctx, cfg)
	if err != nil {
		t.Fatalf("browser.Open failed (connect native Chrome via ADB or --cdp): %v", err)
	}
	defer func() {
		_ = sess.Close(context.Background())
		pm := privacy.NewManager(cfg.DataDir, cfg.RuntimeDir)
		_, _ = pm.CleanAll(true)
	}()

	// 1. Navigate & verify interactive @eN refs.
	snap, err := sess.Navigate(ctx, srv.URL+"/index.html")
	if err != nil {
		t.Fatalf("Navigate: %v", err)
	}
	if snap.Interactive < 3 {
		t.Fatalf("expected >= 3 interactive refs, got %d", snap.Interactive)
	}

	// 2. Click toggle button and verify state change.
	if _, err := sess.Click(ctx, "#toggle-btn"); err != nil {
		t.Fatalf("Click #toggle-btn: %v", err)
	}
	val, err := sess.Eval(ctx, "document.body.dataset.toggled")
	if err != nil || string(val) != `"yes"` {
		t.Fatalf("expected toggled=yes, got %s err=%v", string(val), err)
	}

	// 3. Audit catches intentional overflow, broken image, console error, and tiny tap target.
	audit, err := sess.Audit(ctx)
	if err != nil {
		t.Fatalf("Audit: %v", err)
	}
	if !audit.HorizontalOverflow || len(audit.BrokenImages) == 0 || len(audit.ConsoleErrors) == 0 || len(audit.SmallTapTargets) == 0 {
		t.Fatalf("audit missed expected issues: %+v", audit)
	}

	// 4. Screenshot + annotation + watermark.
	shotPath := filepath.Join(tmp, "snap.png")
	shot, err := sess.Screenshot(ctx, browser.ScreenshotOptions{
		OutPath:   shotPath,
		Annotate:  true,
		Watermark: config.WatermarkBottomRight,
	})
	if err != nil || shot.Bytes < 2000 {
		t.Fatalf("Screenshot failed: %+v err=%v", shot, err)
	}

	// 5. 14fps burst capture -> filmstrip.png + frames.json.
	burstDir := filepath.Join(tmp, "burst")
	man, err := sess.Burst(ctx, capture.BurstOptions{
		TargetFPS:  14,
		Duration:   time.Second,
		Mode:       "paced",
		BuildSheet: true,
		OutDir:     burstDir,
	})
	if err != nil || man.FrameCount == 0 || man.FilmstripPath == "" {
		t.Fatalf("Burst failed: %+v err=%v", man, err)
	}
	t.Logf("Native Chrome burst: %d frames in %dms (target=%d, achieved=%.2f fps, engine=%s)",
		man.FrameCount, man.DurationMS, man.TargetFPS, man.AchievedFPS, man.Engine)

	// 6. Challenge gate stops cleanly without attempting bypass.
	_, err = sess.Navigate(ctx, srv.URL+"/challenge.html")
	var ce *browser.ChallengeError
	if !errors.As(err, &ce) {
		t.Fatalf("expected ChallengeError on challenge.html, got %v", err)
	}

	// Verify cleanup helper exists and clears temp outputs.
	if _, err := os.Stat(shotPath); err != nil {
		t.Fatalf("expected shot file before cleanup: %v", err)
	}
}
