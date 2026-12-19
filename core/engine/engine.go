package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"github.com/kinotab/kinotab/core/cdp"
	"github.com/kinotab/kinotab/core/config"
	"github.com/kinotab/kinotab/core/doctor"
	"github.com/kinotab/kinotab/core/privacy"
)

// ErrEngineMissing indicates no live CDP endpoint, ADB Chrome, or usable browser binary exists.
var ErrEngineMissing = errors.New("no usable browser engine found")

// Instance represents an active CDP-backed browser target.
type Instance struct {
	Kind           string
	BrowserVersion string
	HTTPBase       string
	WSURL          string
	TargetID       string
	Attached       bool
	KeepTab        bool
	SessionID      string
	ProfileDir     string
	cmd            *exec.Cmd
	adbForwardPort int
	adbSerial      string
	privacyMgr     *privacy.Manager
	closed         bool
}

// Resolve attaches to or starts a real browser according to cfg.Engine.
func Resolve(ctx context.Context, cfg config.Config, pm *privacy.Manager) (*Instance, error) {
	mode := strings.ToLower(strings.TrimSpace(cfg.Engine))
	if mode == "" {
		mode = "auto"
	}

	switch mode {
	case "attach":
		target := cfg.CDPURL
		if target == "" {
			target = fmt.Sprintf("http://127.0.0.1:%d", cfg.ADBPort)
		}
		return attachCDP(ctx, target, "attach", cfg.KeepTab)

	case "adb":
		return attachADB(ctx, cfg.ADBSerial, cfg.ADBPort, cfg.KeepTab)

	case "system", "shell":
		return launchSystem(ctx, cfg, pm)

	case "auto":
		if cfg.CDPURL != "" {
			return attachCDP(ctx, cfg.CDPURL, "attach", cfg.KeepTab)
		}
		// 1. Live localhost CDP endpoint (already-forwarded native Chrome or user Chrome).
		if inst, err := attachCDP(ctx, fmt.Sprintf("http://127.0.0.1:%d", cfg.ADBPort), "attach", cfg.KeepTab); err == nil {
			return inst, nil
		}
		// 2. Online Android device over ADB -> forward native Chrome DevTools socket (zero install!).
		if serials, err := doctor.ListADBDevices(ctx); err == nil && len(serials) > 0 {
			serial := cfg.ADBSerial
			if serial == "" {
				serial = serials[0]
			}
			if inst, err := attachADB(ctx, serial, cfg.ADBPort, cfg.KeepTab); err == nil {
				return inst, nil
			}
		}
		// 3. Valid local non-stub browser binary (Termux native Chromium or headless-shell).
		if inst, err := launchSystem(ctx, cfg, pm); err == nil {
			return inst, nil
		}
		return nil, fmt.Errorf("%w\n\n%s", ErrEngineMissing, missingEngineGuide())

	default:
		return nil, fmt.Errorf("unknown engine mode %q (use auto|attach|adb|system)", cfg.Engine)
	}
}

func attachCDP(ctx context.Context, rawTarget, kind string, keepTab bool) (*Instance, error) {
	if strings.HasPrefix(rawTarget, "ws://") || strings.HasPrefix(rawTarget, "wss://") {
		return &Instance{
			Kind:           kind,
			BrowserVersion: "remote-ws",
			WSURL:          rawTarget,
			Attached:       true,
			KeepTab:        true,
		}, nil
	}
	base := strings.TrimRight(rawTarget, "/")
	if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
		base = "http://" + base
	}
	ver, err := cdp.FetchVersion(ctx, base)
	if err != nil {
		return nil, fmt.Errorf("attach %s failed: %w", base, err)
	}
	var target *cdp.TargetInfo
	// Create an isolated tab for KinoTab unless user prefers reusing existing page.
	if keepTab {
		if list, err := cdp.ListTargets(ctx, base); err == nil {
			for i := range list {
				if list[i].Type == "page" && list[i].WebSocketDebuggerURL != "" {
					target = &list[i]
					break
				}
			}
		}
	}
	if target == nil {
		created, err := cdp.CreateTarget(ctx, base, "about:blank")
		if err != nil {
			// Fallback to existing page target if browser rejects /json/new (some WebViews).
			list, lerr := cdp.ListTargets(ctx, base)
			if lerr != nil {
				return nil, fmt.Errorf("open tab failed: %w", err)
			}
			for i := range list {
				if list[i].Type == "page" && list[i].WebSocketDebuggerURL != "" {
					target = &list[i]
					keepTab = true
					break
				}
			}
			if target == nil {
				return nil, fmt.Errorf("no inspectable page target available on %s", base)
			}
		} else {
			target = created
		}
	}
	wsURL := target.WebSocketDebuggerURL
	if wsURL == "" {
		wsURL = ver.WebSocketDebuggerURL
	}
	return &Instance{
		Kind:           kind,
		BrowserVersion: ver.Browser,
		HTTPBase:       base,
		WSURL:          wsURL,
		TargetID:       target.ID,
		Attached:       true,
		KeepTab:        keepTab,
	}, nil
}

func attachADB(ctx context.Context, serial string, port int, keepTab bool) (*Instance, error) {
	if port <= 0 {
		port = 9222
	}
	serials, err := doctor.ListADBDevices(ctx)
	if err != nil {
		return nil, fmt.Errorf("adb unavailable: %w", err)
	}
	if len(serials) == 0 {
		return nil, fmt.Errorf("no online ADB devices (enable Wireless Debugging and run `adb connect <ip:port>`)")
	}
	if serial == "" {
		serial = serials[0]
	}
	args := []string{"-s", serial, "forward", fmt.Sprintf("tcp:%d", port), "localabstract:chrome_devtools_remote"}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(cctx, "adb", args...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("adb forward failed: %s (%w)", strings.TrimSpace(string(out)), err)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	inst, err := attachCDP(ctx, base, "adb-chrome", keepTab)
	if err != nil {
		// Remove forward rule if Chrome wasn't open/exposing devtools.
		_ = exec.Command("adb", "-s", serial, "forward", "--remove", fmt.Sprintf("tcp:%d", port)).Run()
		return nil, fmt.Errorf("forwarded port %d but Chrome DevTools did not respond (is Chrome open?): %w", port, err)
	}
	inst.adbForwardPort = port
	inst.adbSerial = serial
	return inst, nil
}

func launchSystem(ctx context.Context, cfg config.Config, pm *privacy.Manager) (*Instance, error) {
	bin, err := doctor.FindUsableBrowser(cfg.BrowserPath)
	if err != nil {
		return nil, err
	}
	sessionID := privacy.NewSessionID()
	profileDir, err := pm.CreateEphemeralProfile(sessionID)
	if err != nil {
		return nil, err
	}
	flags := privacy.LeanChromiumFlags(profileDir, cfg.MaxOldSpaceMB, cfg.Viewport.Width, cfg.Viewport.Height)
	cmd := exec.Command(bin, flags...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_, _ = pm.CleanupSession(sessionID)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_, _ = pm.CleanupSession(sessionID)
		return nil, fmt.Errorf("launch %s: %w", bin, err)
	}
	_ = pm.RegisterBrowserPID(sessionID, cmd.Process.Pid)

	wsCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			line := sc.Text()
			if idx := strings.Index(line, "DevTools listening on "); idx != -1 {
				wsURL := strings.TrimSpace(line[idx+len("DevTools listening on "):])
				select {
				case wsCh <- wsURL:
				default:
				}
			}
		}
	}()

	waitCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	var browserWS string
	select {
	case browserWS = <-wsCh:
	case <-waitCtx.Done():
		_ = killProcessGroup(cmd)
		_, _ = pm.CleanupSession(sessionID)
		return nil, fmt.Errorf("browser launched but did not expose DevTools within 12s")
	}

	httpBase := deriveHTTPBase(browserWS)
	inst, err := attachCDP(ctx, httpBase, "system", false)
	if err != nil {
		_ = killProcessGroup(cmd)
		_, _ = pm.CleanupSession(sessionID)
		return nil, err
	}
	inst.Attached = false
	inst.KeepTab = false
	inst.SessionID = sessionID
	inst.ProfileDir = profileDir
	inst.cmd = cmd
	inst.privacyMgr = pm
	return inst, nil
}

// Close closes the temporary tab (unless KeepTab), terminates any managed browser process,
// removes any ADB forward created by KinoTab, and wipes ephemeral profile data.
func (i *Instance) Close(ctx context.Context) error {
	if i.closed {
		return nil
	}
	i.closed = true

	if i.Attached && !i.KeepTab && i.TargetID != "" && i.HTTPBase != "" {
		_ = cdp.CloseTarget(ctx, i.HTTPBase, i.TargetID)
	}
	if i.cmd != nil {
		_ = killProcessGroup(i.cmd)
	}
	if i.adbForwardPort > 0 && i.adbSerial != "" {
		_ = exec.Command("adb", "-s", i.adbSerial, "forward", "--remove", fmt.Sprintf("tcp:%d", i.adbForwardPort)).Run()
	}
	if i.SessionID != "" && i.privacyMgr != nil {
		_, _ = i.privacyMgr.CleanupSession(i.SessionID)
	}
	return nil
}

func killProcessGroup(cmd *exec.Cmd) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err == nil {
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
	} else {
		_ = cmd.Process.Signal(syscall.SIGTERM)
	}
	done := make(chan struct{})
	go func() {
		_, _ = cmd.Process.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-time.After(2 * time.Second):
		if pgid > 0 {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		} else {
			_ = cmd.Process.Kill()
		}
		<-done
		return nil
	}
}

func deriveHTTPBase(wsURL string) string {
	rest := strings.TrimPrefix(strings.TrimPrefix(wsURL, "ws://"), "wss://")
	if slash := strings.IndexByte(rest, '/'); slash != -1 {
		rest = rest[:slash]
	}
	return "http://" + rest
}

func missingEngineGuide() string {
	return strings.Join([]string{
		"KinoTab needs either your native Chrome (0 MB install) or a local Chromium binary:",
		"  • Native Android Chrome (recommended, zero install):",
		"      1. Android Settings -> Developer options -> Wireless debugging -> Pair device",
		"      2. adb pair <ip>:<pair_port> && adb connect <ip>:<port>",
		"      3. kinotab --engine adb open http://localhost:3000",
		"  • Or Desktop / Remote Chrome:",
		"      chrome --remote-debugging-port=9222",
		"      kinotab --engine attach open http://localhost:3000",
		"  • Or Termux native Chromium:",
		"      pkg install x11-repo && pkg install chromium",
		"Run `kinotab doctor` for full environment diagnostics.",
	}, "\n")
}
