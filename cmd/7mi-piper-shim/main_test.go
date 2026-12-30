package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fakeSynth struct {
	lastText string
	audio    []byte
	err      error
}

func (f *fakeSynth) Synthesize(_ context.Context, text string) ([]byte, error) {
	f.lastText = text
	return f.audio, f.err
}

func TestHealthEndpoint(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	h := newHandler(&fakeSynth{}, logger)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}

func TestSpeechSynthesizesWithoutLoggingInputText(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	synth := &fakeSynth{audio: []byte("RIFFfakewav")}
	h := newHandler(synth, logger)

	secretPhrase := "my-super-private-prompt-12345"
	body := `{"model":"tts-tiny","input":"` + secretPhrase + `","response_format":"wav"}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(body))
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "audio/wav" {
		t.Fatalf("expected audio/wav, got %q", ct)
	}
	gotAudio, _ := io.ReadAll(rec.Body)
	if string(gotAudio) != "RIFFfakewav" {
		t.Fatalf("unexpected audio body: %q", gotAudio)
	}
	if synth.lastText != secretPhrase {
		t.Fatalf("synth got %q, want %q", synth.lastText, secretPhrase)
	}
	if strings.Contains(logs.String(), secretPhrase) {
		t.Fatalf("privacy violation: input text appeared in logs: %s", logs.String())
	}
	if !strings.Contains(logs.String(), `"inputChars"`) {
		t.Fatalf("expected inputChars metadata in logs: %s", logs.String())
	}
}

func TestSpeechRejectsUnsupportedFormat(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	h := newHandler(&fakeSynth{}, logger)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/speech", strings.NewReader(`{"input":"hi","response_format":"mp3"}`))
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for mp3 without ffmpeg, got %d", rec.Code)
	}
}
