package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

const (
	maxBodyBytes  = 64 * 1024
	maxInputChars = 4096
)

// Synthesizer runs TTS and returns WAV bytes.
type Synthesizer interface {
	Synthesize(ctx context.Context, text string) ([]byte, error)
}

type piperCLI struct {
	bin       string
	modelPath string
}

func (p piperCLI) Synthesize(ctx context.Context, text string) ([]byte, error) {
	tmp, err := os.CreateTemp("", "7mi-tts-*.wav")
	if err != nil {
		return nil, fmt.Errorf("create temp wav: %w", err)
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	cmd := exec.CommandContext(ctx, p.bin, "--model", p.modelPath, "-f", tmpPath)
	cmd.Stdin = strings.NewReader(text)
	if out, err := cmd.CombinedOutput(); err != nil {
		// Log only exit error metadata; never emit user input text.
		return nil, fmt.Errorf("piper failed: %w (%d bytes stderr/stdout)", err, len(out))
	}

	wav, err := os.ReadFile(tmpPath)
	if err != nil {
		return nil, fmt.Errorf("read temp wav: %w", err)
	}
	return wav, nil
}

type speechRequest struct {
	Model          string `json:"model"`
	Input          string `json:"input"`
	Voice          string `json:"voice"`
	ResponseFormat string `json:"response_format"`
}

func newHandler(synth Synthesizer, logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	mux.HandleFunc("POST /v1/audio/speech", func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)

		var req speechRequest
		dec := json.NewDecoder(r.Body)
		if err := dec.Decode(&req); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON request body")
			logger.Warn("speech_request_rejected", "reason", "invalid_json", "status", http.StatusBadRequest)
			return
		}

		text := strings.TrimSpace(req.Input)
		if text == "" {
			writeJSONError(w, http.StatusBadRequest, "input must not be empty")
			return
		}
		if len([]rune(text)) > maxInputChars {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("input exceeds max length of %d characters", maxInputChars))
			return
		}

		format := strings.ToLower(strings.TrimSpace(req.ResponseFormat))
		if format == "" {
			format = "wav"
		}
		if format != "wav" {
			writeJSONError(w, http.StatusBadRequest, "only response_format=\"wav\" is supported by 7mi-piper-shim without ffmpeg")
			return
		}

		wav, err := synth.Synthesize(r.Context(), text)
		if err != nil {
			logger.Error("speech_synthesis_failed",
				"status", http.StatusInternalServerError,
				"inputChars", len([]rune(text)),
				"err", err.Error(),
			)
			writeJSONError(w, http.StatusInternalServerError, "speech synthesis failed")
			return
		}

		w.Header().Set("Content-Type", "audio/wav")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(wav)

		// Privacy invariant: log only lengths/timing metadata, never req.Input text.
		logger.Info("speech_synthesized",
			"model", req.Model,
			"format", format,
			"inputChars", len([]rune(text)),
			"audioBytes", len(wav),
			"durationMs", time.Since(start).Milliseconds(),
		)
	})

	return mux
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"message": msg,
			"type":    "invalid_request_error",
		},
	})
}

func main() {
	port := flag.Int("port", 8081, "loopback port to listen on")
	modelPath := flag.String("model", "", "path to Piper .onnx voice model (required)")
	piperBin := flag.String("piper-bin", "piper", "path or name of piper binary")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if *modelPath == "" {
		logger.Error("missing required --model flag")
		os.Exit(1)
	}

	addr := fmt.Sprintf("127.0.0.1:%d", *port)
	srv := &http.Server{
		Addr:              addr,
		Handler:           newHandler(piperCLI{bin: *piperBin, modelPath: *modelPath}, logger),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		logger.Info("piper_shim_listening", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("server_failed", "err", err.Error())
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}
