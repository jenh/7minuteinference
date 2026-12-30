package gate

import (
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/jenh/7minuteinference/internal/config"
	"github.com/jenh/7minuteinference/internal/tools"
)

// NewLogger creates a structured slog logger respecting LoggingConfig.
func NewLogger(lc config.LoggingConfig) *slog.Logger {
	level := slog.LevelInfo
	if lc.Mode == config.LogModeDebug {
		level = slog.LevelDebug
	}
	opts := &slog.HandlerOptions{Level: level}
	if lc.Format == config.LogFormatText {
		return slog.New(slog.NewTextHandler(os.Stdout, opts))
	}
	return slog.New(slog.NewJSONHandler(os.Stdout, opts))
}

// NewToolManager constructs the approval manager and configured SearchProvider from cfg.Tools.
func NewToolManager(tc config.ToolsConfig, logger *slog.Logger) (*tools.Manager, error) {
	var provider tools.SearchProvider
	switch tc.SearchProvider {
	case config.SearchProviderNone:
		// Unconfigured is valid; web_search calls can still be inspected and denied.
	case config.SearchProviderSearXNG:
		p, err := tools.NewSearXNGProvider(tc.SearXNGURL, nil)
		if err != nil {
			return nil, fmt.Errorf("init searxng provider: %w", err)
		}
		provider = p
	case config.SearchProviderBrave:
		braveKey := os.Getenv(tc.BraveAPIKeyEnv)
		p, err := tools.NewBraveProvider(braveKey, nil)
		if err != nil {
			return nil, fmt.Errorf("init brave provider (env %s): %w", tc.BraveAPIKeyEnv, err)
		}
		provider = p
	default:
		return nil, fmt.Errorf("unknown search provider %q", tc.SearchProvider)
	}

	return tools.NewManager(tools.ManagerOptions{
		Search:     provider,
		TTL:        time.Duration(tc.ApprovalTTLSeconds) * time.Second,
		MaxResults: tc.MaxSearchResults,
		Logger:     logger,
	}), nil
}
