package privacy

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// SessionRecord tracks an ephemeral browser profile and its owning PIDs
// so orphans left by Android OOM kills can be reaped safely on the next run.
type SessionRecord struct {
	SessionID  string    `json:"session_id"`
	OwnerPID   int       `json:"owner_pid"`
	BrowserPID int       `json:"browser_pid,omitempty"`
	ProfileDir string    `json:"profile_dir"`
	CreatedAt  time.Time `json:"created_at"`
}

// ReapReport summarizes cleaned orphan sessions.
type ReapReport struct {
	RemovedSessions int   `json:"removed_sessions"`
	KilledProcesses int   `json:"killed_processes"`
	FreedBytes      int64 `json:"freed_bytes"`
}

// CleanReport summarizes a manual or automatic cleanup pass.
type CleanReport struct {
	RemovedFiles    int   `json:"removed_files"`
	RemovedProfiles int   `json:"removed_profiles"`
	RemovedCaptures int   `json:"removed_captures"`
	RemovedSockets  int   `json:"removed_sockets"`
	FreedBytes      int64 `json:"freed_bytes"`
}

// Manager isolates ephemeral profiles, captures, and PID manifests.
type Manager struct {
	DataDir    string
	RuntimeDir string
}

// NewManager creates a privacy manager rooted in dataDir and runtimeDir.
func NewManager(dataDir, runtimeDir string) *Manager {
	return &Manager{
		DataDir:    filepath.Clean(dataDir),
		RuntimeDir: filepath.Clean(runtimeDir),
	}
}

func (m *Manager) sessionsDir() string { return filepath.Join(m.DataDir, "sessions") }
func (m *Manager) pidsDir() string     { return filepath.Join(m.DataDir, "pids") }
func (m *Manager) capturesDir() string { return filepath.Join(m.DataDir, "captures") }

// SocketPath returns the loopback Unix domain socket path for the daemon.
func (m *Manager) SocketPath() string { return filepath.Join(m.RuntimeDir, "daemon.sock") }

// EnsureDirs creates private (0700) workspace directories.
func (m *Manager) EnsureDirs() error {
	for _, d := range []string{m.DataDir, m.sessionsDir(), m.pidsDir(), m.capturesDir(), m.RuntimeDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("create dir %s: %w", d, err)
		}
		_ = os.Chmod(d, 0o700)
	}
	return nil
}

// CapturesDir returns the managed capture directory (ensuring it exists).
func (m *Manager) CapturesDir() (string, error) {
	if err := m.EnsureDirs(); err != nil {
		return "", err
	}
	return m.capturesDir(), nil
}

// NewSessionID returns a short cryptographically random identifier.
func NewSessionID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// CreateEphemeralProfile creates an isolated 0700 temp profile directory and manifest.
func (m *Manager) CreateEphemeralProfile(sessionID string) (string, error) {
	if err := m.EnsureDirs(); err != nil {
		return "", err
	}
	if !isSafeID(sessionID) {
		return "", fmt.Errorf("invalid session id %q", sessionID)
	}
	profileDir := filepath.Join(m.sessionsDir(), sessionID)
	if err := os.MkdirAll(profileDir, 0o700); err != nil {
		return "", fmt.Errorf("create profile dir: %w", err)
	}
	rec := SessionRecord{
		SessionID:  sessionID,
		OwnerPID:   os.Getpid(),
		ProfileDir: profileDir,
		CreatedAt:  time.Now().UTC(),
	}
	if err := m.writeRecord(rec); err != nil {
		_ = os.RemoveAll(profileDir)
		return "", err
	}
	return profileDir, nil
}

// RegisterBrowserPID records a launched browser child PID in the session manifest.
func (m *Manager) RegisterBrowserPID(sessionID string, browserPID int) error {
	if !isSafeID(sessionID) {
		return fmt.Errorf("invalid session id %q", sessionID)
	}
	rec, err := m.readRecord(sessionID)
	if err != nil {
		return err
	}
	rec.BrowserPID = browserPID
	return m.writeRecord(rec)
}

// CleanupSession deletes a session's ephemeral profile and PID manifest.
func (m *Manager) CleanupSession(sessionID string) (int64, error) {
	if !isSafeID(sessionID) {
		return 0, fmt.Errorf("invalid session id %q", sessionID)
	}
	var freed int64
	profileDir := filepath.Join(m.sessionsDir(), sessionID)
	if isWithin(m.sessionsDir(), profileDir) {
		bytes, _, _ := DirSize(profileDir)
		if err := os.RemoveAll(profileDir); err == nil {
			freed += bytes
		} else {
			return freed, err
		}
	}
	_ = os.Remove(filepath.Join(m.pidsDir(), sessionID+".json"))
	return freed, nil
}

// ReapOrphans deletes profile directories whose owner process died (e.g. Android OOM kill).
func (m *Manager) ReapOrphans() (ReapReport, error) {
	var report ReapReport
	entries, err := os.ReadDir(m.pidsDir())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return report, nil
		}
		return report, err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(m.pidsDir(), entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var rec SessionRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			_ = os.Remove(path)
			continue
		}
		if rec.OwnerPID > 0 && processAlive(rec.OwnerPID) {
			continue
		}
		// Only terminate recorded browser child PIDs that still exist.
		if rec.BrowserPID > 0 && processAlive(rec.BrowserPID) {
			if err := syscall.Kill(rec.BrowserPID, syscall.SIGTERM); err == nil {
				report.KilledProcesses++
			}
		}
		if rec.ProfileDir != "" && isWithin(m.sessionsDir(), rec.ProfileDir) {
			bytes, _, _ := DirSize(rec.ProfileDir)
			if err := os.RemoveAll(rec.ProfileDir); err == nil {
				report.FreedBytes += bytes
			}
		}
		_ = os.Remove(path)
		report.RemovedSessions++
	}
	// Remove any stray unindexed session directories.
	sessEntries, err := os.ReadDir(m.sessionsDir())
	if err == nil {
		for _, e := range sessEntries {
			manifest := filepath.Join(m.pidsDir(), e.Name()+".json")
			if _, err := os.Stat(manifest); errors.Is(err, os.ErrNotExist) {
				target := filepath.Join(m.sessionsDir(), e.Name())
				if isWithin(m.sessionsDir(), target) {
					bytes, _, _ := DirSize(target)
					if err := os.RemoveAll(target); err == nil {
						report.FreedBytes += bytes
						report.RemovedSessions++
					}
				}
			}
		}
	}
	return report, nil
}

// EnforceCaptureCap removes oldest files from captures/ until total size <= maxBytes.
func (m *Manager) EnforceCaptureCap(maxBytes int64) (int64, error) {
	if maxBytes <= 0 {
		return 0, nil
	}
	type fileInfo struct {
		path    string
		size    int64
		modTime time.Time
	}
	var files []fileInfo
	var total int64
	err := filepath.WalkDir(m.capturesDir(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		total += info.Size()
		files = append(files, fileInfo{path: p, size: info.Size(), modTime: info.ModTime()})
		return nil
	})
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	if total <= maxBytes {
		return 0, nil
	}
	sort.Slice(files, func(i, j int) bool {
		return files[i].modTime.Before(files[j].modTime)
	})
	var freed int64
	for _, f := range files {
		if total <= maxBytes {
			break
		}
		if err := os.Remove(f.path); err == nil {
			total -= f.size
			freed += f.size
		}
	}
	return freed, nil
}

// CleanAll wipes dead session profiles, stale sockets, and optionally captured media.
func (m *Manager) CleanAll(includeCaptures bool) (CleanReport, error) {
	var rep CleanReport
	reap, _ := m.ReapOrphans()
	rep.RemovedProfiles += reap.RemovedSessions
	rep.FreedBytes += reap.FreedBytes

	// Remove remaining inactive profiles if called explicitly for full clean.
	if entries, err := os.ReadDir(m.sessionsDir()); err == nil {
		for _, e := range entries {
			target := filepath.Join(m.sessionsDir(), e.Name())
			if !isWithin(m.sessionsDir(), target) {
				continue
			}
			bytes, count, _ := DirSize(target)
			if err := os.RemoveAll(target); err == nil {
				rep.FreedBytes += bytes
				rep.RemovedFiles += count
				rep.RemovedProfiles++
			}
		}
	}
	if entries, err := os.ReadDir(m.pidsDir()); err == nil {
		for _, e := range entries {
			_ = os.Remove(filepath.Join(m.pidsDir(), e.Name()))
		}
	}
	if includeCaptures {
		if bytes, count, err := DirSize(m.capturesDir()); err == nil && (bytes > 0 || count > 0) {
			if err := os.RemoveAll(m.capturesDir()); err == nil {
				rep.FreedBytes += bytes
				rep.RemovedFiles += count
				rep.RemovedCaptures += count
			}
		}
	}
	sock := m.SocketPath()
	if _, err := os.Stat(sock); err == nil {
		if err := os.Remove(sock); err == nil {
			rep.RemovedSockets++
		}
	}
	_ = os.Remove(filepath.Join(m.RuntimeDir, "daemon.pid"))
	return rep, nil
}

// LeanChromiumFlags returns privacy-first, minimal-cache, phone-safe Chromium flags.
func LeanChromiumFlags(profileDir string, maxOldSpaceMB int, width, height int) []string {
	if maxOldSpaceMB < 64 {
		maxOldSpaceMB = 128
	}
	return []string{
		"--headless=new",
		"--no-sandbox",
		"--disable-setuid-sandbox",
		"--disable-dev-shm-usage",
		"--disable-gpu",
		"--disable-extensions",
		"--disable-sync",
		"--disable-background-networking",
		"--disable-background-timer-throttling",
		"--disable-component-update",
		"--disable-default-apps",
		"--disable-domain-reliability",
		"--disable-breakpad",
		"--disable-metrics",
		"--metrics-recording-only",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-popup-blocking",
		"--renderer-process-limit=1",
		"--disk-cache-size=1048576",
		"--media-cache-size=1048576",
		"--mute-audio",
		fmt.Sprintf("--js-flags=--max-old-space-size=%d", maxOldSpaceMB),
		fmt.Sprintf("--window-size=%d,%d", width, height),
		"--user-data-dir=" + profileDir,
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=0",
		"about:blank",
	}
}

// DirSize calculates total byte size and regular file count under path.
func DirSize(path string) (int64, int, error) {
	var total int64
	var count int
	err := filepath.WalkDir(path, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		total += info.Size()
		count++
		return nil
	})
	if errors.Is(err, os.ErrNotExist) {
		return 0, 0, nil
	}
	return total, count, err
}

func (m *Manager) writeRecord(rec SessionRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	path := filepath.Join(m.pidsDir(), rec.SessionID+".json")
	return os.WriteFile(path, data, 0o600)
}

func (m *Manager) readRecord(sessionID string) (SessionRecord, error) {
	var rec SessionRecord
	path := filepath.Join(m.pidsDir(), sessionID+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		return rec, err
	}
	err = json.Unmarshal(data, &rec)
	return rec, err
}

func isSafeID(id string) bool {
	if id == "" || len(id) > 64 {
		return false
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

func isWithin(base, target string) bool {
	absBase, err1 := filepath.Abs(base)
	absTarget, err2 := filepath.Abs(target)
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(absBase, absTarget)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
