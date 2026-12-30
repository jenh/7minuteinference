package main

import (
	"errors"
	"slices"
	"testing"

	"github.com/jenh/7minuteinference/internal/config"
	"github.com/jenh/7minuteinference/internal/profile"
)

func TestResolveBackendAutoPreferenceAndFallback(t *testing.T) {
	// Prefers llama-swap when both exist.
	kind, bin, err := resolveBackend(backendAuto, func(name string) (string, error) {
		return "/opt/homebrew/bin/" + name, nil
	})
	if err != nil || kind != backendLlamaSwap || bin != "/opt/homebrew/bin/llama-swap" {
		t.Fatalf("expected llama-swap, got (%q, %q, %v)", kind, bin, err)
	}

	// Falls back to llama-server when llama-swap is absent.
	kind, bin, err = resolveBackend(backendAuto, func(name string) (string, error) {
		if name == backendLlamaServer {
			return "/opt/homebrew/bin/llama-server", nil
		}
		return "", errors.New("not found")
	})
	if err != nil || kind != backendLlamaServer || bin != "/opt/homebrew/bin/llama-server" {
		t.Fatalf("expected llama-server fallback, got (%q, %q, %v)", kind, bin, err)
	}
}

func TestBuildLlamaServerArgsHardensProdMode(t *testing.T) {
	args := buildLlamaServerArgs("127.0.0.1", "9090", "/models/qwen.gguf", config.LogModeProd)
	for _, want := range []string{"--host", "127.0.0.1", "--port", "9090", "--jinja", "--log-disable"} {
		if !slices.Contains(args, want) {
			t.Fatalf("expected %q in args %v", want, args)
		}
	}
	if slices.Contains(args, "--api-key") {
		t.Fatalf("API key must be passed via LLAMA_API_KEY env, not argv: %v", args)
	}

	debugArgs := buildLlamaServerArgs("127.0.0.1", "9090", "/models/qwen.gguf", config.LogModeDebug)
	if slices.Contains(debugArgs, "--log-disable") {
		t.Fatalf("did not expect --log-disable in debug mode: %v", debugArgs)
	}
}

func TestSelectLLM(t *testing.T) {
	prof, err := profile.Load("tiny")
	if err != nil {
		t.Fatalf("profile.Load(tiny) error: %v", err)
	}
	spec, err := selectLLM(prof, "")
	if err != nil || spec.ID != "chat-tiny" {
		t.Fatalf("expected chat-tiny, got (%+v, %v)", spec, err)
	}
	if _, err := selectLLM(prof, "missing-model"); err == nil {
		t.Fatal("expected error for missing model override")
	}
	if _, err := selectLLM(prof, "stt-tiny"); err == nil {
		t.Fatal("expected error when overriding with non-LLM model")
	}
}
