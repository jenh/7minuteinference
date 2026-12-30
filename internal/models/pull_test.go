package models

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jenh/7minuteinference/internal/profile"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func mockClient(body []byte) *http.Client {
	return &http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode:    http.StatusOK,
				Status:        "200 OK",
				Body:          io.NopCloser(bytes.NewReader(body)),
				ContentLength: int64(len(body)),
				Header:        make(http.Header),
				Request:       req,
			}, nil
		}),
	}
}

func TestPullDownloadsAndVerifiesSHA256(t *testing.T) {
	payload := []byte("fake-gguf-model-bytes")
	sum := sha256.Sum256(payload)
	wantHash := hex.EncodeToString(sum[:])

	client := mockClient(payload)

	prof := profile.Profile{
		Name:                      "test",
		HealthCheckTimeoutSeconds: 30,
		Models: []profile.ModelSpec{
			{
				ID:            "llm-test",
				Kind:          profile.KindLLM,
				Filename:      "model.gguf",
				SourceURL:     "https://example.invalid/model.gguf",
				SHA256:        wantHash,
				ApproxSizeMB:  1,
				CheckEndpoint: "/health",
				CmdTemplate:   "llama-server --port ${PORT}",
			},
		},
	}

	dir := t.TempDir()
	results, err := Pull(context.Background(), prof, Options{
		ModelsDir: dir,
		Client:    client,
	})
	if err != nil {
		t.Fatalf("Pull() error: %v", err)
	}
	if len(results) != 1 || !results[0].Verified || results[0].Skipped {
		t.Fatalf("unexpected pull result: %+v", results)
	}

	gotBytes, err := os.ReadFile(filepath.Join(dir, "model.gguf"))
	if err != nil {
		t.Fatalf("read downloaded model: %v", err)
	}
	if string(gotBytes) != string(payload) {
		t.Fatalf("downloaded payload mismatch: got %q, want %q", gotBytes, payload)
	}

	// Second pull without --force should skip and re-verify.
	results2, err := Pull(context.Background(), prof, Options{
		ModelsDir: dir,
		Client:    client,
	})
	if err != nil {
		t.Fatalf("second Pull() error: %v", err)
	}
	if !results2[0].Skipped || !results2[0].Verified {
		t.Fatalf("expected second pull to skip and verify, got: %+v", results2[0])
	}
}

func TestPullRejectsChecksumMismatch(t *testing.T) {
	client := mockClient([]byte("corrupted"))

	prof := profile.Profile{
		Name:                      "test",
		HealthCheckTimeoutSeconds: 30,
		Models: []profile.ModelSpec{
			{
				ID:            "llm-bad",
				Kind:          profile.KindLLM,
				Filename:      "bad.gguf",
				SourceURL:     "https://example.invalid/bad.gguf",
				SHA256:        strings.Repeat("0", 64),
				CheckEndpoint: "/health",
				CmdTemplate:   "llama-server --port ${PORT}",
			},
		},
	}

	dir := t.TempDir()
	_, err := Pull(context.Background(), prof, Options{
		ModelsDir: dir,
		Client:    client,
	})
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "bad.gguf")); !os.IsNotExist(statErr) {
		t.Fatalf("corrupt file must not be moved into place")
	}
}

func TestPullRefusesHTTPAndPathTraversal(t *testing.T) {
	base := profile.Profile{
		Name:                      "test",
		HealthCheckTimeoutSeconds: 30,
		Models: []profile.ModelSpec{
			{
				ID:            "insecure",
				Kind:          profile.KindLLM,
				Filename:      "model.gguf",
				SourceURL:     "http://example.com/model.gguf",
				CheckEndpoint: "/health",
				CmdTemplate:   "llama-server --port ${PORT}",
			},
		},
	}
	if _, err := Pull(context.Background(), base, Options{ModelsDir: t.TempDir(), DryRun: true}); err == nil {
		t.Fatal("expected error for non-HTTPS URL")
	}

	base.Models[0].SourceURL = "https://example.com/model.gguf"
	base.Models[0].Filename = "../escape.gguf"
	if _, err := Pull(context.Background(), base, Options{ModelsDir: t.TempDir(), DryRun: true}); err == nil {
		t.Fatal("expected error for path traversal filename")
	}

	base.Models[0].Filename = "model.gguf"
	if _, err := Pull(context.Background(), base, Options{ModelsDir: t.TempDir(), RequireSHA256: true}); err == nil {
		t.Fatal("expected error when RequireSHA256 is true and sha256 is empty")
	}
}

func TestPullRejectsHTTPSRedirectToHTTP(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "http://insecure.example/model.gguf", nil)
	if err != nil {
		t.Fatalf("NewRequest error: %v", err)
	}
	if err := validateURL(req.URL.String(), false); err == nil {
		t.Fatal("expected redirect target validation to reject HTTP downgrade")
	}
}
