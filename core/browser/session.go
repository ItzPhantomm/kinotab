package browser

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kinotab/kinotab/core/capture"
	"github.com/kinotab/kinotab/core/cdp"
	"github.com/kinotab/kinotab/core/config"
	"github.com/kinotab/kinotab/core/engine"
	"github.com/kinotab/kinotab/core/guard"
	"github.com/kinotab/kinotab/core/inspector"
	"github.com/kinotab/kinotab/core/privacy"
)

// ChallengeError signals a detected human-verification gate where automation halted.
type ChallengeError struct {
	Challenge *guard.ChallengeResult
}

func (e *ChallengeError) Error() string {
	return fmt.Sprintf("%s (%s): %s", e.Challenge.Reason, e.Challenge.Provider, e.Challenge.HandoffHint)
}

// ScreenshotOptions controls single screenshot capture.
type ScreenshotOptions struct {
	OutPath   string
	FullPage  bool
	Annotate  bool
	Watermark config.WatermarkPosition
	Quality   int
}

// ScreenshotResult describes a saved or in-memory screenshot capture.
type ScreenshotResult struct {
	Path      string `json:"path,omitempty"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	Bytes     int    `json:"bytes"`
	Watermarked bool `json:"watermarked"`
	Annotated bool   `json:"annotated"`
	PNG       []byte `json:"-"`
}

// Status reports live session state.
type Status struct {
	Active         bool            `json:"active"`
	Engine         string          `json:"engine"`
	BrowserVersion string          `json:"browser_version"`
	URL            string          `json:"url"`
	Title          string          `json:"title"`
	Viewport       config.Viewport `json:"viewport"`
	Attached       bool            `json:"attached"`
}

// Session manages one active CDP-backed tab with privacy cleanup and inspection.
type Session struct {
	mu        sync.Mutex
	cfg       config.Config
	pm        *privacy.Manager
	inst      *engine.Instance
	client    *cdp.Client
	sessionID string
	collector *inspector.Collector
	unsubs    []func()
	url       string
	title     string
	closed    bool
}

// Open reaps orphaned sessions, resolves the best browser engine, dials CDP,
// enables dev domains, and applies the requested viewport preset.
func Open(ctx context.Context, cfg config.Config) (*Session, error) {
	pm := privacy.NewManager(cfg.DataDir, cfg.RuntimeDir)
	_, _ = pm.ReapOrphans()

	inst, err := engine.Resolve(ctx, cfg, pm)
	if err != nil {
		return nil, err
	}
	client, err := cdp.Dial(ctx, inst.WSURL)
	if err != nil {
		_ = inst.Close(context.Background())
		return nil, fmt.Errorf("connect CDP %s: %w", inst.WSURL, err)
	}

	s := &Session{
		cfg:       cfg,
		pm:        pm,
		inst:      inst,
		client:    client,
		collector: inspector.NewCollector(250),
	}
	// If connected to a browser-level WebSocket without targetId, attach to a page.
	if strings.Contains(inst.WSURL, "/devtools/browser/") && inst.TargetID != "" {
		var attached struct {
			SessionID string `json:"sessionId"`
		}
		if err := client.Call(ctx, "Target.attachToTarget", map[string]any{
			"targetId": inst.TargetID,
			"flatten":  true,
		}, &attached); err == nil {
			s.sessionID = attached.SessionID
		}
	}

	s.unsubs = s.collector.Attach(client)
	for _, domain := range []string{"Page.enable", "Runtime.enable", "Network.enable", "DOM.enable"} {
		_ = client.SessionCall(ctx, s.sessionID, domain, nil, nil)
	}
	_ = s.SetViewport(ctx, cfg.Viewport)
	return s, nil
}

// SetViewport configures responsive mobile/tablet/desktop viewport emulation.
func (s *Session) SetViewport(ctx context.Context, vp config.Viewport) error {
	s.mu.Lock()
	s.cfg.Viewport = vp
	s.mu.Unlock()
	return s.client.SessionCall(ctx, s.sessionID, "Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             vp.Width,
		"height":            vp.Height,
		"deviceScaleFactor": vp.DPR,
		"mobile":            vp.Mobile,
	}, nil)
}

// Navigate validates the target URL, loads the page, checks for challenge gates,
// and returns a compact interactive @e1..@eN snapshot.
func (s *Session) Navigate(ctx context.Context, rawURL string) (*inspector.Snapshot, error) {
	u, err := guard.ValidateURL(rawURL, s.cfg.AllowFile)
	if err != nil {
		return nil, err
	}
	s.collector.Reset()

	loadCh := make(chan struct{}, 1)
	unsub := s.client.On("Page.loadEventFired", func(_ cdp.Event) {
		select {
		case loadCh <- struct{}{}:
		default:
		}
	})
	defer unsub()

	var navResp struct {
		ErrorText string `json:"errorText"`
	}
	if err := s.client.SessionCall(ctx, s.sessionID, "Page.navigate", map[string]any{"url": u.String()}, &navResp); err != nil {
		return nil, err
	}
	if navResp.ErrorText != "" {
		return nil, fmt.Errorf("navigation failed: %s", navResp.ErrorText)
	}

	waitDur := s.cfg.ActionTimeout
	if waitDur <= 0 || waitDur > 15*time.Second {
		waitDur = 12 * time.Second
	}
	timer := time.NewTimer(waitDur)
	select {
	case <-loadCh:
		timer.Stop()
		time.Sleep(200 * time.Millisecond)
	case <-timer.C:
	case <-ctx.Done():
		timer.Stop()
		return nil, ctx.Err()
	}

	// Honest challenge-gate detection — never attempts to solve or bypass.
	if info, err := inspector.ProbeChallengeInfo(ctx, s.client, s.sessionID); err == nil {
		if ch := guard.DetectChallenge(info); ch != nil {
			s.mu.Lock()
			s.url = info.URL
			s.title = info.Title
			s.mu.Unlock()
			return nil, &ChallengeError{Challenge: ch}
		}
	}

	snap, err := s.collector.CaptureSnapshot(ctx, s.client, s.sessionID, 80)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.url = snap.URL
	s.title = snap.Title
	s.mu.Unlock()
	return snap, nil
}

// Reload reloads the active page.
func (s *Session) Reload(ctx context.Context) (*inspector.Snapshot, error) {
	s.collector.Reset()
	if err := s.client.SessionCall(ctx, s.sessionID, "Page.reload", map[string]any{"ignoreCache": false}, nil); err != nil {
		return nil, err
	}
	time.Sleep(500 * time.Millisecond)
	return s.Snapshot(ctx)
}

// Back navigates back in history if possible.
func (s *Session) Back(ctx context.Context) (*inspector.Snapshot, error) {
	_, err := s.Eval(ctx, "history.back(); true")
	if err != nil {
		return nil, err
	}
	time.Sleep(400 * time.Millisecond)
	return s.Snapshot(ctx)
}

// Snapshot returns compact interactive @e1..@eN element refs and text preview.
func (s *Session) Snapshot(ctx context.Context) (*inspector.Snapshot, error) {
	snap, err := s.collector.CaptureSnapshot(ctx, s.client, s.sessionID, 80)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.url = snap.URL
	s.title = snap.Title
	s.mu.Unlock()
	return snap, nil
}

// Screenshot captures real rendered pixels, optionally annotating @eN refs
// and applying the subtle post-compositor adaptive KinoTab watermark.
func (s *Session) Screenshot(ctx context.Context, opts ScreenshotOptions) (*ScreenshotResult, error) {
	params := map[string]any{"format": "png"}
	if opts.FullPage {
		params["captureBeyondViewport"] = true
		var metrics struct {
			ContentSize struct {
				Width  float64 `json:"width"`
				Height float64 `json:"height"`
			} `json:"contentSize"`
		}
		if err := s.client.SessionCall(ctx, s.sessionID, "Page.getLayoutMetrics", nil, &metrics); err == nil && metrics.ContentSize.Height > 0 {
			w := metrics.ContentSize.Width
			h := metrics.ContentSize.Height
			if h > 8000 {
				h = 8000
			}
			params["clip"] = map[string]any{"x": 0, "y": 0, "width": w, "height": h, "scale": 1}
		}
	}
	var resp struct {
		Data string `json:"data"`
	}
	if err := s.client.SessionCall(ctx, s.sessionID, "Page.captureScreenshot", params, &resp); err != nil {
		return nil, err
	}
	rawBytes, err := base64.StdEncoding.DecodeString(resp.Data)
	if err != nil {
		return nil, err
	}
	img, err := capture.DecodeImage(rawBytes)
	if err != nil {
		return nil, err
	}

	if opts.Annotate {
		refs := s.collector.Refs()
		if len(refs) == 0 {
			if _, err := s.Snapshot(ctx); err == nil {
				refs = s.collector.Refs()
			}
		}
		img = capture.AnnotateRefs(img, refs, s.cfg.Viewport.DPR)
	}

	wmPos := opts.Watermark
	if wmPos == "" {
		wmPos = s.cfg.Watermark
	}
	watermarked := wmPos != config.WatermarkOff
	if watermarked {
		img = capture.ApplyWatermark(img, wmPos, "KinoTab")
	}
	pngBytes, err := capture.EncodePNG(img)
	if err != nil {
		return nil, err
	}

	res := &ScreenshotResult{
		Width:       img.Bounds().Dx(),
		Height:      img.Bounds().Dy(),
		Bytes:       len(pngBytes),
		Watermarked: watermarked,
		Annotated:   opts.Annotate,
		PNG:         pngBytes,
	}
	if opts.OutPath != "" {
		if err := os.MkdirAll(filepath.Dir(opts.OutPath), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(opts.OutPath, pngBytes, 0o600); err != nil {
			return nil, err
		}
		res.Path = opts.OutPath
	}
	_, _ = s.pm.EnforceCaptureCap(s.cfg.MaxCacheBytes)
	return res, nil
}

// Burst captures live motion frames (default 14 fps) and builds a single contact-sheet filmstrip.
func (s *Session) Burst(ctx context.Context, opts capture.BurstOptions) (*capture.BurstManifest, error) {
	if opts.OutDir == "" {
		capDir, err := s.pm.CapturesDir()
		if err != nil {
			return nil, err
		}
		opts.OutDir = filepath.Join(capDir, fmt.Sprintf("burst-%d", time.Now().UnixMilli()))
	}
	if opts.Watermark == "" {
		opts.Watermark = s.cfg.Watermark
	}
	if opts.MaxFrames <= 0 {
		opts.MaxFrames = s.cfg.MaxBurstFrames
	}
	if opts.MaxBytes <= 0 {
		opts.MaxBytes = s.cfg.MaxBurstBytes
	}
	man, err := capture.CaptureBurst(ctx, s.client, s.sessionID, opts)
	if err != nil {
		return nil, err
	}
	_, _ = s.pm.EnforceCaptureCap(s.cfg.MaxCacheBytes)
	return man, nil
}

// Click clicks an element addressed by "@eN" ref or CSS selector.
func (s *Session) Click(ctx context.Context, target string) (string, error) {
	selector, box, err := s.resolveTarget(ctx, target)
	if err != nil {
		return "", err
	}
	if box.Width > 0 && box.Height > 0 {
		cx := box.X + box.Width/2
		cy := box.Y + box.Height/2
		var inputErr error
		if s.cfg.Viewport.Mobile {
			// Real Android Chrome / mobile emulation expects touch events or DOM click.
			errStart := s.client.SessionCall(ctx, s.sessionID, "Input.dispatchTouchEvent", map[string]any{
				"type": "touchStart",
				"touchPoints": []map[string]any{
					{"x": cx, "y": cy, "radiusX": 2, "radiusY": 2, "force": 1},
				},
			}, nil)
			errEnd := s.client.SessionCall(ctx, s.sessionID, "Input.dispatchTouchEvent", map[string]any{
				"type":        "touchEnd",
				"touchPoints": []map[string]any{},
			}, nil)
			if errStart != nil {
				inputErr = errStart
			} else if errEnd != nil {
				inputErr = errEnd
			}
		} else {
			for _, typ := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
				params := map[string]any{"type": typ, "x": cx, "y": cy}
				if typ != "mouseMoved" {
					params["button"] = "left"
					params["clickCount"] = 1
				}
				if err := s.client.SessionCall(ctx, s.sessionID, "Input.dispatchMouseEvent", params, nil); err != nil {
					inputErr = err
					break
				}
			}
		}
		if inputErr == nil {
			time.Sleep(80 * time.Millisecond)
			return selector, nil
		}
	}
	js := fmt.Sprintf(`(() => { const el = document.querySelector(%s); if (!el) return false; el.scrollIntoView({block:'center'}); el.click(); return true; })()`, quoteJS(selector))
	val, err := s.Eval(ctx, js)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(string(val)) != "true" {
		return "", fmt.Errorf("element not found: %s", target)
	}
	return selector, nil
}

// Type focuses a target element and inserts text.
func (s *Session) Type(ctx context.Context, target, text string, clearFirst bool) error {
	selector, _, err := s.resolveTarget(ctx, target)
	if err != nil {
		return err
	}
	js := fmt.Sprintf(`(() => {
		const el = document.querySelector(%s);
		if (!el) return false;
		el.focus();
		if (%t && 'value' in el) {
			el.value = '';
			el.dispatchEvent(new Event('input', {bubbles:true}));
		}
		return true;
	})()`, quoteJS(selector), clearFirst)
	val, err := s.Eval(ctx, js)
	if err != nil {
		return err
	}
	if strings.TrimSpace(string(val)) != "true" {
		return fmt.Errorf("element not found: %s", target)
	}
	return s.client.SessionCall(ctx, s.sessionID, "Input.insertText", map[string]any{"text": text}, nil)
}

// Hover moves pointer over the target element.
func (s *Session) Hover(ctx context.Context, target string) error {
	_, box, err := s.resolveTarget(ctx, target)
	if err != nil {
		return err
	}
	return s.client.SessionCall(ctx, s.sessionID, "Input.dispatchMouseEvent", map[string]any{
		"type": "mouseMoved",
		"x":    box.X + box.Width/2,
		"y":    box.Y + box.Height/2,
	}, nil)
}

// Press sends a single keyboard key event (e.g. Enter, Escape, Tab).
func (s *Session) Press(ctx context.Context, key string) error {
	k, code, vk := normalizeKey(key)
	for _, typ := range []string{"keyDown", "keyUp"} {
		params := map[string]any{"type": typ, "key": k, "code": code}
		if vk > 0 {
			params["windowsVirtualKeyCode"] = vk
		}
		if err := s.client.SessionCall(ctx, s.sessionID, "Input.dispatchKeyEvent", params, nil); err != nil {
			return err
		}
	}
	return nil
}

// Scroll scrolls the viewport ("up"|"down"|"top"|"bottom") or brings an element into view.
func (s *Session) Scroll(ctx context.Context, directionOrTarget string, px int) error {
	if px <= 0 {
		px = 500
	}
	switch strings.ToLower(strings.TrimSpace(directionOrTarget)) {
	case "down", "":
		_, err := s.Eval(ctx, fmt.Sprintf("window.scrollBy(0, %d); true", px))
		return err
	case "up":
		_, err := s.Eval(ctx, fmt.Sprintf("window.scrollBy(0, %d); true", -px))
		return err
	case "top":
		_, err := s.Eval(ctx, "window.scrollTo(0, 0); true")
		return err
	case "bottom":
		_, err := s.Eval(ctx, "window.scrollTo(0, document.body.scrollHeight); true")
		return err
	default:
		sel, _, err := s.resolveTarget(ctx, directionOrTarget)
		if err != nil {
			return err
		}
		_, err = s.Eval(ctx, fmt.Sprintf("(() => { const e = document.querySelector(%s); if (e) e.scrollIntoView({block:'center'}); return !!e; })()", quoteJS(sel)))
		return err
	}
}

// Wait pauses for a duration ("500ms", "1.5s"), "idle", or a CSS selector to appear.
func (s *Session) Wait(ctx context.Context, spec string) error {
	trimmed := strings.TrimSpace(spec)
	if trimmed == "" || trimmed == "idle" {
		time.Sleep(400 * time.Millisecond)
		return nil
	}
	if d, err := time.ParseDuration(trimmed); err == nil {
		select {
		case <-time.After(d):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if ms, err := strconv.Atoi(trimmed); err == nil {
		select {
		case <-time.After(time.Duration(ms) * time.Millisecond):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	deadline := time.Now().Add(s.cfg.ActionTimeout)
	for time.Now().Before(deadline) {
		val, err := s.Eval(ctx, fmt.Sprintf("!!document.querySelector(%s)", quoteJS(trimmed)))
		if err == nil && strings.TrimSpace(string(val)) == "true" {
			return nil
		}
		select {
		case <-time.After(150 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("timed out waiting for %q", trimmed)
}

// Eval evaluates JavaScript inside the page context and returns raw JSON value.
func (s *Session) Eval(ctx context.Context, expr string) (json.RawMessage, error) {
	var resp struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := s.client.SessionCall(ctx, s.sessionID, "Runtime.evaluate", map[string]any{
		"expression":    expr,
		"returnByValue": true,
		"awaitPromise":  true,
	}, &resp); err != nil {
		return nil, err
	}
	if resp.ExceptionDetails != nil {
		return nil, fmt.Errorf("js exception: %s", resp.ExceptionDetails.Text)
	}
	return resp.Result.Value, nil
}

// Audit runs the single-call UI/runtime bug check.
func (s *Session) Audit(ctx context.Context) (*inspector.AuditReport, error) {
	return s.collector.RunAudit(ctx, s.client, s.sessionID)
}

// Console returns captured console logs.
func (s *Session) Console() []inspector.ConsoleEntry {
	return s.collector.ConsoleLogs()
}

// Network returns redacted network logs.
func (s *Session) Network() []inspector.NetworkEntry {
	return s.collector.NetworkLogs()
}

// Status reports current session status.
func (s *Session) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Status{
		Active:         !s.closed,
		Engine:         s.inst.Kind,
		BrowserVersion: s.inst.BrowserVersion,
		URL:            s.url,
		Title:          s.title,
		Viewport:       s.cfg.Viewport,
		Attached:       s.inst.Attached,
	}
}

// Close closes the CDP session, removes temp tabs, kills managed processes,
// tears down any ADB forward, and wipes ephemeral profile files.
func (s *Session) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	unsubs := s.unsubs
	s.unsubs = nil
	s.mu.Unlock()

	for _, fn := range unsubs {
		if fn != nil {
			fn()
		}
	}
	_ = s.client.Close()
	err := s.inst.Close(ctx)
	return err
}

func (s *Session) resolveTarget(ctx context.Context, target string) (string, inspector.Rect, error) {
	trimmed := strings.TrimSpace(target)
	if trimmed == "" {
		return "", inspector.Rect{}, fmt.Errorf("target ref or selector is required")
	}
	if el, ok := s.collector.LookupRef(trimmed); ok {
		return el.Selector, el.Box, nil
	}
	if strings.HasPrefix(trimmed, "@e") {
		return "", inspector.Rect{}, fmt.Errorf("unknown ref %s (run `snapshot` first)", trimmed)
	}
	// Resolve CSS selector bounding box live.
	var box inspector.Rect
	raw, err := s.Eval(ctx, fmt.Sprintf(`(() => {
		const el = document.querySelector(%s);
		if (!el) return null;
		el.scrollIntoView({block:'center'});
		const r = el.getBoundingClientRect();
		return { x: r.x, y: r.y, width: r.width, height: r.height };
	})()`, quoteJS(trimmed)))
	if err != nil {
		return trimmed, box, err
	}
	if string(raw) == "null" {
		return "", box, fmt.Errorf("selector not found: %s", trimmed)
	}
	_ = json.Unmarshal(raw, &box)
	return trimmed, box, nil
}

func quoteJS(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func normalizeKey(key string) (k, code string, vk int) {
	switch strings.ToLower(strings.TrimSpace(key)) {
	case "enter", "return":
		return "Enter", "Enter", 13
	case "tab":
		return "Tab", "Tab", 9
	case "esc", "escape":
		return "Escape", "Escape", 27
	case "backspace":
		return "Backspace", "Backspace", 8
	case "space", " ":
		return " ", "Space", 32
	case "arrowdown", "down":
		return "ArrowDown", "ArrowDown", 40
	case "arrowup", "up":
		return "ArrowUp", "ArrowUp", 38
	case "arrowleft", "left":
		return "ArrowLeft", "ArrowLeft", 37
	case "arrowright", "right":
		return "ArrowRight", "ArrowRight", 39
	default:
		return key, key, 0
	}
}

// IsChallengeError extracts a ChallengeError if present.
func IsChallengeError(err error) (*ChallengeError, bool) {
	var ce *ChallengeError
	if errors.As(err, &ce) {
		return ce, true
	}
	return nil, false
}
