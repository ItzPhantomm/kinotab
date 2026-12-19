package doctor

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// BrowserCandidate represents a discovered browser binary or stub on disk.
type BrowserCandidate struct {
	Path    string `json:"path"`
	Kind    string `json:"kind"` // "native", "snap-stub", "shell"
	Version string `json:"version,omitempty"`
	Usable  bool   `json:"usable"`
	Note    string `json:"note,omitempty"`
}

// MediaTools records optional encoders available for animated burst export.
type MediaTools struct {
	FFmpeg   string `json:"ffmpeg,omitempty"`
	Img2WebP string `json:"img2webp,omitempty"`
	CWebP    string `json:"cwebp,omitempty"`
	Gif2WebP string `json:"gif2webp,omitempty"`
}

// Report summarizes host readiness for KinoTab.
type Report struct {
	OS            string             `json:"os"`
	Arch          string             `json:"arch"`
	Environment   string             `json:"environment"` // "termux", "proot-distro", "linux", "darwin"
	MemTotalMB    int64              `json:"mem_total_mb"`
	MemAvailMB    int64              `json:"mem_avail_mb"`
	DiskFreeMB    int64              `json:"disk_free_mb"`
	LiveCDP       bool               `json:"live_cdp"`
	LiveCDPURL    string             `json:"live_cdp_url,omitempty"`
	LiveBrowser   string             `json:"live_browser,omitempty"`
	ADBPath       string             `json:"adb_path,omitempty"`
	ADBDevices    []string           `json:"adb_devices,omitempty"`
	Candidates    []BrowserCandidate `json:"candidates"`
	UsableBrowser string             `json:"usable_browser,omitempty"`
	Media         MediaTools         `json:"media"`
	Ready         bool               `json:"ready"`
	Hints         []string           `json:"hints,omitempty"`
}

var defaultBrowserPaths = []string{
	"/data/data/com.termux/files/usr/bin/chromium-browser",
	"/data/data/com.termux/files/usr/bin/chromium",
	"chrome-headless-shell",
	"chromium",
	"chromium-browser",
	"google-chrome",
	"google-chrome-stable",
	"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
	"/Applications/Chromium.app/Contents/MacOS/Chromium",
}

// Probe inspects the local environment without modifying system state.
func Probe(ctx context.Context, cdpURL string, dataDir string) Report {
	rep := Report{
		OS:          runtime.GOOS,
		Arch:        runtime.GOARCH,
		Environment: DetectEnvironment(),
	}
	rep.MemTotalMB, rep.MemAvailMB = readMemInfoMB()
	rep.DiskFreeMB = freeDiskMB(dataDir)
	rep.Media = MediaTools{
		FFmpeg:   lookPath("ffmpeg"),
		Img2WebP: lookPath("img2webp"),
		CWebP:    lookPath("cwebp"),
		Gif2WebP: lookPath("gif2webp"),
	}
	rep.ADBPath = lookPath("adb")

	// Check live CDP endpoint first.
	checkURL := cdpURL
	if checkURL == "" {
		checkURL = "http://127.0.0.1:9222"
	}
	if browser, ok := probeCDP(ctx, checkURL); ok {
		rep.LiveCDP = true
		rep.LiveCDPURL = checkURL
		rep.LiveBrowser = browser
	}

	// Probe browser candidates and skip snap wrapper stubs.
	seen := make(map[string]bool)
	for _, p := range defaultBrowserPaths {
		resolved := p
		if !filepath.IsAbs(p) {
			found := lookPath(p)
			if found == "" {
				continue
			}
			resolved = found
		} else {
			if _, err := os.Stat(resolved); err != nil {
				continue
			}
		}
		if seen[resolved] {
			continue
		}
		seen[resolved] = true
		cand := inspectCandidate(resolved)
		rep.Candidates = append(rep.Candidates, cand)
		if cand.Usable && rep.UsableBrowser == "" {
			rep.UsableBrowser = cand.Path
		}
	}

	rep.Ready = rep.LiveCDP || rep.UsableBrowser != ""
	rep.Hints = buildHints(rep)
	return rep
}

// DetectEnvironment identifies Termux, PRoot-Distro, Linux, or macOS.
func DetectEnvironment() string {
	if runtime.GOOS == "darwin" {
		return "darwin"
	}
	if runtime.GOOS == "android" || os.Getenv("TERMUX_VERSION") != "" {
		return "termux"
	}
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		if strings.Contains(strings.ToLower(string(b)), "proot") {
			return "proot-distro"
		}
	}
	if _, err := os.Stat("/data/data/com.termux"); err == nil {
		return "proot-distro"
	}
	return runtime.GOOS
}

// IsSnapStub detects Ubuntu's unusable /usr/bin/chromium-browser snap wrapper script.
func IsSnapStub(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 2048)
	n, _ := f.Read(buf)
	if n == 0 {
		return false
	}
	sample := buf[:n]
	// Real native binaries start with ELF/Mach-O magic bytes.
	if bytes.HasPrefix(sample, []byte{0x7f, 'E', 'L', 'F'}) ||
		bytes.HasPrefix(sample, []byte{0xcf, 0xfa, 0xed, 0xfe}) ||
		bytes.HasPrefix(sample, []byte{0xfe, 0xed, 0xfa, 0xcf}) {
		return false
	}
	lower := strings.ToLower(string(sample))
	return strings.Contains(lower, "requires the chromium snap") ||
		strings.Contains(lower, "/snap/bin/chromium") ||
		strings.Contains(lower, "snap install chromium")
}

// FindUsableBrowser returns the first working non-stub browser executable on the machine.
func FindUsableBrowser(override string) (string, error) {
	if override != "" {
		if _, err := os.Stat(override); err != nil {
			return "", fmt.Errorf("configured browser %q not found: %w", override, err)
		}
		if IsSnapStub(override) {
			return "", fmt.Errorf("%q is an unusable Ubuntu snap stub, not a real browser binary", override)
		}
		return override, nil
	}
	for _, p := range defaultBrowserPaths {
		resolved := p
		if !filepath.IsAbs(p) {
			found := lookPath(p)
			if found == "" {
				continue
			}
			resolved = found
		} else if _, err := os.Stat(resolved); err != nil {
			continue
		}
		if !IsSnapStub(resolved) {
			return resolved, nil
		}
	}
	return "", fmt.Errorf("no usable local Chromium binary found")
}

// ListADBDevices runs `adb devices` (if adb exists) and returns online serials.
func ListADBDevices(ctx context.Context) ([]string, error) {
	adb := lookPath("adb")
	if adb == "" {
		return nil, fmt.Errorf("adb not found")
	}
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out, err := exec.CommandContext(cctx, adb, "devices").Output()
	if err != nil {
		return nil, err
	}
	var serials []string
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "List of devices") || strings.HasPrefix(line, "*") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == "device" {
			serials = append(serials, fields[0])
		}
	}
	return serials, nil
}

func inspectCandidate(path string) BrowserCandidate {
	cand := BrowserCandidate{
		Path: path,
		Kind: "native",
	}
	if strings.Contains(filepath.Base(path), "headless-shell") {
		cand.Kind = "shell"
	}
	if IsSnapStub(path) {
		cand.Kind = "snap-stub"
		cand.Usable = false
		cand.Note = "Ubuntu snap wrapper stub — skipped automatically (cannot launch inside PRoot/Termux/containers)"
		return cand
	}
	cand.Usable = true
	return cand
}

func probeCDP(ctx context.Context, rawURL string) (string, bool) {
	base := strings.TrimRight(rawURL, "/")
	if strings.HasPrefix(base, "ws://") || strings.HasPrefix(base, "wss://") {
		return "websocket-cdp", true
	}
	cctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, base+"/json/version", nil)
	if err != nil {
		return "", false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	var payload struct {
		Browser string `json:"Browser"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return "", false
	}
	return payload.Browser, true
}

func buildHints(rep Report) []string {
	var hints []string
	if !rep.Ready {
		if rep.Environment == "termux" || rep.Environment == "proot-distro" {
			hints = append(hints,
				"Zero-install (native Android Chrome): enable Developer Options -> Wireless debugging, pair once via `adb pair <ip:port>` & `adb connect <ip:port>`, then run `kinotab --engine adb open http://localhost:3000` (or `adb forward tcp:9222 localabstract:chrome_devtools_remote`).",
				"Local headless option (Termux host): `pkg install x11-repo && pkg install chromium`.",
			)
		} else {
			hints = append(hints,
				"Start Chrome/Chromium with `--remote-debugging-port=9222` and run `kinotab --engine attach open <url>`, or install Chromium / chrome-headless-shell.",
			)
		}
	}
	if rep.MemAvailMB > 0 && rep.MemAvailMB < 700 {
		hints = append(hints, fmt.Sprintf("Low available RAM (%d MB): prefer `--engine adb` (zero extra RAM) or lower `--fps`.", rep.MemAvailMB))
	}
	if rep.Media.Img2WebP == "" && rep.Media.FFmpeg == "" {
		hints = append(hints, "Optional: install `ffmpeg` or `libwebp` (`img2webp`) to export animated WebP/GIF/MP4 bursts.")
	}
	return hints
}

func lookPath(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	// Termux host binaries are often accessible directly from PRoot-Distro.
	for _, dir := range []string{"/data/data/com.termux/files/usr/bin", "/usr/local/bin", "/usr/bin"} {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

func readMemInfoMB() (totalMB, availMB int64) {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0, 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		valKB, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalMB = valKB / 1024
		case "MemAvailable:":
			availMB = valKB / 1024
		}
	}
	return totalMB, availMB
}

func freeDiskMB(path string) int64 {
	target := path
	for {
		if _, err := os.Stat(target); err == nil {
			break
		}
		parent := filepath.Dir(target)
		if parent == target {
			target = "/"
			break
		}
		target = parent
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(target, &st); err != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize) / (1024 * 1024)
}
