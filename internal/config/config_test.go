package config

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultConfigValid(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Default().Validate() unexpected error: %v", err)
	}
	if warnings := cfg.Warnings(); len(warnings) != 0 {
		t.Fatalf("Default().Warnings() expected empty, got: %v", warnings)
	}
}

func TestProdRefusesPromptLogging(t *testing.T) {
	cfg := Default()
	cfg.Logging.Mode = LogModeProd
	cfg.Logging.LogPrompts = true

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error when logPrompts=true in prod mode")
	}
	if !strings.Contains(err.Error(), "logPrompts") {
		t.Fatalf("expected error mentioning logPrompts, got: %v", err)
	}
}

func TestDebugPublicRequiresExplicitOptIn(t *testing.T) {
	cfg := Default()
	cfg.Logging.Mode = LogModeDebug
	cfg.GateListen = "0.0.0.0:8080"

	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for debug mode on non-loopback address without allowDebugPublic/allowInsecurePublic")
	}

	cfg.Logging.AllowDebugPublic = true
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected error for plaintext non-loopback gateListen without allowInsecurePublic")
	}

	cfg.Logging.AllowInsecurePublic = true
	if err := cfg.Validate(); err != nil {
		t.Fatalf("expected non-loopback debug mode allowed with explicit opt-ins, got: %v", err)
	}
}

func TestLlamaSwapMustStayOnLoopback(t *testing.T) {
	cfg := Default()
	cfg.LlamaSwapListen = "0.0.0.0:9090"

	err := cfg.Validate()
	if err == nil {
		t.Fatal("expected error when llamaSwapListen is not loopback")
	}
	if !strings.Contains(err.Error(), "loopback") {
		t.Fatalf("expected error mentioning loopback, got: %v", err)
	}
}

func TestSaveAndLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "7mi.json")
	want := Default()
	want.Profile = "gpu-24gb"
	want.Driver = DriverAWSSpot

	if err := Save(path, want); err != nil {
		t.Fatalf("Save() error: %v", err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	if got.Profile != want.Profile || got.Driver != want.Driver {
		t.Fatalf("round-trip mismatch: got profile=%q driver=%q, want %q/%q",
			got.Profile, got.Driver, want.Profile, want.Driver)
	}
}
