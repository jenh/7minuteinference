package llamaswap

import (
	"strings"
	"testing"

	"github.com/jenh/7minuteinference/internal/config"
	"github.com/jenh/7minuteinference/internal/profile"
)

func TestRenderTinyProfileProdMode(t *testing.T) {
	cfg := config.Default()
	prof, err := profile.Load("tiny")
	if err != nil {
		t.Fatalf("profile.Load(tiny) error: %v", err)
	}

	out, err := Render(cfg, prof)
	if err != nil {
		t.Fatalf("Render() error: %v", err)
	}

	mustContain := []string{
		"logLevel: warn",
		"globalTTL: 300",
		`"${env.LLAMA_SWAP_API_KEY}"`,
		`"chat-tiny":`,
		`"stt-tiny":`,
		`"tts-tiny":`,
		"--log-disable",
		"groups:",
		"exclusive: true",
		"swap: true",
	}
	for _, needle := range mustContain {
		if !strings.Contains(out, needle) {
			t.Errorf("rendered YAML missing %q\n--- output ---\n%s", needle, out)
		}
	}

	// Deterministic output check.
	out2, err := Render(cfg, prof)
	if err != nil {
		t.Fatalf("second Render() error: %v", err)
	}
	if out != out2 {
		t.Fatal("Render() output is not deterministic")
	}
}

func TestRenderQuotesPathsWithSpaces(t *testing.T) {
	cfg := config.Default()
	cfg.ModelsDir = "/tmp/my models"
	prof, err := profile.Load("tiny")
	if err != nil {
		t.Fatalf("profile.Load(tiny) error: %v", err)
	}

	out, err := Render(cfg, prof)
	if err != nil {
		t.Fatalf("Render() error: %v", err)
	}
	if !strings.Contains(out, "'/tmp/my models/qwen2.5-1.5b-instruct-q4_k_m.gguf'") {
		t.Fatalf("expected shell-quoted model path in output:\n%s", out)
	}
}

func TestRenderRejectsUnsafeProdConfig(t *testing.T) {
	cfg := config.Default()
	cfg.Logging.LogPrompts = true
	prof, _ := profile.Load("tiny")

	if _, err := Render(cfg, prof); err == nil {
		t.Fatal("expected Render() to reject prod config with logPrompts=true")
	}
}
