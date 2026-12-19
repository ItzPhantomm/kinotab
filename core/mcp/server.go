package mcp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kinotab/kinotab/core/browser"
	"github.com/kinotab/kinotab/core/capture"
	"github.com/kinotab/kinotab/core/config"
)

type jsonRPCReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type jsonRPCResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *jsonRPCErr     `json:"error,omitempty"`
}

type jsonRPCErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type toolDef struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Serve runs a stdio JSON-RPC 2.0 MCP server backed by a lazy Browser session.
func Serve(cfg config.Config, r io.Reader, w io.Writer) error {
	var sess *browser.Session
	defer func() {
		if sess != nil {
			_ = sess.Close(context.Background())
		}
	}()
	ensure := func(ctx context.Context) (*browser.Session, error) {
		if sess != nil {
			return sess, nil
		}
		s, err := browser.Open(ctx, cfg)
		if err != nil {
			return nil, err
		}
		sess = s
		return sess, nil
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 16*1024*1024)
	enc := json.NewEncoder(w)

	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var req jsonRPCReq
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			_ = enc.Encode(jsonRPCResp{JSONRPC: "2.0", Error: &jsonRPCErr{Code: -32700, Message: "parse error"}})
			continue
		}
		// Notifications carry no id and expect no reply.
		if len(req.ID) == 0 || string(req.ID) == "null" {
			continue
		}
		switch req.Method {
		case "initialize":
			_ = enc.Encode(jsonRPCResp{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"protocolVersion": "2024-11-05",
					"serverInfo": map[string]string{
						"name":    config.Binary,
						"version": config.Version,
					},
					"capabilities": map[string]any{
						"tools": map[string]any{},
					},
				},
			})

		case "tools/list":
			_ = enc.Encode(jsonRPCResp{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result:  map[string]any{"tools": toolCatalog()},
			})

		case "tools/call":
			var call struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			if err := json.Unmarshal(req.Params, &call); err != nil {
				_ = enc.Encode(jsonRPCResp{JSONRPC: "2.0", ID: req.ID, Error: &jsonRPCErr{Code: -32602, Message: "invalid params"}})
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
			content, isErr := dispatchTool(ctx, cfg, ensure, &sess, call.Name, call.Arguments)
			cancel()
			_ = enc.Encode(jsonRPCResp{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"content": content,
					"isError": isErr,
				},
			})

		case "ping":
			_ = enc.Encode(jsonRPCResp{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})

		default:
			_ = enc.Encode(jsonRPCResp{
				JSONRPC: "2.0",
				ID:      req.ID,
				Error:   &jsonRPCErr{Code: -32601, Message: "method not found: " + req.Method},
			})
		}
	}
	return sc.Err()
}

func dispatchTool(
	ctx context.Context,
	cfg config.Config,
	ensure func(context.Context) (*browser.Session, error),
	sessPtr **browser.Session,
	name string,
	rawArgs json.RawMessage,
) ([]map[string]any, bool) {
	switch name {
	case "browser_open":
		var a struct {
			URL      string `json:"url"`
			Viewport string `json:"viewport"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		s, err := ensure(ctx)
		if err != nil {
			return errContent(err), true
		}
		if a.Viewport != "" {
			if vp, err := config.ParseViewport(a.Viewport); err == nil {
				_ = s.SetViewport(ctx, vp)
			}
		}
		snap, err := s.Navigate(ctx, a.URL)
		if err != nil {
			return errContent(err), true
		}
		return jsonContent(snap), false

	case "browser_snapshot":
		s, err := ensure(ctx)
		if err != nil {
			return errContent(err), true
		}
		snap, err := s.Snapshot(ctx)
		if err != nil {
			return errContent(err), true
		}
		return jsonContent(snap), false

	case "browser_action":
		var a struct {
			Action string `json:"action"`
			Target string `json:"target"`
			Text   string `json:"text"`
			Key    string `json:"key"`
			PX     int    `json:"px"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		s, err := ensure(ctx)
		if err != nil {
			return errContent(err), true
		}
		switch strings.ToLower(a.Action) {
		case "click":
			sel, err := s.Click(ctx, a.Target)
			if err != nil {
				return errContent(err), true
			}
			return jsonContent(map[string]string{"clicked": sel}), false
		case "type", "fill":
			if err := s.Type(ctx, a.Target, a.Text, a.Action == "fill"); err != nil {
				return errContent(err), true
			}
			return jsonContent(map[string]any{"typed": true, "target": a.Target}), false
		case "hover":
			if err := s.Hover(ctx, a.Target); err != nil {
				return errContent(err), true
			}
			return jsonContent(map[string]any{"hovered": a.Target}), false
		case "press":
			if err := s.Press(ctx, a.Key); err != nil {
				return errContent(err), true
			}
			return jsonContent(map[string]any{"pressed": a.Key}), false
		case "scroll":
			if err := s.Scroll(ctx, a.Target, a.PX); err != nil {
				return errContent(err), true
			}
			return jsonContent(map[string]any{"scrolled": true}), false
		case "wait":
			if err := s.Wait(ctx, a.Target); err != nil {
				return errContent(err), true
			}
			return jsonContent(map[string]any{"waited": true}), false
		case "eval":
			val, err := s.Eval(ctx, a.Text)
			if err != nil {
				return errContent(err), true
			}
			return textContent(string(val)), false
		case "reload":
			snap, err := s.Reload(ctx)
			if err != nil {
				return errContent(err), true
			}
			return jsonContent(snap), false
		case "back":
			snap, err := s.Back(ctx)
			if err != nil {
				return errContent(err), true
			}
			return jsonContent(snap), false
		default:
			return errContent(fmt.Errorf("unknown action %q", a.Action)), true
		}

	case "browser_screenshot":
		var a struct {
			FullPage  bool   `json:"full_page"`
			Annotate  bool   `json:"annotate"`
			Watermark string `json:"watermark"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		s, err := ensure(ctx)
		if err != nil {
			return errContent(err), true
		}
		wm := cfg.Watermark
		if a.Watermark != "" {
			if parsed, err := config.ParseWatermark(a.Watermark); err == nil {
				wm = parsed
			}
		}
		res, err := s.Screenshot(ctx, browser.ScreenshotOptions{
			FullPage:  a.FullPage,
			Annotate:  a.Annotate,
			Watermark: wm,
		})
		if err != nil {
			return errContent(err), true
		}
		return []map[string]any{
			{"type": "image", "data": base64.StdEncoding.EncodeToString(res.PNG), "mimeType": "image/png"},
			{"type": "text", "text": fmt.Sprintf("Captured %dx%d PNG (%d bytes, watermark=%t, annotated=%t)", res.Width, res.Height, res.Bytes, res.Watermarked, res.Annotated)},
		}, false

	case "browser_burst":
		var a struct {
			FPS        int    `json:"fps"`
			DurationMS int    `json:"duration_ms"`
			Mode       string `json:"mode"`
			Format     string `json:"format"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		if a.FPS <= 0 {
			a.FPS = 14
		}
		if a.DurationMS <= 0 {
			a.DurationMS = 1000
		}
		s, err := ensure(ctx)
		if err != nil {
			return errContent(err), true
		}
		man, err := s.Burst(ctx, capture.BurstOptions{
			TargetFPS:  a.FPS,
			Duration:   time.Duration(a.DurationMS) * time.Millisecond,
			Mode:       a.Mode,
			BuildSheet: true,
			ExportFmt:  a.Format,
		})
		if err != nil {
			return errContent(err), true
		}
		b, _ := json.Marshal(man)
		out := []map[string]any{{"type": "text", "text": string(b)}}
		if man.FilmstripPath != "" {
			if pngBytes, err := os.ReadFile(man.FilmstripPath); err == nil {
				out = append([]map[string]any{
					{"type": "image", "data": base64.StdEncoding.EncodeToString(pngBytes), "mimeType": "image/png"},
				}, out...)
			}
		}
		return out, false

	case "browser_audit":
		s, err := ensure(ctx)
		if err != nil {
			return errContent(err), true
		}
		rep, err := s.Audit(ctx)
		if err != nil {
			return errContent(err), true
		}
		return jsonContent(rep), false

	case "browser_diff":
		var a struct {
			Before    string `json:"before_path"`
			After     string `json:"after_path"`
			OutPath   string `json:"out_path"`
			Threshold int    `json:"threshold"`
		}
		_ = json.Unmarshal(rawArgs, &a)
		b1, err := os.ReadFile(a.Before)
		if err != nil {
			return errContent(err), true
		}
		b2, err := os.ReadFile(a.After)
		if err != nil {
			return errContent(err), true
		}
		img1, err := capture.DecodeImage(b1)
		if err != nil {
			return errContent(err), true
		}
		img2, err := capture.DecodeImage(b2)
		if err != nil {
			return errContent(err), true
		}
		diffRes, err := capture.DiffImages(img1, img2, a.Threshold)
		if err != nil {
			return errContent(err), true
		}
		if a.OutPath != "" {
			_ = os.MkdirAll(filepath.Dir(a.OutPath), 0o700)
			if outBytes, err := capture.EncodePNG(diffRes.DiffImage); err == nil {
				_ = os.WriteFile(a.OutPath, outBytes, 0o600)
			}
		}
		return jsonContent(diffRes), false

	case "browser_close":
		if *sessPtr != nil {
			_ = (*sessPtr).Close(ctx)
			*sessPtr = nil
		}
		return textContent(`{"closed":true}`), false

	default:
		return errContent(fmt.Errorf("unknown tool %q", name)), true
	}
}

func toolCatalog() []toolDef {
	return []toolDef{
		{
			Name:        "browser_open",
			Description: "Open a URL (localhost, LAN, or web) and return compact @e1..@eN interactive refs. Stops cleanly on CAPTCHA gates.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"url":      map[string]any{"type": "string"},
					"viewport": map[string]any{"type": "string", "description": "phone-sm|phone|phone-lg|tablet|desktop|WxH[@dpr]"},
				},
				"required": []string{"url"},
			},
		},
		{
			Name:        "browser_snapshot",
			Description: "Return compact interactive @eN element refs and visible text preview.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "browser_action",
			Description: "Interact with the page: click, type, fill, hover, press, scroll, wait, eval, reload, back.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"action": map[string]any{"type": "string", "enum": []string{"click", "type", "fill", "hover", "press", "scroll", "wait", "eval", "reload", "back"}},
					"target": map[string]any{"type": "string", "description": "@eN ref, CSS selector, scroll direction, or wait spec"},
					"text":   map[string]any{"type": "string", "description": "Text to type or JS expression for eval"},
					"key":    map[string]any{"type": "string"},
					"px":     map[string]any{"type": "integer"},
				},
				"required": []string{"action"},
			},
		},
		{
			Name:        "browser_screenshot",
			Description: "Capture rendered pixels as PNG with optional @eN annotations and subtle adaptive corner watermark.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"full_page": map[string]any{"type": "boolean"},
					"annotate":  map[string]any{"type": "boolean"},
					"watermark": map[string]any{"type": "string", "description": "br|bl|tr|tl|off"},
				},
			},
		},
		{
			Name:        "browser_burst",
			Description: "Capture live motion frames (default 14fps) into one contact-sheet filmstrip PNG with honest achieved_fps metrics.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"fps":         map[string]any{"type": "integer", "default": 14},
					"duration_ms": map[string]any{"type": "integer", "default": 1000},
					"mode":        map[string]any{"type": "string", "enum": []string{"paced", "events"}},
					"format":      map[string]any{"type": "string", "enum": []string{"", "webp", "gif", "mp4"}},
				},
			},
		},
		{
			Name:        "browser_audit",
			Description: "Audit console errors, failed network requests, horizontal overflow, broken images, and small mobile tap targets.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
		{
			Name:        "browser_diff",
			Description: "Pixel-diff two raw screenshots and report changed percentage and bounding box.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"before_path": map[string]any{"type": "string"},
					"after_path":  map[string]any{"type": "string"},
					"out_path":    map[string]any{"type": "string"},
					"threshold":   map[string]any{"type": "integer"},
				},
				"required": []string{"before_path", "after_path"},
			},
		},
		{
			Name:        "browser_close",
			Description: "Close the session and wipe ephemeral profile data.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
		},
	}
}

// GenerateClientConfig returns ready-to-paste MCP config JSON for common AI harnesses.
func GenerateClientConfig(target string) string {
	exe := config.Binary
	if p, err := os.Executable(); err == nil && p != "" {
		exe = p
	}
	payload := map[string]any{
		"mcpServers": map[string]any{
			config.Binary: map[string]any{
				"command": exe,
				"args":    []string{"mcp"},
			},
		},
	}
	if strings.EqualFold(target, "codex") {
		return fmt.Sprintf("[mcp_servers.%s]\ncommand = %q\nargs = [\"mcp\"]\n", config.Binary, exe)
	}
	b, _ := json.MarshalIndent(payload, "", "  ")
	return string(b) + "\n"
}

func jsonContent(v any) []map[string]any {
	b, _ := json.MarshalIndent(v, "", "  ")
	return textContent(string(b))
}

func textContent(s string) []map[string]any {
	return []map[string]any{{"type": "text", "text": s}}
}

func errContent(err error) []map[string]any {
	return textContent(err.Error())
}
