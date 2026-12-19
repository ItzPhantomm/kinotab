package unit

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kinotab/kinotab/core/config"
	"github.com/kinotab/kinotab/core/doctor"
)

func TestIsSnapStub(t *testing.T) {
	tmp := t.TempDir()
	stub := filepath.Join(tmp, "chromium-browser")
	_ = os.WriteFile(stub, []byte("#!/bin/sh\necho \"Command requires the chromium snap to be installed.\"\n"), 0o755)
	if !doctor.IsSnapStub(stub) {
		t.Fatalf("expected Ubuntu snap wrapper stub to be detected")
	}

	elf := filepath.Join(tmp, "real-chromium")
	_ = os.WriteFile(elf, []byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0}, 0o755)
	if doctor.IsSnapStub(elf) {
		t.Fatalf("expected ELF binary not to be flagged as snap stub")
	}
}

func TestConfigParsers(t *testing.T) {
	vp, err := config.ParseViewport("phone")
	if err != nil || vp.Width != 390 || vp.Height != 844 || !vp.Mobile {
		t.Fatalf("unexpected phone viewport: %+v err=%v", vp, err)
	}
	vp2, err := config.ParseViewport("412x915@2.5")
	if err != nil || vp2.Width != 412 || vp2.Height != 915 || vp2.DPR != 2.5 {
		t.Fatalf("unexpected custom viewport: %+v err=%v", vp2, err)
	}
	if _, err := config.ParseViewport("bad"); err == nil {
		t.Fatalf("expected invalid viewport error")
	}
	if pos, err := config.ParseWatermark("off"); err != nil || pos != config.WatermarkOff {
		t.Fatalf("unexpected watermark parse: %q err=%v", pos, err)
	}
	if _, err := config.ParseWatermark("center"); err == nil {
		t.Fatalf("expected invalid watermark error")
	}
}
