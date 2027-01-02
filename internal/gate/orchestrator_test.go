package gate

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jenh/7minuteinference/internal/config"
	"github.com/jenh/7minuteinference/internal/driver"
	"github.com/jenh/7minuteinference/internal/keys"
)

type fakeDriver struct {
	mu          sync.Mutex
	state       driver.State
	endpoint    string
	upErr       error
	statusCalls atomic.Int32
	upCalls     atomic.Int32
	downCalls   atomic.Int32
}

func (f *fakeDriver) Name() string { return "fake-cloud" }

func (f *fakeDriver) Status(_ context.Context) (driver.Status, error) {
	f.statusCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return driver.Status{
		Driver:   f.Name(),
		State:    f.state,
		Endpoint: f.endpoint,
	}, nil
}

func (f *fakeDriver) Up(_ context.Context) error {
	f.upCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.upErr != nil {
		return f.upErr
	}
	f.state = driver.StateStarting
	return nil
}

func (f *fakeDriver) Down(_ context.Context) error {
	f.downCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state = driver.StateStopped
	f.endpoint = ""
	return nil
}

func (f *fakeDriver) setRunning(endpoint string) {
	f.mu.Lock()
	f.state = driver.StateRunning
	f.endpoint = endpoint
	f.mu.Unlock()
}

func TestOrchestratorAuthGateSingleFlightWakeAndDynamicRoute(t *testing.T) {
	store, err := keys.Load(filepath.Join(t.TempDir(), "keys.json"))
	if err != nil {
		t.Fatalf("keys.Load() error: %v", err)
	}
	_, token, err := store.Create(keys.CreateOptions{
		Label:         "app",
		AllowedModels: []string{"chat-14b-gpu"},
	})
	if err != nil {
		t.Fatalf("keys.Create() error: %v", err)
	}

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	drv := &fakeDriver{state: driver.StateStopped}
	orch, err := NewOrchestrator(OrchestratorOptions{
		Driver:           drv,
		IdleStopMinutes:  15,
		EndpointOverride: "http://10.8.0.2:9090",
		StatusCacheTTL:   10 * time.Second,
		SyncWake:         true,
		Now:              func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewOrchestrator() error: %v", err)
	}

	var gotHost string
	g, err := New(Options{
		Config:       config.Default(),
		Keys:         store,
		Orchestrator: orch,
		Now:          func() time.Time { return now },
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			gotHost = req.URL.Scheme + "://" + req.URL.Host
			body := `{"id":"chatcmpl-1","choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`
			hdr := make(http.Header)
			hdr.Set("Content-Type", "application/json")
			return &http.Response{
				StatusCode:    http.StatusOK,
				Header:        hdr,
				Body:          io.NopCloser(strings.NewReader(body)),
				ContentLength: int64(len(body)),
				Request:       req,
			}, nil
		}),
	})
	if err != nil {
		t.Fatalf("gate.New() error: %v", err)
	}

	makeChatReq := func(auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"chat-14b-gpu","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, req)
		return w
	}

	// 1. Unauthenticated request must never wake the worker.
	w := makeChatReq("")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without key, got %d", w.Code)
	}
	if drv.upCalls.Load() != 0 {
		t.Fatalf("unauthenticated request triggered %d wake calls", drv.upCalls.Load())
	}

	// 2. First authorized request wakes once and returns 503 + Retry-After.
	w = makeChatReq(token)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 while waking, got %d: %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Retry-After") != "30" {
		t.Fatalf("expected Retry-After: 30, got %q", w.Header().Get("Retry-After"))
	}
	if drv.upCalls.Load() != 1 {
		t.Fatalf("expected 1 wake call, got %d", drv.upCalls.Load())
	}

	// 3. Second authorized request while starting must NOT call Up() again.
	w = makeChatReq(token)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 while starting, got %d", w.Code)
	}
	if drv.upCalls.Load() != 1 {
		t.Fatalf("expected still 1 wake call, got %d", drv.upCalls.Load())
	}

	// 4. Once running, requests route to EndpointOverride (WireGuard IP) and cache Status().
	drv.setRunning("http://203.0.113.50:8080")
	callsBefore := drv.statusCalls.Load()
	w = makeChatReq(token)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200 once running, got %d: %s", w.Code, w.Body.String())
	}
	if gotHost != "http://10.8.0.2:9090" {
		t.Fatalf("expected dynamic upstream override http://10.8.0.2:9090, got %q", gotHost)
	}
	w = makeChatReq(token)
	if w.Code != http.StatusOK {
		t.Fatalf("expected cached 200, got %d", w.Code)
	}
	if drv.statusCalls.Load() != callsBefore+1 {
		t.Fatalf("expected Status() to be cached across requests (before=%d after=%d)", callsBefore, drv.statusCalls.Load())
	}
}

func TestOrchestratorBudgetExceededReturns429(t *testing.T) {
	store, err := keys.Load(filepath.Join(t.TempDir(), "keys.json"))
	if err != nil {
		t.Fatalf("keys.Load() error: %v", err)
	}
	_, token, err := store.Create(keys.CreateOptions{Label: "app"})
	if err != nil {
		t.Fatalf("keys.Create() error: %v", err)
	}

	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	drv := &fakeDriver{state: driver.StateStopped, upErr: driver.ErrBudgetExceeded}
	orch, err := NewOrchestrator(OrchestratorOptions{
		Driver:          drv,
		IdleStopMinutes: 15,
		WakeCooldown:    30 * time.Second,
		SyncWake:        true,
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewOrchestrator() error: %v", err)
	}
	g, err := New(Options{Config: config.Default(), Keys: store, Orchestrator: orch, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("gate.New() error: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"chat-14b-gpu","messages":[{"role":"user","content":"hi"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	g.ServeHTTP(w, req)

	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on ErrBudgetExceeded, got %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "budget_exceeded") {
		t.Fatalf("expected budget_exceeded error type, got %s", w.Body.String())
	}

	// Second request within cooldown returns 429 immediately without retrying driver.Up().
	w2 := httptest.NewRecorder()
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"chat-14b-gpu","messages":[{"role":"user","content":"hi"}]}`))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer "+token)
	g.ServeHTTP(w2, req2)
	if w2.Code != http.StatusTooManyRequests || drv.upCalls.Load() != 1 {
		t.Fatalf("expected cooldown 429 with 1 upCall, got code=%d upCalls=%d", w2.Code, drv.upCalls.Load())
	}
}

func TestOrchestratorIdleStopRespectsInFlightAndThreshold(t *testing.T) {
	store, err := keys.Load(filepath.Join(t.TempDir(), "keys.json"))
	if err != nil {
		t.Fatalf("keys.Load() error: %v", err)
	}
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	drv := &fakeDriver{state: driver.StateRunning, endpoint: "http://10.8.0.2:9090"}
	orch, err := NewOrchestrator(OrchestratorOptions{
		Driver:          drv,
		IdleStopMinutes: 15,
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("NewOrchestrator() error: %v", err)
	}
	g, err := New(Options{Config: config.Default(), Keys: store, Orchestrator: orch, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("gate.New() error: %v", err)
	}
	g.lastActivity.Store(now.UnixNano())

	// 1. Not idle long enough (10m < 15m).
	now = now.Add(10 * time.Minute)
	stopped, err := orch.CheckIdle(context.Background(), g)
	if err != nil || stopped || drv.downCalls.Load() != 0 {
		t.Fatalf("should not stop at 10m idle: stopped=%v err=%v down=%d", stopped, err, drv.downCalls.Load())
	}

	// 2. Idle >= 15m, but request is in flight -> must NOT stop!
	now = now.Add(6 * time.Minute)
	g.inFlight.Store(1)
	stopped, err = orch.CheckIdle(context.Background(), g)
	if err != nil || stopped || drv.downCalls.Load() != 0 {
		t.Fatalf("should not stop while request is in flight: stopped=%v err=%v down=%d", stopped, err, drv.downCalls.Load())
	}

	// 3. In-flight finishes, idle >= 15m -> stops cleanly!
	g.inFlight.Store(0)
	stopped, err = orch.CheckIdle(context.Background(), g)
	if err != nil || !stopped || drv.downCalls.Load() != 1 {
		t.Fatalf("expected idle stop: stopped=%v err=%v down=%d", stopped, err, drv.downCalls.Load())
	}
}

func TestOrchestratorRejectsUnsafeEndpointSchemes(t *testing.T) {
	drv := &fakeDriver{state: driver.StateStopped}
	if _, err := NewOrchestrator(OrchestratorOptions{Driver: drv, EndpointOverride: "file:///etc/passwd"}); err == nil {
		t.Fatal("expected file:// endpoint override to be rejected")
	}
	if _, err := NewOrchestrator(OrchestratorOptions{Driver: drv, EndpointOverride: "10.8.0.2:9090"}); err == nil {
		t.Fatal("expected schemeless endpoint override to be rejected")
	}
}
