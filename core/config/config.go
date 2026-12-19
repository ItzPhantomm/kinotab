package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	AppName   = "KinoTab"
	Binary    = "kinotab"
	Tagline   = "The pocket-fast browser for AI agents — real pixels, 14fps motion bursts, zero bloat."
	UserAgent = "KinoTab/"
)

// Version is overridden at build time via -ldflags.
var Version = "0.1.0"

// Exit codes returned by the CLI for deterministic AI harness handling.
const (
	ExitOK                = 0
	ExitError             = 1
	ExitUsage             = 2
	ExitEngineMissing     = 3
	ExitChallengeDetected = 4
	ExitTimeout           = 5
)

// WatermarkPosition defines where the subtle post-compositor badge is drawn.
type WatermarkPosition string

const (
	WatermarkAuto        WatermarkPosition = "br"
	WatermarkTopLeft     WatermarkPosition = "tl"
	WatermarkTopRight    WatermarkPosition = "tr"
	WatermarkBottomLeft  WatermarkPosition = "bl"
	WatermarkBottomRight WatermarkPosition = "br"
	WatermarkOff         WatermarkPosition = "off"
)

// Viewport represents a browser viewport configuration.
type Viewport struct {
	Name   string  `json:"name"`
	Width  int     `json:"width"`
	Height int     `json:"height"`
	DPR    float64 `json:"dpr"`
	Mobile bool    `json:"mobile"`
}

// ViewportPresets defines standard device profiles for responsive UI debugging.
var ViewportPresets = map[string]Viewport{
	"phone-sm":   {Name: "phone-sm", Width: 360, Height: 740, DPR: 2, Mobile: true},
	"phone":      {Name: "phone", Width: 390, Height: 844, DPR: 2, Mobile: true},
	"phone-lg":   {Name: "phone-lg", Width: 430, Height: 932, DPR: 2, Mobile: true},
	"foldable":   {Name: "foldable", Width: 768, Height: 880, DPR: 2, Mobile: true},
	"tablet":     {Name: "tablet", Width: 768, Height: 1024, DPR: 2, Mobile: true},
	"desktop":    {Name: "desktop", Width: 1280, Height: 800, DPR: 1, Mobile: false},
	"desktop-lg": {Name: "desktop-lg", Width: 1440, Height: 900, DPR: 1, Mobile: false},
}

// ParseViewport parses either a preset name ("phone") or "WxH" / "WxH@dpr".
func ParseViewport(spec string) (Viewport, error) {
	s := strings.ToLower(strings.TrimSpace(spec))
	if s == "" {
		return ViewportPresets["phone"], nil
	}
	if vp, ok := ViewportPresets[s]; ok {
		return vp, nil
	}
	dpr := 1.0
	if idx := strings.IndexByte(s, '@'); idx != -1 {
		parsed, err := strconv.ParseFloat(s[idx+1:], 64)
		if err != nil || parsed <= 0 || parsed > 4 {
			return Viewport{}, fmt.Errorf("invalid viewport DPR in %q (expected 0.5..4)", spec)
		}
		dpr = parsed
		s = s[:idx]
	}
	parts := strings.Split(s, "x")
	if len(parts) != 2 {
		return Viewport{}, fmt.Errorf("invalid viewport %q (use preset name or WxH[@dpr])", spec)
	}
	w, errW := strconv.Atoi(parts[0])
	h, errH := strconv.Atoi(parts[1])
	if errW != nil || errH != nil || w < 120 || h < 120 || w > 4096 || h > 4096 {
		return Viewport{}, fmt.Errorf("viewport dimensions out of range in %q (120..4096)", spec)
	}
	return Viewport{
		Name:   fmt.Sprintf("%dx%d", w, h),
		Width:  w,
		Height: h,
		DPR:    dpr,
		Mobile: w <= 820,
	}, nil
}

// ParseWatermark parses watermark placement flags.
func ParseWatermark(spec string) (WatermarkPosition, error) {
	switch strings.ToLower(strings.TrimSpace(spec)) {
	case "", "auto", "br", "bottom-right":
		return WatermarkBottomRight, nil
	case "bl", "bottom-left":
		return WatermarkBottomLeft, nil
	case "tr", "top-right":
		return WatermarkTopRight, nil
	case "tl", "top-left":
		return WatermarkTopLeft, nil
	case "off", "none", "false", "0":
		return WatermarkOff, nil
	default:
		return "", fmt.Errorf("invalid watermark position %q (use br|bl|tr|tl|off)", spec)
	}
}

// Config holds runtime settings shared across CLI, daemon, and MCP.
type Config struct {
	Engine          string            `json:"engine"`
	CDPURL          string            `json:"cdp_url"`
	BrowserPath     string            `json:"browser_path"`
	ADBSerial       string            `json:"adb_serial"`
	ADBPort         int               `json:"adb_port"`
	Viewport        Viewport          `json:"viewport"`
	Watermark       WatermarkPosition `json:"watermark"`
	Ephemeral       bool              `json:"ephemeral"`
	AllowFile       bool              `json:"allow_file"`
	KeepTab         bool              `json:"keep_tab"`
	IdleTimeout     time.Duration     `json:"idle_timeout"`
	ActionTimeout   time.Duration     `json:"action_timeout"`
	MaxCacheBytes   int64             `json:"max_cache_bytes"`
	MaxOldSpaceMB   int               `json:"max_old_space_mb"`
	DataDir         string            `json:"data_dir"`
	RuntimeDir      string            `json:"runtime_dir"`
	DefaultBurstFPS int               `json:"default_burst_fps"`
	MaxBurstFrames  int               `json:"max_burst_frames"`
	MaxBurstBytes   int64             `json:"max_burst_bytes"`
}

// DefaultConfig returns privacy-first, phone-friendly defaults.
func DefaultConfig() Config {
	dataDir := resolveCacheDir()
	runtimeDir := resolveRuntimeDir(dataDir)
	return Config{
		Engine:          envOr("KINOTAB_ENGINE", "auto"),
		CDPURL:          os.Getenv("KINOTAB_CDP_URL"),
		BrowserPath:     os.Getenv("KINOTAB_BROWSER"),
		ADBSerial:       os.Getenv("ANDROID_SERIAL"),
		ADBPort:         9222,
		Viewport:        ViewportPresets["phone"],
		Watermark:       WatermarkBottomRight,
		Ephemeral:       true,
		AllowFile:       false,
		KeepTab:         false,
		IdleTimeout:     120 * time.Second,
		ActionTimeout:   25 * time.Second,
		MaxCacheBytes:   150 * 1024 * 1024,
		MaxOldSpaceMB:   256,
		DataDir:         dataDir,
		RuntimeDir:      runtimeDir,
		DefaultBurstFPS: 14,
		MaxBurstFrames:  120,
		MaxBurstBytes:   64 * 1024 * 1024,
	}
}

func resolveCacheDir() string {
	if custom := strings.TrimSpace(os.Getenv("KINOTAB_HOME")); custom != "" {
		return custom
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		return filepath.Join(xdg, Binary)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".cache", Binary)
	}
	return filepath.Join(os.TempDir(), Binary)
}

func resolveRuntimeDir(fallback string) string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); xdg != "" {
		return filepath.Join(xdg, Binary)
	}
	// Unix socket paths have a ~104-108 byte limit on Linux/Android,
	// so prefer short /tmp when fallback is long.
	short := filepath.Join(os.TempDir(), fmt.Sprintf("%s-%d", Binary, os.Getuid()))
	if len(short) < len(fallback) {
		return short
	}
	return fallback
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
