package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/jenh/7minuteinference/internal/config"
	"github.com/jenh/7minuteinference/internal/gate"
	"github.com/jenh/7minuteinference/internal/keys"
	"github.com/jenh/7minuteinference/internal/llamaswap"
	"github.com/jenh/7minuteinference/internal/profile"
)

const (
	backendAuto        = "auto"
	backendLlamaSwap   = "llama-swap"
	backendLlamaServer = "llama-server"
)

func cmdUp(args []string) error {
	fs := flag.NewFlagSet("up", flag.ContinueOnError)
	cfgPath := fs.String("config", "7mi.json", "path to 7mi.json")
	keysPath := fs.String("keys", "keys.json", "path to hashed keys.json store")
	backendFlag := fs.String("backend", backendAuto, "backend mode (auto, llama-swap, llama-server)")
	modelOverride := fs.String("model", "", "model ID to serve when running llama-server directly")
	enableUI := fs.Bool("ui", false, "serve opt-in loopback chat & tool-approval UI at /ui")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		return fmt.Errorf("%w (run `7mi init` first if needed)", err)
	}
	if err := cfg.Validate(); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	prof, err := profile.Load(cfg.Profile)
	if err != nil {
		return err
	}

	logger := gate.NewLogger(cfg.Logging)
	for _, w := range cfg.Warnings() {
		logger.Warn("config_warning", "detail", w)
	}

	// Reuse LLAMA_SWAP_API_KEY from env, or mint an ephemeral in-memory secret for this session.
	upstreamKey := os.Getenv(cfg.APIKeyEnv)
	ephemeralKey := false
	if upstreamKey == "" {
		upstreamKey, err = generateEphemeralSecret()
		if err != nil {
			return err
		}
		ephemeralKey = true
	}

	keyStore, err := keys.Load(*keysPath)
	if err != nil {
		return err
	}
	if len(keyStore.List()) == 0 {
		fmt.Fprintf(os.Stderr, "WARN: no keys in %s yet — mint one in another terminal with: 7mi keys add --label my-device\n", *keysPath)
	}

	toolMgr, err := gate.NewToolManager(cfg.Tools, logger)
	if err != nil {
		return err
	}

	webhookURL := ""
	if cfg.Logging.AlertWebhookEnv != "" {
		webhookURL = os.Getenv(cfg.Logging.AlertWebhookEnv)
	}
	alerter := gate.NewAlerter(logger, webhookURL)

	gateHandler, err := gate.New(gate.Options{
		Config:      cfg,
		Keys:        keyStore,
		Tools:       toolMgr,
		UpstreamKey: upstreamKey,
		IPSalt:      os.Getenv("SEVENMI_IP_SALT"),
		Logger:      logger,
		Alerter:     alerter,
	})
	if err != nil {
		return err
	}

	backend, binPath, err := resolveBackend(*backendFlag, exec.LookPath)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var (
		cmd         *exec.Cmd
		cleanupFile string
		backendDesc string
	)
	switch backend {
	case backendLlamaSwap:
		rendered, err := llamaswap.Render(cfg, prof)
		if err != nil {
			return err
		}
		tmp, err := os.CreateTemp("", "7mi-llama-swap-*.yaml")
		if err != nil {
			return fmt.Errorf("create temp llama-swap config: %w", err)
		}
		cleanupFile = tmp.Name()
		if err := tmp.Chmod(0o600); err != nil {
			_ = tmp.Close()
			_ = os.Remove(cleanupFile)
			return err
		}
		if _, err := tmp.WriteString(rendered); err != nil {
			_ = tmp.Close()
			_ = os.Remove(cleanupFile)
			return err
		}
		if err := tmp.Close(); err != nil {
			_ = os.Remove(cleanupFile)
			return err
		}
		cmd = exec.CommandContext(ctx, binPath, "--config", cleanupFile, "--listen", cfg.LlamaSwapListen)
		cmd.Env = append(os.Environ(), cfg.APIKeyEnv+"="+upstreamKey)
		backendDesc = fmt.Sprintf("llama-swap (profile=%s)", prof.Name)

	case backendLlamaServer:
		spec, err := selectLLM(prof, *modelOverride)
		if err != nil {
			return err
		}
		modelPath := filepath.Join(cfg.ModelsDir, spec.Filename)
		if _, err := os.Stat(modelPath); err != nil {
			return fmt.Errorf("model file missing at %s (run `7mi models pull --only %s` first)", modelPath, spec.ID)
		}
		host, port, err := net.SplitHostPort(cfg.LlamaSwapListen)
		if err != nil {
			return fmt.Errorf("invalid llamaSwapListen %q: %w", cfg.LlamaSwapListen, err)
		}
		args := buildLlamaServerArgs(host, port, modelPath, cfg.Logging.Mode)
		cmd = exec.CommandContext(ctx, binPath, args...)
		// Pass API key via LLAMA_API_KEY env var rather than argv so it is hidden from `ps`.
		cmd.Env = append(os.Environ(), "LLAMA_API_KEY="+upstreamKey)
		backendDesc = fmt.Sprintf("llama-server (model=%s, file=%s)", spec.ID, spec.Filename)
	}
	if cleanupFile != "" {
		defer os.Remove(cleanupFile)
	}

	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", backend, err)
	}

	backendDone := make(chan error, 1)
	go func() { backendDone <- cmd.Wait() }()

	var httpHandler http.Handler = gateHandler
	if *enableUI {
		uiHandler, err := mountUI(gateHandler, cfg.GateListen)
		if err != nil {
			return err
		}
		httpHandler = uiHandler
	}

	srv := &http.Server{
		Addr:              cfg.GateListen,
		Handler:           httpHandler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       120 * time.Second, // Allow slower 32 MiB audio uploads.
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	gateDone := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			gateDone <- err
			return
		}
		gateDone <- nil
	}()

	keyMode := "env:" + cfg.APIKeyEnv
	if ephemeralKey {
		keyMode = "ephemeral"
	}
	searchLabel := cfg.Tools.SearchProvider
	if searchLabel == "" {
		searchLabel = "none"
	}
	fmt.Printf("7mi up!\n")
	fmt.Printf("  gate:     http://%s (health: /healthz)\n", cfg.GateListen)
	if *enableUI {
		fmt.Printf("  ui:       http://%s/ui (loopback-only, ask-before-tool)\n", cfg.GateListen)
	}
	fmt.Printf("  backend:  %s on http://%s (auth=%s)\n", backendDesc, cfg.LlamaSwapListen, keyMode)
	fmt.Printf("  privacy:  mode=%s, logPrompts=%t, ipMode=%s\n", cfg.Logging.Mode, cfg.Logging.LogPrompts, cfg.Logging.IPMode)
	fmt.Printf("  tools:    approval=%s, search=%s\n", cfg.Tools.ToolApproval, searchLabel)
	fmt.Printf("Press Ctrl-C to stop both services cleanly.\n\n")

	var runErr error
	select {
	case <-ctx.Done():
		// Normal Ctrl-C / SIGTERM shutdown.
	case err := <-gateDone:
		if err != nil {
			runErr = fmt.Errorf("gate server exited: %w", err)
		}
		stop()
	case err := <-backendDone:
		if err != nil {
			runErr = fmt.Errorf("%s exited: %w", backend, err)
		}
		stop()
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)

	// Wait briefly for the backend child process to exit after context cancellation.
	if cmd.Process != nil {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-backendDone:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
			<-backendDone
		}
	}
	fmt.Println("7mi stopped cleanly.")
	return runErr
}

func resolveBackend(requested string, lookPath func(string) (string, error)) (kind, binPath string, err error) {
	switch requested {
	case backendAuto:
		if p, err := lookPath(backendLlamaSwap); err == nil {
			return backendLlamaSwap, p, nil
		}
		if p, err := lookPath(backendLlamaServer); err == nil {
			return backendLlamaServer, p, nil
		}
		return "", "", errors.New("neither llama-swap nor llama-server found in PATH (run `7mi doctor`)")
	case backendLlamaSwap, backendLlamaServer:
		p, err := lookPath(requested)
		if err != nil {
			return "", "", fmt.Errorf("%s not found in PATH (run `7mi doctor`)", requested)
		}
		return requested, p, nil
	default:
		return "", "", fmt.Errorf("invalid --backend %q (valid: auto, llama-swap, llama-server)", requested)
	}
}

func selectLLM(prof profile.Profile, overrideID string) (profile.ModelSpec, error) {
	for _, m := range prof.Models {
		if overrideID != "" {
			if m.ID == overrideID {
				if m.Kind != profile.KindLLM {
					return profile.ModelSpec{}, fmt.Errorf("model %q is kind %q (llama-server direct mode requires kind %q)", overrideID, m.Kind, profile.KindLLM)
				}
				return m, nil
			}
			continue
		}
		if m.Kind == profile.KindLLM {
			return m, nil
		}
	}
	if overrideID != "" {
		return profile.ModelSpec{}, fmt.Errorf("model %q not found in profile %q", overrideID, prof.Name)
	}
	return profile.ModelSpec{}, fmt.Errorf("profile %q has no LLM model for direct llama-server mode", prof.Name)
}

func buildLlamaServerArgs(host, port, modelPath, logMode string) []string {
	args := []string{
		"--host", host,
		"--port", port,
		"--model", modelPath,
		"--ctx-size", "4096",
		"--jinja",
	}
	if logMode == config.LogModeProd {
		args = append(args, "--log-disable")
	}
	return args
}

func generateEphemeralSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate ephemeral upstream secret: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
