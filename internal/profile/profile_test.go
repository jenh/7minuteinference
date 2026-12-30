package profile

import "testing"

func TestEmbeddedProfilesValid(t *testing.T) {
	names, err := ListEmbedded()
	if err != nil {
		t.Fatalf("ListEmbedded() error: %v", err)
	}
	if len(names) < 2 {
		t.Fatalf("expected tiny and mac-24gb embedded profiles, got %v", names)
	}

	p, err := Load("tiny")
	if err != nil {
		t.Fatalf("Load(tiny) error: %v", err)
	}
	if p.Name != "tiny" {
		t.Fatalf("expected profile name tiny, got %q", p.Name)
	}
	if len(p.Models) != 3 {
		t.Fatalf("expected 3 models (llm, stt, tts), got %d", len(p.Models))
	}
	if got := p.TotalSizeMB(); got <= 0 || got > 2048 {
		t.Fatalf("expected tiny profile footprint between 1 and 2048 MB, got %d MB", got)
	}

	m, err := Load("mac-24gb")
	if err != nil {
		t.Fatalf("Load(mac-24gb) error: %v", err)
	}
	if m.Name != "mac-24gb" || !m.ExclusiveSwap {
		t.Fatalf("expected mac-24gb with exclusiveSwap=true, got name=%q exclusiveSwap=%t", m.Name, m.ExclusiveSwap)
	}
	if len(m.Models) != 3 {
		t.Fatalf("expected 3 models in mac-24gb, got %d", len(m.Models))
	}
}

func TestUnknownProfileErrorsClearly(t *testing.T) {
	if _, err := Load("does-not-exist"); err == nil {
		t.Fatal("expected error for unknown profile")
	}
}
