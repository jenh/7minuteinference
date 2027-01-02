package gate

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jenh/7minuteinference/internal/driver"
)

const (
	defaultStatusCacheTTL = 10 * time.Second
	defaultWakeTimeout    = 2 * time.Minute
	defaultWakeCooldown   = 15 * time.Second
	defaultIdleCheckEvery = 1 * time.Minute
)

// OrchestratorOptions configures cloud-agnostic wake-on-request and idle
// auto-stop behavior on top of any driver.Driver implementation.
type OrchestratorOptions struct {
	Driver           driver.Driver
	IdleStopMinutes  int
	EndpointOverride string        // Optional private/WireGuard upstream URL (e.g. http://10.8.0.2:9090).
	StatusCacheTTL   time.Duration // Cache running Status() to avoid hammering cloud APIs.
	WakeTimeout      time.Duration // Bound async driver.Up() calls.
	WakeCooldown     time.Duration // Back off before retrying after a failed wake.
	Logger           *slog.Logger
	Now              func() time.Time
	SyncWake         bool // Optional test hook: run driver.Up() synchronously instead of in a goroutine.
}

// Orchestrator mediates between Gate and an ephemeral cloud worker managed by
// a driver.Driver. All wake/budget/idle logic lives in pure Go so swapping
// AWS <-> GCP <-> Azure only requires changing the Driver implementation.
type Orchestrator struct {
	drv              driver.Driver
	idleStop         time.Duration
	endpointOverride *url.URL
	statusCacheTTL   time.Duration
	wakeTimeout      time.Duration
	wakeCooldown     time.Duration
	logger           *slog.Logger
	now              func() time.Time
	syncWake         bool

	mu             sync.Mutex
	cachedStatus   driver.Status
	cachedAt       time.Time
	waking         bool
	lastWakeAt     time.Time
	lastWakeErr    error
	lastWakeFailed time.Time
}

// NewOrchestrator constructs an Orchestrator around drv.
func NewOrchestrator(opts OrchestratorOptions) (*Orchestrator, error) {
	if opts.Driver == nil {
		return nil, errors.New("orchestrator driver is required")
	}
	var override *url.URL
	if raw := strings.TrimSpace(opts.EndpointOverride); raw != "" {
		u, err := parseUpstreamURL(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid worker endpoint override %q: %w", raw, err)
		}
		override = u
	}
	cacheTTL := opts.StatusCacheTTL
	if cacheTTL <= 0 {
		cacheTTL = defaultStatusCacheTTL
	}
	wakeTimeout := opts.WakeTimeout
	if wakeTimeout <= 0 {
		wakeTimeout = defaultWakeTimeout
	}
	wakeCooldown := opts.WakeCooldown
	if wakeCooldown <= 0 {
		wakeCooldown = defaultWakeCooldown
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	var idleStop time.Duration
	if opts.IdleStopMinutes > 0 {
		idleStop = time.Duration(opts.IdleStopMinutes) * time.Minute
	}
	return &Orchestrator{
		drv:              opts.Driver,
		idleStop:         idleStop,
		endpointOverride: override,
		statusCacheTTL:   cacheTTL,
		wakeTimeout:      wakeTimeout,
		wakeCooldown:     wakeCooldown,
		logger:           opts.Logger,
		now:              nowFn,
		syncWake:         opts.SyncWake,
	}, nil
}

// InvalidateCache forces the next EnsureReady call to re-query driver.Status.
func (o *Orchestrator) InvalidateCache() {
	o.mu.Lock()
	o.cachedAt = time.Time{}
	o.mu.Unlock()
}

// EnsureReady returns the active worker upstream URL when running, or triggers
// at most one background driver.Up() when stopped and reports ready=false.
// Returns driver.ErrBudgetExceeded directly when a wake is blocked by budget caps.
func (o *Orchestrator) EnsureReady(ctx context.Context) (target *url.URL, ready bool, err error) {
	st, err := o.status(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("worker status (%s): %w", o.drv.Name(), err)
	}

	switch st.State {
	case driver.StateRunning:
		if o.endpointOverride != nil {
			return cloneURL(o.endpointOverride), true, nil
		}
		if st.Endpoint == "" {
			return nil, false, nil
		}
		u, err := parseUpstreamURL(st.Endpoint)
		if err != nil {
			return nil, false, fmt.Errorf("invalid worker endpoint %q: %w", st.Endpoint, err)
		}
		return u, true, nil

	case driver.StateStarting, driver.StateStopping:
		return nil, false, nil

	case driver.StateStopped:
		now := o.now().UTC()
		o.mu.Lock()
		if o.waking {
			o.mu.Unlock()
			return nil, false, nil
		}
		if o.lastWakeErr != nil && now.Sub(o.lastWakeFailed) < o.wakeCooldown {
			lastErr := o.lastWakeErr
			o.mu.Unlock()
			return nil, false, lastErr
		}
		o.waking = true
		o.lastWakeAt = now
		o.lastWakeErr = nil
		o.cachedAt = time.Time{}
		o.mu.Unlock()

		if o.logger != nil {
			o.logger.Info("worker_wake_requested", "driver", o.drv.Name())
		}
		if o.syncWake {
			wakeErr := o.runWake()
			return nil, false, wakeErr
		}
		go func() { _ = o.runWake() }()
		return nil, false, nil

	default:
		return nil, false, fmt.Errorf("worker state %q (%s)", st.State, o.drv.Name())
	}
}

func (o *Orchestrator) runWake() error {
	ctx, cancel := context.WithTimeout(context.Background(), o.wakeTimeout)
	defer cancel()

	err := o.drv.Up(ctx)
	now := o.now().UTC()

	o.mu.Lock()
	o.waking = false
	o.cachedAt = time.Time{}
	if err != nil {
		o.lastWakeErr = err
		o.lastWakeFailed = now
	} else {
		o.lastWakeErr = nil
		o.lastWakeAt = now
	}
	o.mu.Unlock()

	if o.logger != nil {
		if err != nil {
			o.logger.Error("worker_wake_failed", "driver", o.drv.Name(), "err", err.Error())
		} else {
			o.logger.Info("worker_wake_started", "driver", o.drv.Name())
		}
	}
	return err
}

func (o *Orchestrator) status(ctx context.Context) (driver.Status, error) {
	now := o.now().UTC()
	o.mu.Lock()
	if !o.cachedAt.IsZero() && o.cachedStatus.State == driver.StateRunning && now.Sub(o.cachedAt) < o.statusCacheTTL {
		st := o.cachedStatus
		o.mu.Unlock()
		return st, nil
	}
	o.mu.Unlock()

	st, err := o.drv.Status(ctx)
	if err != nil {
		return driver.Status{}, err
	}

	o.mu.Lock()
	o.cachedStatus = st
	o.cachedAt = o.now().UTC()
	if st.State == driver.StateRunning {
		o.waking = false
		o.lastWakeErr = nil
	}
	o.mu.Unlock()
	return st, nil
}

// CheckIdle stops a running worker once idleStop has elapsed with zero in-flight requests.
// Exported as a method so tests can invoke it deterministically without timers.
func (o *Orchestrator) CheckIdle(ctx context.Context, g *Gate) (stopped bool, err error) {
	if o.idleStop <= 0 || g == nil {
		return false, nil
	}
	if g.InFlight() > 0 {
		return false, nil
	}

	now := o.now().UTC()
	lastRef := g.LastActivity()
	o.mu.Lock()
	lastWake := o.lastWakeAt
	waking := o.waking
	o.mu.Unlock()
	if waking {
		return false, nil
	}
	if lastWake.After(lastRef) {
		lastRef = lastWake
	}
	if lastRef.IsZero() || now.Sub(lastRef) < o.idleStop {
		return false, nil
	}

	st, err := o.drv.Status(ctx)
	if err != nil {
		return false, err
	}
	if st.State != driver.StateRunning {
		return false, nil
	}
	// Re-check in-flight right before calling Down to minimize race with an incoming request.
	if g.InFlight() > 0 {
		return false, nil
	}
	if err := o.drv.Down(ctx); err != nil {
		return false, err
	}
	o.InvalidateCache()
	if o.logger != nil {
		o.logger.Info("worker_idle_stopped",
			"driver", o.drv.Name(),
			"idleSeconds", int64(now.Sub(lastRef).Seconds()),
		)
	}
	return true, nil
}

// StartIdleLoop runs CheckIdle on interval until ctx is canceled.
func (o *Orchestrator) StartIdleLoop(ctx context.Context, g *Gate, interval time.Duration) {
	if o.idleStop <= 0 || g == nil {
		return
	}
	if interval <= 0 {
		interval = defaultIdleCheckEvery
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				_, err := o.CheckIdle(checkCtx, g)
				cancel()
				if err != nil && o.logger != nil {
					o.logger.Warn("worker_idle_check_failed", "driver", o.drv.Name(), "err", err.Error())
				}
			}
		}
	}()
}

func parseUpstreamURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported scheme %q (expected http or https)", u.Scheme)
	}
	if u.Host == "" {
		return nil, errors.New("missing host")
	}
	return u, nil
}

func cloneURL(u *url.URL) *url.URL {
	cp := *u
	return &cp
}
