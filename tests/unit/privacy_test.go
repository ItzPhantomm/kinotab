package unit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kinotab/kinotab/core/privacy"
)

func TestPrivacyLifecycleAndOrphanReap(t *testing.T) {
	tmp := t.TempDir()
	pm := privacy.NewManager(filepath.Join(tmp, "data"), filepath.Join(tmp, "run"))

	sessID := privacy.NewSessionID()
	profileDir, err := pm.CreateEphemeralProfile(sessID)
	if err != nil {
		t.Fatalf("CreateEphemeralProfile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(profileDir, "cache.bin"), make([]byte, 4096), 0o600); err != nil {
		t.Fatalf("seed cache: %v", err)
	}

	// Live owner PID should NOT be reaped.
	rep, err := pm.ReapOrphans()
	if err != nil {
		t.Fatalf("ReapOrphans: %v", err)
	}
	if rep.RemovedSessions != 0 {
		t.Fatalf("expected live session to survive reap, removed=%d", rep.RemovedSessions)
	}

	// Seed a dead orphan record.
	deadID := "deadsession1"
	deadDir := filepath.Join(tmp, "data", "sessions", deadID)
	if err := os.MkdirAll(deadDir, 0o700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(deadDir, "junk"), make([]byte, 2048), 0o600)
	deadRec := privacy.SessionRecord{
		SessionID:  deadID,
		OwnerPID:   999999, // nonexistent PID
		ProfileDir: deadDir,
		CreatedAt:  time.Now().UTC(),
	}
	b, _ := json.Marshal(deadRec)
	if err := os.WriteFile(filepath.Join(tmp, "data", "pids", deadID+".json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	rep, err = pm.ReapOrphans()
	if err != nil {
		t.Fatalf("ReapOrphans dead: %v", err)
	}
	if rep.RemovedSessions != 1 || rep.FreedBytes < 2048 {
		t.Fatalf("unexpected reap report: %+v", rep)
	}
	if _, err := os.Stat(deadDir); !os.IsNotExist(err) {
		t.Fatalf("dead session dir should be removed")
	}

	freed, err := pm.CleanupSession(sessID)
	if err != nil || freed < 4096 {
		t.Fatalf("CleanupSession freed=%d err=%v", freed, err)
	}

	// Test CleanAll wipes captures & sockets.
	capDir, _ := pm.CapturesDir()
	_ = os.WriteFile(filepath.Join(capDir, "snap.png"), make([]byte, 1024), 0o600)
	_ = os.WriteFile(pm.SocketPath(), []byte("x"), 0o600)
	creport, err := pm.CleanAll(true)
	if err != nil {
		t.Fatalf("CleanAll: %v", err)
	}
	if creport.RemovedCaptures != 1 || creport.RemovedSockets != 1 || creport.FreedBytes < 1024 {
		t.Fatalf("unexpected clean report: %+v", creport)
	}
}

func TestCaptureCapEnforcement(t *testing.T) {
	tmp := t.TempDir()
	pm := privacy.NewManager(filepath.Join(tmp, "data"), filepath.Join(tmp, "run"))
	capDir, err := pm.CapturesDir()
	if err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(capDir, "old.png")
	newest := filepath.Join(capDir, "new.png")
	_ = os.WriteFile(old, make([]byte, 3000), 0o600)
	time.Sleep(15 * time.Millisecond)
	_ = os.WriteFile(newest, make([]byte, 3000), 0o600)

	freed, err := pm.EnforceCaptureCap(3500)
	if err != nil || freed < 3000 {
		t.Fatalf("expected old file evicted; freed=%d err=%v", freed, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatalf("expected old.png removed")
	}
	if _, err := os.Stat(newest); err != nil {
		t.Fatalf("expected new.png preserved")
	}
}
