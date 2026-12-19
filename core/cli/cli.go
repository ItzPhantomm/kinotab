package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kinotab/kinotab/core/browser"
	"github.com/kinotab/kinotab/core/capture"
	"github.com/kinotab/kinotab/core/config"
	"github.com/kinotab/kinotab/core/daemon"
	"github.com/kinotab/kinotab/core/doctor"
	"github.com/kinotab/kinotab/core/inspector"
	"github.com/kinotab/kinotab/core/mcp"
	"github.com/kinotab/kinotab/core/privacy"
)

type globalOpts struct {
	JSON        bool
	Engine      string
	CDPURL      string
	BrowserPath string
	ADBSerial   string
	ADBPort     int
	Viewport    string
	Watermark   string
	NoWatermark bool
	AllowFile   bool
	KeepTab     bool
	IdleTimeout string
}

// Run executes the KinoTab CLI and returns a deterministic exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	g, rest, err := parseGlobals(args)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return config.ExitUsage
	}
	cfg, err := applyGlobals(config.DefaultConfig(), g)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return config.ExitUsage
	}

	if len(rest) == 0 {
		printHelp(stdout)
		return config.ExitOK
	}
	cmd := rest[0]
	cmdArgs := rest[1:]

	switch cmd {
	case "help", "-h", "--help":
		printHelp(stdout)
		return config.ExitOK

	case "version", "-v", "--version":
		if g.JSON {
			writeJSON(stdout, map[string]string{"name": config.AppName, "version": config.Version})
		} else {
			fmt.Fprintf(stdout, "%s %s\n", config.AppName, config.Version)
		}
		return config.ExitOK

	case "__daemon":
		if err := daemon.Serve(cfg); err != nil {
			fmt.Fprintf(stderr, "daemon error: %v\n", err)
			return config.ExitError
		}
		return config.ExitOK

	case "doctor":
		return cmdDoctor(cfg, g.JSON, stdout)

	case "clean":
		return cmdClean(cfg, cmdArgs, g.JSON, stdout, stderr)

	case "mcp":
		if len(cmdArgs) > 0 && cmdArgs[0] == "init" {
			target := "generic"
			if len(cmdArgs) > 1 {
				target = cmdArgs[1]
			}
			fmt.Fprint(stdout, mcp.GenerateClientConfig(target))
			return config.ExitOK
		}
		if err := mcp.Serve(cfg, stdin, stdout); err != nil {
			fmt.Fprintf(stderr, "mcp error: %v\n", err)
			return config.ExitError
		}
		return config.ExitOK

	case "diff":
		return cmdDiff(cmdArgs, g.JSON, stdout, stderr)

	case "open":
		if len(cmdArgs) == 0 {
			fmt.Fprintln(stderr, "usage: kinotab open <url>")
			return config.ExitUsage
		}
		return callDaemon(cfg, "open", map[string]any{"url": cmdArgs[0], "config": cfg}, g.JSON, true, stdout, stderr, formatSnapshot)

	case "reload":
		return callDaemon(cfg, "reload", nil, g.JSON, true, stdout, stderr, formatSnapshot)

	case "back":
		return callDaemon(cfg, "back", nil, g.JSON, true, stdout, stderr, formatSnapshot)

	case "snapshot":
		return callDaemon(cfg, "snapshot", nil, g.JSON, true, stdout, stderr, formatSnapshot)

	case "snap", "screenshot":
		return cmdSnap(cfg, cmdArgs, g.JSON, stdout, stderr)

	case "burst":
		return cmdBurst(cfg, cmdArgs, g.JSON, stdout, stderr)

	case "click":
		if len(cmdArgs) == 0 {
			fmt.Fprintln(stderr, "usage: kinotab click <@ref|css>")
			return config.ExitUsage
		}
		return callDaemon(cfg, "click", map[string]string{"target": cmdArgs[0]}, g.JSON, true, stdout, stderr, nil)

	case "type", "fill":
		if len(cmdArgs) < 2 {
			fmt.Fprintf(stderr, "usage: kinotab %s <@ref|css> <text>\n", cmd)
			return config.ExitUsage
		}
		return callDaemon(cfg, cmd, map[string]string{"target": cmdArgs[0], "text": strings.Join(cmdArgs[1:], " ")}, g.JSON, true, stdout, stderr, nil)

	case "hover":
		if len(cmdArgs) == 0 {
			fmt.Fprintln(stderr, "usage: kinotab hover <@ref|css>")
			return config.ExitUsage
		}
		return callDaemon(cfg, "hover", map[string]string{"target": cmdArgs[0]}, g.JSON, true, stdout, stderr, nil)

	case "press":
		if len(cmdArgs) == 0 {
			fmt.Fprintln(stderr, "usage: kinotab press <key>")
			return config.ExitUsage
		}
		return callDaemon(cfg, "press", map[string]string{"key": cmdArgs[0]}, g.JSON, true, stdout, stderr, nil)

	case "scroll":
		target := "down"
		px := 500
		if len(cmdArgs) > 0 {
			target = cmdArgs[0]
		}
		if len(cmdArgs) > 1 {
			_, _ = fmt.Sscanf(cmdArgs[1], "%d", &px)
		}
		return callDaemon(cfg, "scroll", map[string]any{"target": target, "px": px}, g.JSON, true, stdout, stderr, nil)

	case "wait":
		spec := "idle"
		if len(cmdArgs) > 0 {
			spec = cmdArgs[0]
		}
		return callDaemon(cfg, "wait", map[string]string{"spec": spec}, g.JSON, true, stdout, stderr, nil)

	case "eval":
		if len(cmdArgs) == 0 {
			fmt.Fprintln(stderr, "usage: kinotab eval <js-expression>")
			return config.ExitUsage
		}
		return callDaemon(cfg, "eval", map[string]string{"expr": strings.Join(cmdArgs, " ")}, g.JSON, true, stdout, stderr, nil)

	case "audit":
		return callDaemon(cfg, "audit", nil, g.JSON, true, stdout, stderr, formatAudit)

	case "console":
		return callDaemon(cfg, "console", nil, g.JSON, true, stdout, stderr, nil)

	case "network":
		return callDaemon(cfg, "network", nil, g.JSON, true, stdout, stderr, nil)

	case "status":
		return callDaemon(cfg, "status", nil, g.JSON, false, stdout, stderr, nil)

	case "close", "stop":
		return callDaemon(cfg, "close", nil, g.JSON, false, stdout, stderr, nil)

	default:
		fmt.Fprintf(stderr, "unknown command %q — run `kinotab help`\n", cmd)
		return config.ExitUsage
	}
}

func cmdDoctor(cfg config.Config, asJSON bool, stdout io.Writer) int {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	rep := doctor.Probe(ctx, cfg.CDPURL, cfg.DataDir)
	if rep.ADBPath != "" {
		if devices, err := doctor.ListADBDevices(ctx); err == nil {
			rep.ADBDevices = devices
			if len(devices) > 0 {
				rep.Ready = true
			}
		}
	}
	if asJSON {
		writeJSON(stdout, rep)
		if rep.Ready {
			return config.ExitOK
		}
		return config.ExitEngineMissing
	}
	fmt.Fprintf(stdout, "%s v%s — Environment Check\n", config.AppName, config.Version)
	fmt.Fprintf(stdout, "  Host:        %s/%s (%s)\n", rep.OS, rep.Arch, rep.Environment)
	fmt.Fprintf(stdout, "  Memory:      %d MB avail / %d MB total\n", rep.MemAvailMB, rep.MemTotalMB)
	fmt.Fprintf(stdout, "  Disk free:   %d MB\n", rep.DiskFreeMB)
	if rep.LiveCDP {
		fmt.Fprintf(stdout, "  Live CDP:    READY (%s — %s)\n", rep.LiveCDPURL, rep.LiveBrowser)
	} else {
		fmt.Fprintf(stdout, "  Live CDP:    none on %s\n", fallback(cfg.CDPURL, "http://127.0.0.1:9222"))
	}
	if rep.ADBPath != "" {
		fmt.Fprintf(stdout, "  ADB:         %s (%d device(s) online)\n", rep.ADBPath, len(rep.ADBDevices))
		for _, d := range rep.ADBDevices {
			fmt.Fprintf(stdout, "               - %s\n", d)
		}
	}
	for _, c := range rep.Candidates {
		status := "usable"
		if !c.Usable {
			status = "SKIPPED (" + c.Kind + ")"
		}
		fmt.Fprintf(stdout, "  Browser:     %s [%s]\n", c.Path, status)
		if c.Note != "" {
			fmt.Fprintf(stdout, "               %s\n", c.Note)
		}
	}
	fmt.Fprintf(stdout, "  Media tools: ffmpeg=%s img2webp=%s cwebp=%s\n",
		foundLabel(rep.Media.FFmpeg), foundLabel(rep.Media.Img2WebP), foundLabel(rep.Media.CWebP))
	if len(rep.Hints) > 0 {
		fmt.Fprintln(stdout, "\nNext steps:")
		for _, h := range rep.Hints {
			fmt.Fprintf(stdout, "  • %s\n", h)
		}
	}
	if rep.Ready {
		return config.ExitOK
	}
	return config.ExitEngineMissing
}

func cmdClean(cfg config.Config, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("clean", flag.ContinueOnError)
	fs.SetOutput(stderr)
	all := fs.Bool("all", false, "also delete captured screenshots and bursts")
	if err := fs.Parse(args); err != nil {
		return config.ExitUsage
	}
	// Stop daemon first if running so it drops its active profile cleanly.
	_, _ = daemon.Call(context.Background(), cfg, "close", nil, false)
	pm := privacy.NewManager(cfg.DataDir, cfg.RuntimeDir)
	rep, err := pm.CleanAll(*all)
	if err != nil {
		fmt.Fprintf(stderr, "clean error: %v\n", err)
		return config.ExitError
	}
	if asJSON {
		writeJSON(stdout, rep)
		return config.ExitOK
	}
	fmt.Fprintf(stdout, "Cleaned %d profile(s), %d capture(s), %d socket(s) — freed %s.\n",
		rep.RemovedProfiles, rep.RemovedCaptures, rep.RemovedSockets, formatBytes(rep.FreedBytes))
	return config.ExitOK
}

func cmdSnap(cfg config.Config, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("snap", flag.ContinueOnError)
	fs.SetOutput(stderr)
	full := fs.Bool("full", false, "capture full scrollable page")
	annotate := fs.Bool("annotate", false, "draw @eN element badges on screenshot")
	out := fs.String("out", "", "output PNG path")
	if err := fs.Parse(args); err != nil {
		return config.ExitUsage
	}
	outPath := *out
	if outPath == "" && fs.NArg() > 0 {
		outPath = fs.Arg(0)
	}
	if outPath == "" {
		pm := privacy.NewManager(cfg.DataDir, cfg.RuntimeDir)
		dir, err := pm.CapturesDir()
		if err != nil {
			fmt.Fprintf(stderr, "error: %v\n", err)
			return config.ExitError
		}
		outPath = filepath.Join(dir, fmt.Sprintf("snap-%d.png", time.Now().UnixMilli()))
	}
	params := browser.ScreenshotOptions{
		OutPath:   outPath,
		FullPage:  *full,
		Annotate:  *annotate,
		Watermark: cfg.Watermark,
	}
	return callDaemon(cfg, "snap", params, asJSON, true, stdout, stderr, func(raw json.RawMessage) string {
		var r browser.ScreenshotResult
		if json.Unmarshal(raw, &r) != nil {
			return string(raw)
		}
		return fmt.Sprintf("Saved %s (%dx%d, %s, watermark=%t, annotated=%t)",
			r.Path, r.Width, r.Height, formatBytes(int64(r.Bytes)), r.Watermarked, r.Annotated)
	})
}

func cmdBurst(cfg config.Config, args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("burst", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fps := fs.Int("fps", cfg.DefaultBurstFPS, "target frames per second (1..30)")
	durStr := fs.String("duration", "1s", "capture duration (e.g. 1s, 1500ms)")
	mode := fs.String("mode", "paced", "capture mode: paced|events")
	quality := fs.Int("quality", 78, "JPEG quality 1..100")
	keepFrames := fs.Bool("frames", false, "keep individual frame JPEGs alongside filmstrip")
	sheet := fs.Bool("sheet", true, "stitch frames into a single contact-sheet filmstrip.png")
	format := fs.String("format", "", "optional motion export: webp|gif|mp4")
	outDir := fs.String("out", "", "output directory")
	if err := fs.Parse(args); err != nil {
		return config.ExitUsage
	}
	dur, err := time.ParseDuration(*durStr)
	if err != nil {
		fmt.Fprintf(stderr, "invalid --duration %q: %v\n", *durStr, err)
		return config.ExitUsage
	}
	dir := *outDir
	if dir == "" && fs.NArg() > 0 {
		dir = fs.Arg(0)
	}
	opts := capture.BurstOptions{
		TargetFPS:  *fps,
		Duration:   dur,
		Mode:       *mode,
		Quality:    *quality,
		Watermark:  cfg.Watermark,
		SaveFrames: *keepFrames,
		BuildSheet: *sheet,
		ExportFmt:  strings.ToLower(*format),
		OutDir:     dir,
	}
	return callDaemon(cfg, "burst", opts, asJSON, true, stdout, stderr, func(raw json.RawMessage) string {
		var m capture.BurstManifest
		if json.Unmarshal(raw, &m) != nil {
			return string(raw)
		}
		lines := []string{
			fmt.Sprintf("Burst complete: %d frames in %dms (target %d fps, achieved %.1f fps, mode=%s/%s, dropped=%d)",
				m.FrameCount, m.DurationMS, m.TargetFPS, m.AchievedFPS, m.Engine, m.Mode, m.DroppedFrames),
			fmt.Sprintf("  Manifest:  %s", m.ManifestPath),
		}
		if m.FilmstripPath != "" {
			lines = append(lines, fmt.Sprintf("  Filmstrip: %s", m.FilmstripPath))
		}
		if m.MotionPath != "" {
			lines = append(lines, fmt.Sprintf("  Motion:    %s", m.MotionPath))
		}
		if m.Note != "" {
			lines = append(lines, fmt.Sprintf("  Note:      %s", m.Note))
		}
		return strings.Join(lines, "\n")
	})
}

func cmdDiff(args []string, asJSON bool, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("diff", flag.ContinueOnError)
	fs.SetOutput(stderr)
	threshold := fs.Int("threshold", 8, "per-channel tolerance 0..255")
	if err := fs.Parse(args); err != nil {
		return config.ExitUsage
	}
	if fs.NArg() < 2 {
		fmt.Fprintln(stderr, "usage: kinotab diff [--threshold N] <before.png> <after.png> [diff.png]")
		return config.ExitUsage
	}
	beforeBytes, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return config.ExitError
	}
	afterBytes, err := os.ReadFile(fs.Arg(1))
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return config.ExitError
	}
	img1, err := capture.DecodeImage(beforeBytes)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return config.ExitError
	}
	img2, err := capture.DecodeImage(afterBytes)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return config.ExitError
	}
	res, err := capture.DiffImages(img1, img2, *threshold)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return config.ExitError
	}
	if fs.NArg() >= 3 {
		outPath := fs.Arg(2)
		if b, err := capture.EncodePNG(res.DiffImage); err == nil {
			_ = os.MkdirAll(filepath.Dir(outPath), 0o700)
			_ = os.WriteFile(outPath, b, 0o600)
		}
	}
	if asJSON {
		writeJSON(stdout, res)
		return config.ExitOK
	}
	fmt.Fprintf(stdout, "Diff: %.2f%% changed (%d / %d pixels)\n", res.ChangedPct, res.ChangedPixels, res.TotalPixels)
	if res.ChangedBox != nil {
		fmt.Fprintf(stdout, "  Bounds: x=%d y=%d w=%d h=%d\n", res.ChangedBox.X, res.ChangedBox.Y, res.ChangedBox.Width, res.ChangedBox.Height)
	}
	return config.ExitOK
}

func callDaemon(
	cfg config.Config,
	method string,
	params any,
	asJSON bool,
	autoStart bool,
	stdout, stderr io.Writer,
	formatFn func(json.RawMessage) string,
) int {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	defer cancel()
	resp, err := daemon.Call(ctx, cfg, method, params, autoStart)
	if err != nil {
		fmt.Fprintf(stderr, "error: %v\n", err)
		return config.ExitError
	}
	if !resp.OK {
		if asJSON {
			writeJSON(stdout, resp)
		} else {
			fmt.Fprintf(stderr, "error: %s\n", resp.Error)
		}
		if resp.ExitCode != 0 {
			return resp.ExitCode
		}
		return config.ExitError
	}
	if asJSON {
		fmt.Fprintln(stdout, string(resp.Result))
		return config.ExitOK
	}
	if formatFn != nil {
		fmt.Fprintln(stdout, formatFn(resp.Result))
	} else {
		fmt.Fprintln(stdout, string(resp.Result))
	}
	return config.ExitOK
}

func parseGlobals(args []string) (globalOpts, []string, error) {
	var g globalOpts
	var rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		nextVal := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("flag %s requires a value", a)
			}
			i++
			return args[i], nil
		}
		switch {
		case a == "--json":
			g.JSON = true
		case a == "--no-watermark":
			g.NoWatermark = true
		case a == "--allow-file":
			g.AllowFile = true
		case a == "--keep-tab":
			g.KeepTab = true
		case a == "--engine":
			v, err := nextVal()
			if err != nil {
				return g, nil, err
			}
			g.Engine = v
		case a == "--cdp":
			v, err := nextVal()
			if err != nil {
				return g, nil, err
			}
			g.CDPURL = v
		case a == "--browser":
			v, err := nextVal()
			if err != nil {
				return g, nil, err
			}
			g.BrowserPath = v
		case a == "--adb-serial":
			v, err := nextVal()
			if err != nil {
				return g, nil, err
			}
			g.ADBSerial = v
		case a == "--adb-port":
			v, err := nextVal()
			if err != nil {
				return g, nil, err
			}
			_, err = fmt.Sscanf(v, "%d", &g.ADBPort)
			if err != nil {
				return g, nil, fmt.Errorf("invalid --adb-port %q", v)
			}
		case a == "--viewport":
			v, err := nextVal()
			if err != nil {
				return g, nil, err
			}
			g.Viewport = v
		case a == "--watermark":
			v, err := nextVal()
			if err != nil {
				return g, nil, err
			}
			g.Watermark = v
		case a == "--idle-timeout":
			v, err := nextVal()
			if err != nil {
				return g, nil, err
			}
			g.IdleTimeout = v
		default:
			rest = append(rest, args[i:]...)
			return g, rest, nil
		}
	}
	return g, rest, nil
}

func applyGlobals(cfg config.Config, g globalOpts) (config.Config, error) {
	if g.Engine != "" {
		cfg.Engine = g.Engine
	}
	if g.CDPURL != "" {
		cfg.CDPURL = g.CDPURL
	}
	if g.BrowserPath != "" {
		cfg.BrowserPath = g.BrowserPath
	}
	if g.ADBSerial != "" {
		cfg.ADBSerial = g.ADBSerial
	}
	if g.ADBPort > 0 {
		cfg.ADBPort = g.ADBPort
	}
	if g.Viewport != "" {
		vp, err := config.ParseViewport(g.Viewport)
		if err != nil {
			return cfg, err
		}
		cfg.Viewport = vp
	}
	if g.NoWatermark {
		cfg.Watermark = config.WatermarkOff
	} else if g.Watermark != "" {
		wm, err := config.ParseWatermark(g.Watermark)
		if err != nil {
			return cfg, err
		}
		cfg.Watermark = wm
	}
	if g.AllowFile {
		cfg.AllowFile = true
	}
	if g.KeepTab {
		cfg.KeepTab = true
	}
	if g.IdleTimeout != "" {
		d, err := time.ParseDuration(g.IdleTimeout)
		if err != nil {
			return cfg, fmt.Errorf("invalid --idle-timeout %q: %w", g.IdleTimeout, err)
		}
		cfg.IdleTimeout = d
	}
	return cfg, nil
}

func formatSnapshot(raw json.RawMessage) string {
	var s inspector.Snapshot
	if json.Unmarshal(raw, &s) != nil {
		return string(raw)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s — %s (%d interactive)\n", fallback(s.Title, "(untitled)"), s.URL, s.Interactive)
	for _, el := range s.Elements {
		label := el.Name
		if label == "" {
			label = el.Placeholder
		}
		fmt.Fprintf(&b, "  %-4s %-9s %q\n", el.Ref, el.Role, label)
	}
	return strings.TrimRight(b.String(), "\n")
}

func formatAudit(raw json.RawMessage) string {
	var a inspector.AuditReport
	if json.Unmarshal(raw, &a) != nil {
		return string(raw)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Audit: %s (%s) — %d issue(s)\n", a.URL, a.Viewport, a.IssueCount)
	if a.HorizontalOverflow {
		fmt.Fprintf(&b, "  ! Horizontal overflow: +%gpx (%s)\n", a.OverflowDeltaPx, strings.Join(a.OverflowCulprits, ", "))
	}
	for _, img := range a.BrokenImages {
		fmt.Fprintf(&b, "  ! Broken image: %s\n", img)
	}
	for _, tap := range a.SmallTapTargets {
		fmt.Fprintf(&b, "  ! Small tap target (<44px): %s\n", tap)
	}
	for _, c := range a.ConsoleErrors {
		fmt.Fprintf(&b, "  ! Console %s: %s\n", c.Level, c.Text)
	}
	for _, n := range a.FailedRequests {
		fmt.Fprintf(&b, "  ! Network %s %s -> %d %s\n", n.Method, n.URL, n.Status, n.ErrorText)
	}
	return strings.TrimRight(b.String(), "\n")
}

func printHelp(w io.Writer) {
	fmt.Fprintf(w, `%s v%s — %s

Usage:
  kinotab [global flags] <command> [args]

Global flags:
  --json                  Output strict JSON for AI agents
  --engine <mode>         auto | adb | attach | system (default: auto)
  --cdp <url>             Attach to Chrome DevTools URL (http/ws)
  --viewport <preset>     phone-sm|phone|phone-lg|tablet|desktop|WxH[@dpr]
  --watermark <pos>       br | bl | tr | tl | off (default: br)
  --no-watermark          Disable corner brand watermark
  --keep-tab              Reuse an existing tab instead of opening a temp tab
  --allow-file            Allow file:// URLs
  --idle-timeout <dur>    Auto-stop idle daemon (default: 120s)

Commands:
  doctor                  Check Termux/PRoot/Chrome/ADB/RAM/media readiness
  open <url>              Open URL and list @e1..@eN interactive refs
  snapshot                Refresh interactive @eN element refs
  snap [flags] [out.png]  Capture screenshot (--full, --annotate, --out)
  burst [flags] [dir]     Capture motion burst (--fps 14, --duration 1s, --sheet, --format webp|gif|mp4, --frames)
  click <@ref|css>        Click element
  type <@ref|css> <text>  Type into element
  fill <@ref|css> <text>  Clear and fill input element
  hover <@ref|css>        Hover over element
  press <key>             Press keyboard key (Enter, Escape, Tab, ...)
  scroll <dir|@ref> [px]  Scroll up|down|top|bottom or element into view
  wait <ms|css|idle>      Wait for duration or CSS selector
  eval <js>               Evaluate JavaScript expression
  audit                   Check overflow, broken images, tap targets, console, network
  console                 Show captured console logs
  network                 Show redacted network requests
  diff <a.png> <b.png>    Pixel diff two screenshots (optional 3rd arg writes diff PNG)
  status                  Show active daemon/session state
  close                   Close browser session and wipe ephemeral profile
  clean [--all]           Delete temp profiles, stale sockets, and (with --all) captures
  mcp [init [client]]     Start stdio MCP server or print client config (claude|cursor|codex|gemini)
  version                 Print version
`, config.AppName, config.Version, config.Tagline)
}

func writeJSON(w io.Writer, v any) {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func formatBytes(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.2f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func foundLabel(p string) string {
	if p == "" {
		return "missing"
	}
	return "ok"
}

func fallback(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
