package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jenh/7minuteinference/internal/config"
	"github.com/jenh/7minuteinference/internal/driver"
	"github.com/jenh/7minuteinference/internal/gate"
	"github.com/jenh/7minuteinference/internal/keys"
)

func main() {
	cfgPath := flag.String("config", "7mi.json", "path to 7mi.json")
	keysPath := flag.String("keys", "keys.json", "path to hashed keys.json store")
	activityFile := flag.String("activity-file", "", "optional path to write unix epoch timestamp of last activity (e.g. /run/7mi/last-activity)")
	awsSpotCfgPath := flag.String("aws-spot-config", "", "optional path to aws-spot.json to enable wake-on-request and idle auto-stop")
	workerEndpoint := flag.String("worker-endpoint", "", "optional private upstream URL override for managed workers (e.g. http://10.8.0.2:9090)")
	flag.Parse()

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "7mi-gate: %v\n", err)
		os.Exit(1)
	}
	if err := cfg.Validate(); err != nil {
		fmt.Fprintf(os.Stderr, "7mi-gate: invalid config: %v\n", err)
		os.Exit(1)
	}

	logger := gate.NewLogger(cfg.Logging)
	for _, w := range cfg.Warnings() {
		logger.Warn("config_warning", "detail", w)
	}

	upstreamKey := os.Getenv(cfg.APIKeyEnv)
	if upstreamKey == "" && cfg.Logging.Mode == config.LogModeProd {
		logger.Error("missing_upstream_api_key", "envVar", cfg.APIKeyEnv)
		os.Exit(1)
	}

	keyStore, err := keys.Load(*keysPath)
	if err != nil {
		logger.Error("key_store_load_failed", "err", err.Error())
		os.Exit(1)
	}
	if len(keyStore.List()) == 0 {
		logger.Warn("no_keys_configured", "hint", "run `7mi keys add --label <name>` to mint an API key")
	}

	webhookURL := ""
	if cfg.Logging.AlertWebhookEnv != "" {
		webhookURL = os.Getenv(cfg.Logging.AlertWebhookEnv)
	}
	alerter := gate.NewAlerter(logger, webhookURL)

	toolMgr, err := gate.NewToolManager(cfg.Tools, logger)
	if err != nil {
		logger.Error("tool_manager_init_failed", "err", err.Error())
		os.Exit(1)
	}

	var orch *gate.Orchestrator
	if *awsSpotCfgPath != "" {
		if cfg.Driver != config.DriverAWSSpot {
			logger.Error("aws_spot_config_requires_driver", "driver", cfg.Driver, "expected", config.DriverAWSSpot)
			os.Exit(1)
		}
		spotCfg, err := driver.LoadAWSSpotConfig(*awsSpotCfgPath)
		if err != nil {
			logger.Error("aws_spot_config_load_failed", "err", err.Error())
			os.Exit(1)
		}
		drv, err := driver.NewAWSSpotDriver(spotCfg, cfg.Budget, nil)
		if err != nil {
			logger.Error("aws_spot_driver_init_failed", "err", err.Error())
			os.Exit(1)
		}
		orch, err = gate.NewOrchestrator(gate.OrchestratorOptions{
			Driver:           drv,
			IdleStopMinutes:  cfg.Budget.IdleStopMinutes,
			EndpointOverride: *workerEndpoint,
			Logger:           logger,
		})
		if err != nil {
			logger.Error("orchestrator_init_failed", "err", err.Error())
			os.Exit(1)
		}
	}

	handler, err := gate.New(gate.Options{
		Config:       cfg,
		Keys:         keyStore,
		Tools:        toolMgr,
		Orchestrator: orch,
		UpstreamKey:  upstreamKey,
		IPSalt:       os.Getenv("SEVENMI_IP_SALT"),
		Logger:       logger,
		Alerter:      alerter,
	})
	if err != nil {
		logger.Error("gate_init_failed", "err", err.Error())
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:              cfg.GateListen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       120 * time.Second, // Allow slower 32 MiB audio uploads.
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20, // 1 MiB (WriteTimeout intentionally 0 for SSE streaming)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if *activityFile != "" {
		gate.StartActivityFlusher(ctx, handler, *activityFile, 30*time.Second, logger)
	}
	if orch != nil {
		orch.StartIdleLoop(ctx, handler, time.Minute)
	}

	go func() {
		logger.Info("gate_listening",
			"addr", cfg.GateListen,
			"upstream", cfg.LlamaSwapListen,
			"logMode", cfg.Logging.Mode,
			"ipMode", cfg.Logging.IPMode,
			"alertsWebhookConfigured", webhookURL != "",
		)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("gate_server_failed", "err", err.Error())
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
}
