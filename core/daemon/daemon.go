package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/kinotab/kinotab/core/browser"
	"github.com/kinotab/kinotab/core/capture"
	"github.com/kinotab/kinotab/core/config"
	"github.com/kinotab/kinotab/core/privacy"
)

// RPCRequest is a single command sent over the loopback Unix socket.
type RPCRequest struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

// RPCResponse carries the structured outcome or exit code back to the CLI.
type RPCResponse struct {
	OK       bool            `json:"ok"`
	Result   json.RawMessage `json:"result,omitempty"`
	Error    string          `json:"error,omitempty"`
	ExitCode int             `json:"exit_code,omitempty"`
}

// Serve runs the loopback Unix-socket daemon holding a single warm browser session.
// It shuts down automatically after cfg.IdleTimeout to protect phone RAM and battery.
func Serve(cfg config.Config) error {
	pm := privacy.NewManager(cfg.DataDir, cfg.RuntimeDir)
	if err := pm.EnsureDirs(); err != nil {
		return err
	}
	sockPath := pm.SocketPath()
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen unix %s: %w", sockPath, err)
	}
	_ = os.Chmod(sockPath, 0o600)
	pidPath := filepath.Join(cfg.RuntimeDir, "daemon.pid")
	_ = os.WriteFile(pidPath, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600)

	var (
		mu       sync.Mutex
		sess     *browser.Session
		lastUsed = time.Now()
		stopCh   = make(chan struct{})
		once     sync.Once
	)
	shutdown := func() {
		once.Do(func() {
			close(stopCh)
		})
	}
	touch := func() {
		mu.Lock()
		lastUsed = time.Now()
		mu.Unlock()
	}
	ensureSession := func(ctx context.Context, override config.Config) (*browser.Session, error) {
		mu.Lock()
		defer mu.Unlock()
		if sess != nil {
			lastUsed = time.Now()
			return sess, nil
		}
		opened, err := browser.Open(ctx, override)
		if err != nil {
			return nil, err
		}
		sess = opened
		lastUsed = time.Now()
		return sess, nil
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		touch()
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "pid": os.Getpid()})
	})
	mux.HandleFunc("/rpc", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		touch()
		var req RPCRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeRPC(w, RPCResponse{OK: false, Error: "invalid request JSON", ExitCode: config.ExitUsage})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
		defer cancel()

		switch req.Method {
		case "close", "shutdown":
			mu.Lock()
			s := sess
			sess = nil
			mu.Unlock()
			if s != nil {
				_ = s.Close(context.Background())
			}
			writeRPC(w, RPCResponse{OK: true, Result: json.RawMessage(`{"closed":true}`)})
			go func() {
				time.Sleep(80 * time.Millisecond)
				shutdown()
			}()
			return

		case "status":
			mu.Lock()
			s := sess
			mu.Unlock()
			if s == nil {
				writeRPC(w, RPCResponse{OK: true, Result: json.RawMessage(`{"active":false}`)})
				return
			}
			writeOK(w, s.Status())
			return

		case "open":
			var p struct {
				URL    string        `json:"url"`
				Config config.Config `json:"config"`
			}
			_ = json.Unmarshal(req.Params, &p)
			useCfg := cfg
			if p.Config.Engine != "" {
				useCfg = p.Config
			}
			s, err := ensureSession(ctx, useCfg)
			if err != nil {
				writeErr(w, err)
				return
			}
			if useCfg.Viewport.Width > 0 && useCfg.Viewport.Height > 0 {
				_ = s.SetViewport(ctx, useCfg.Viewport)
			}
			snap, err := s.Navigate(ctx, p.URL)
			if err != nil {
				writeErr(w, err)
				return
			}
			writeOK(w, snap)
			return

		case "reload", "back", "snapshot", "audit", "console", "network":
			s, err := ensureSession(ctx, cfg)
			if err != nil {
				writeErr(w, err)
				return
			}
			switch req.Method {
			case "reload":
				res, err := s.Reload(ctx)
				if err != nil {
					writeErr(w, err)
					return
				}
				writeOK(w, res)
			case "back":
				res, err := s.Back(ctx)
				if err != nil {
					writeErr(w, err)
					return
				}
				writeOK(w, res)
			case "snapshot":
				res, err := s.Snapshot(ctx)
				if err != nil {
					writeErr(w, err)
					return
				}
				writeOK(w, res)
			case "audit":
				res, err := s.Audit(ctx)
				if err != nil {
					writeErr(w, err)
					return
				}
				writeOK(w, res)
			case "console":
				writeOK(w, s.Console())
			case "network":
				writeOK(w, s.Network())
			}
			return

		case "snap":
			s, err := ensureSession(ctx, cfg)
			if err != nil {
				writeErr(w, err)
				return
			}
			var opts browser.ScreenshotOptions
			_ = json.Unmarshal(req.Params, &opts)
			res, err := s.Screenshot(ctx, opts)
			if err != nil {
				writeErr(w, err)
				return
			}
			writeOK(w, res)
			return

		case "burst":
			s, err := ensureSession(ctx, cfg)
			if err != nil {
				writeErr(w, err)
				return
			}
			var opts capture.BurstOptions
			_ = json.Unmarshal(req.Params, &opts)
			res, err := s.Burst(ctx, opts)
			if err != nil {
				writeErr(w, err)
				return
			}
			writeOK(w, res)
			return

		case "click":
			s, err := ensureSession(ctx, cfg)
			if err != nil {
				writeErr(w, err)
				return
			}
			var p struct {
				Target string `json:"target"`
			}
			_ = json.Unmarshal(req.Params, &p)
			sel, err := s.Click(ctx, p.Target)
			if err != nil {
				writeErr(w, err)
				return
			}
			writeOK(w, map[string]string{"clicked": sel})
			return

		case "type", "fill":
			s, err := ensureSession(ctx, cfg)
			if err != nil {
				writeErr(w, err)
				return
			}
			var p struct {
				Target string `json:"target"`
				Text   string `json:"text"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if err := s.Type(ctx, p.Target, p.Text, req.Method == "fill"); err != nil {
				writeErr(w, err)
				return
			}
			writeOK(w, map[string]any{"typed": true, "target": p.Target})
			return

		case "hover":
			s, err := ensureSession(ctx, cfg)
			if err != nil {
				writeErr(w, err)
				return
			}
			var p struct {
				Target string `json:"target"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if err := s.Hover(ctx, p.Target); err != nil {
				writeErr(w, err)
				return
			}
			writeOK(w, map[string]any{"hovered": p.Target})
			return

		case "press":
			s, err := ensureSession(ctx, cfg)
			if err != nil {
				writeErr(w, err)
				return
			}
			var p struct {
				Key string `json:"key"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if err := s.Press(ctx, p.Key); err != nil {
				writeErr(w, err)
				return
			}
			writeOK(w, map[string]any{"pressed": p.Key})
			return

		case "scroll":
			s, err := ensureSession(ctx, cfg)
			if err != nil {
				writeErr(w, err)
				return
			}
			var p struct {
				Target string `json:"target"`
				PX     int    `json:"px"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if err := s.Scroll(ctx, p.Target, p.PX); err != nil {
				writeErr(w, err)
				return
			}
			writeOK(w, map[string]any{"scrolled": true})
			return

		case "wait":
			s, err := ensureSession(ctx, cfg)
			if err != nil {
				writeErr(w, err)
				return
			}
			var p struct {
				Spec string `json:"spec"`
			}
			_ = json.Unmarshal(req.Params, &p)
			if err := s.Wait(ctx, p.Spec); err != nil {
				writeErr(w, err)
				return
			}
			writeOK(w, map[string]any{"waited": p.Spec})
			return

		case "eval":
			s, err := ensureSession(ctx, cfg)
			if err != nil {
				writeErr(w, err)
				return
			}
			var p struct {
				Expr string `json:"expr"`
			}
			_ = json.Unmarshal(req.Params, &p)
			val, err := s.Eval(ctx, p.Expr)
			if err != nil {
				writeErr(w, err)
				return
			}
			writeOK(w, json.RawMessage(val))
			return

		default:
			writeRPC(w, RPCResponse{OK: false, Error: "unknown daemon method: " + req.Method, ExitCode: config.ExitUsage})
		}
	})

	srv := &http.Server{Handler: mux}
	go func() {
		_ = srv.Serve(ln)
	}()

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	idle := cfg.IdleTimeout
	if idle <= 0 {
		idle = 120 * time.Second
	}
	checkTicker := time.NewTicker(5 * time.Second)
	defer checkTicker.Stop()

loop:
	for {
		select {
		case <-stopCh:
			break loop
		case <-sigCh:
			break loop
		case <-checkTicker.C:
			mu.Lock()
			expired := time.Since(lastUsed) >= idle
			mu.Unlock()
			if expired {
				break loop
			}
		}
	}

	_ = srv.Close()
	mu.Lock()
	s := sess
	sess = nil
	mu.Unlock()
	if s != nil {
		_ = s.Close(context.Background())
	}
	_ = os.Remove(sockPath)
	_ = os.Remove(pidPath)
	return nil
}

// Call sends an RPC command to the warm daemon, auto-starting it when needed.
func Call(ctx context.Context, cfg config.Config, method string, params any, autoStart bool) (RPCResponse, error) {
	pm := privacy.NewManager(cfg.DataDir, cfg.RuntimeDir)
	sockPath := pm.SocketPath()
	if !daemonHealthy(sockPath) {
		if !autoStart {
			return RPCResponse{OK: true, Result: json.RawMessage(`{"active":false}`)}, nil
		}
		if err := spawnDaemon(cfg, sockPath); err != nil {
			return RPCResponse{}, err
		}
	}

	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return RPCResponse{}, err
		}
		rawParams = b
	}
	body, err := json.Marshal(RPCRequest{Method: method, Params: rawParams})
	if err != nil {
		return RPCResponse{}, err
	}
	client := unixHTTPClient(sockPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://unix/rpc", bytes.NewReader(body))
	if err != nil {
		return RPCResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return RPCResponse{}, err
	}
	defer resp.Body.Close()
	var out RPCResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return RPCResponse{}, err
	}
	return out, nil
}

func spawnDaemon(cfg config.Config, sockPath string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{
		"__daemon",
		"--engine", cfg.Engine,
		"--adb-port", fmt.Sprintf("%d", cfg.ADBPort),
		"--viewport", fmt.Sprintf("%dx%d@%g", cfg.Viewport.Width, cfg.Viewport.Height, cfg.Viewport.DPR),
		"--watermark", string(cfg.Watermark),
		"--idle-timeout", cfg.IdleTimeout.String(),
	}
	if cfg.CDPURL != "" {
		args = append(args, "--cdp", cfg.CDPURL)
	}
	if cfg.BrowserPath != "" {
		args = append(args, "--browser", cfg.BrowserPath)
	}
	if cfg.ADBSerial != "" {
		args = append(args, "--adb-serial", cfg.ADBSerial)
	}
	if cfg.AllowFile {
		args = append(args, "--allow-file")
	}
	if cfg.KeepTab {
		args = append(args, "--keep-tab")
	}
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if daemonHealthy(sockPath) {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("daemon failed to become ready on %s", sockPath)
}

func daemonHealthy(sockPath string) bool {
	if _, err := os.Stat(sockPath); err != nil {
		return false
	}
	client := unixHTTPClient(sockPath)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "http://unix/health", nil)
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func unixHTTPClient(sockPath string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func writeOK(w http.ResponseWriter, v any) {
	b, _ := json.Marshal(v)
	writeRPC(w, RPCResponse{OK: true, Result: b})
}

func writeErr(w http.ResponseWriter, err error) {
	code := config.ExitError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		code = config.ExitTimeout
	case errors.Is(err, os.ErrNotExist):
		code = config.ExitError
	}
	if _, ok := browser.IsChallengeError(err); ok {
		code = config.ExitChallengeDetected
	}
	if isEngineMissing(err) {
		code = config.ExitEngineMissing
	}
	writeRPC(w, RPCResponse{OK: false, Error: err.Error(), ExitCode: code})
}

func isEngineMissing(err error) bool {
	return err != nil && bytes.Contains([]byte(err.Error()), []byte("no usable browser engine found"))
}

func writeRPC(w http.ResponseWriter, resp RPCResponse) {
	_ = json.NewEncoder(w).Encode(resp)
}
