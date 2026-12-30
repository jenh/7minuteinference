package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// AlertEvent is emitted for security anomalies and budget/velocity spikes.
// It never contains prompt, response, audio, or raw API key material.
type AlertEvent struct {
	Type      string    `json:"type"`
	Severity  string    `json:"severity"`
	KeyID     string    `json:"keyId,omitempty"`
	Label     string    `json:"label,omitempty"`
	ClientIP  string    `json:"clientIp,omitempty"`
	Detail    string    `json:"detail"`
	Timestamp time.Time `json:"timestamp"`
}

// Alerter logs alerts via slog and optionally sends them to a webhook URL with cooldown debouncing.
type Alerter struct {
	logger     *slog.Logger
	webhookURL string
	client     *http.Client
	cooldown   time.Duration
	sem        chan struct{}

	mu       sync.Mutex
	lastSent map[string]time.Time
}

// NewAlerter constructs an Alerter. An empty webhookURL logs alerts only.
func NewAlerter(logger *slog.Logger, webhookURL string) *Alerter {
	return &Alerter{
		logger:     logger,
		webhookURL: webhookURL,
		client:     &http.Client{Timeout: 5 * time.Second},
		cooldown:   5 * time.Minute,
		sem:        make(chan struct{}, 8), // cap concurrent webhook deliveries
		lastSent:   make(map[string]time.Time),
	}
}

// Emit records and (if configured and not in cooldown) delivers an alert event.
func (a *Alerter) Emit(ev AlertEvent) {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	// Exclude attacker-controlled KeyID from dedup for unauthenticated invalid_key_burst alerts.
	dedupKeyID := ev.KeyID
	if ev.Type == "invalid_key_burst" {
		dedupKeyID = ""
	}
	dedupKey := ev.Type + "|" + dedupKeyID + "|" + ev.ClientIP

	a.mu.Lock()
	if prev, ok := a.lastSent[dedupKey]; ok && ev.Timestamp.Sub(prev) < a.cooldown {
		a.mu.Unlock()
		return
	}
	if len(a.lastSent) >= 1024 {
		var oldestKey string
		var oldestTime time.Time
		for k, ts := range a.lastSent {
			if ev.Timestamp.Sub(ts) >= a.cooldown {
				delete(a.lastSent, k)
				continue
			}
			if oldestKey == "" || ts.Before(oldestTime) {
				oldestKey = k
				oldestTime = ts
			}
		}
		// If still full of fresh entries, evict the oldest instead of dropping real alerts.
		if len(a.lastSent) >= 1024 && oldestKey != "" {
			delete(a.lastSent, oldestKey)
		}
	}
	a.lastSent[dedupKey] = ev.Timestamp
	a.mu.Unlock()

	a.logger.Warn("security_alert",
		"alertType", ev.Type,
		"severity", ev.Severity,
		"keyId", ev.KeyID,
		"label", ev.Label,
		"clientIp", ev.ClientIP,
		"detail", ev.Detail,
	)

	if a.webhookURL == "" {
		return
	}
	select {
	case a.sem <- struct{}{}:
		go func() {
			defer func() { <-a.sem }()
			a.postWebhook(ev)
		}()
	default:
		a.logger.Warn("alert_webhook_dropped", "reason", "concurrency_cap", "alertType", ev.Type)
	}
}

func (a *Alerter) postWebhook(ev AlertEvent) {
	body, err := json.Marshal(ev)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.webhookURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "7mi-gate-alerts/0.1")

	resp, err := a.client.Do(req)
	if err != nil {
		a.logger.Warn("alert_webhook_failed", "alertType", ev.Type, "err", err.Error())
		return
	}
	_ = resp.Body.Close()
}
