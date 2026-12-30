package keys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCreateVerifyRevokeAndNoPlaintextOnDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	store, err := Load(path)
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	rec, plaintext, err := store.Create(CreateOptions{
		Label:         "alex",
		RatePerMin:    30,
		TokensPerHour: 50000,
		AllowedModels: []string{"chat-tiny"},
	})
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	if !strings.HasPrefix(plaintext, "7mi_"+rec.ID+"_") {
		t.Fatalf("unexpected token format: %q", plaintext)
	}

	// Ensure plaintext secret never hits disk.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read keys.json: %v", err)
	}
	if strings.Contains(string(raw), plaintext) {
		t.Fatal("plaintext API key was stored on disk!")
	}

	// Reload from disk and verify.
	reloaded, err := Load(path)
	if err != nil {
		t.Fatalf("reload Load() error: %v", err)
	}
	now := time.Now().UTC()
	got, keyID, reason := reloaded.Verify(plaintext, now)
	if reason != RejectNone || keyID != rec.ID || got.Label != "alex" {
		t.Fatalf("Verify() got (%+v, %q, %q), want valid key %q", got, keyID, reason, rec.ID)
	}
	if !got.AllowsModel("chat-tiny") || got.AllowsModel("gpu-huge") {
		t.Fatal("AllowsModel() did not enforce allowlist")
	}

	// Wrong secret with valid ID must reject as invalid.
	_, badID, badReason := reloaded.Verify("7mi_"+rec.ID+"_aaaaaaaaaaaaaaaaaaaa", now)
	if badReason != RejectInvalid || badID != rec.ID {
		t.Fatalf("expected RejectInvalid with id %q, got (%q, %q)", rec.ID, badID, badReason)
	}

	// Revoke and verify rejection.
	if _, err := reloaded.Revoke(rec.ID); err != nil {
		t.Fatalf("Revoke() error: %v", err)
	}
	_, _, revReason := reloaded.Verify(plaintext, now)
	if revReason != RejectRevoked {
		t.Fatalf("expected RejectRevoked, got %q", revReason)
	}
}

func TestExpiredKeyRejected(t *testing.T) {
	store, err := Load(filepath.Join(t.TempDir(), "keys.json"))
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}
	past := time.Now().UTC().Add(-time.Minute)
	_, token, err := store.Create(CreateOptions{Label: "temp", ExpiresAt: &past})
	if err != nil {
		t.Fatalf("Create() error: %v", err)
	}
	_, _, reason := store.Verify(token, time.Now().UTC())
	if reason != RejectExpired {
		t.Fatalf("expected RejectExpired, got %q", reason)
	}
}
