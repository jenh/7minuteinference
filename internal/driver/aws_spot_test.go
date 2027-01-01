package driver

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/jenh/7minuteinference/internal/config"
)

type fakeEC2 struct {
	workers      []WorkerInstance
	launchCalls  int
	lastOnDemand bool
	launchErr    error
	terminated   []string
}

func (f *fakeEC2) FindWorkers(_ context.Context, _ string) ([]WorkerInstance, error) {
	return f.workers, nil
}

func (f *fakeEC2) LaunchSpotWorker(_ context.Context, _ AWSSpotConfig, useOnDemand bool) (WorkerInstance, error) {
	f.launchCalls++
	f.lastOnDemand = useOnDemand
	if f.launchErr != nil {
		return WorkerInstance{}, f.launchErr
	}
	inst := WorkerInstance{InstanceID: "i-0123456789abcdef0", State: "pending", PublicIP: "203.0.113.42"}
	f.workers = []WorkerInstance{inst}
	return inst, nil
}

func (f *fakeEC2) TerminateWorkers(_ context.Context, _ string, ids []string) error {
	f.terminated = append(f.terminated, ids...)
	f.workers = nil
	return nil
}

func TestBudgetGuardAndRollover(t *testing.T) {
	t0 := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "budget.json")
	st, err := LoadBudgetState(path, t0)
	if err != nil {
		t.Fatalf("LoadBudgetState() error: %v", err)
	}
	budget := config.BudgetConfig{IdleStopMinutes: 15, MaxDailyAwakeHours: 2, MaxMonthlyAwakeHours: 10}

	st.RecordStart(t0)
	st.RecordStop(t0.Add(2 * time.Hour))
	if err := st.Save(path); err != nil {
		t.Fatalf("Save() error: %v", err)
	}
	if err := st.CanWake(budget, t0.Add(3*time.Hour)); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded for daily cap, got: %v", err)
	}

	// Next day resets daily counter while keeping monthly counter.
	nextDay := t0.Add(24 * time.Hour)
	if err := st.CanWake(budget, nextDay); err != nil {
		t.Fatalf("expected daily cap reset next day, got: %v", err)
	}
	daily, monthly := st.EffectiveUsage(nextDay)
	if daily != 0 || monthly != 2 {
		t.Fatalf("unexpected day rollover usage: daily=%.2f monthly=%.2f", daily, monthly)
	}

	// Next month (Jan 2027) resets both daily and monthly counters.
	nextMonth := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	daily, monthly = st.EffectiveUsage(nextMonth)
	if daily != 0 || monthly != 0 {
		t.Fatalf("unexpected month rollover usage: daily=%.2f monthly=%.2f", daily, monthly)
	}

	if !ShouldAutoStop(budget, t0, t0.Add(15*time.Minute)) {
		t.Fatal("expected ShouldAutoStop=true after 15m idle")
	}
	if ShouldAutoStop(budget, t0, t0.Add(5*time.Minute)) {
		t.Fatal("expected ShouldAutoStop=false after 5m idle")
	}
}

func TestAWSSpotDriverLifecycleAndBudgetEnforcement(t *testing.T) {
	t0 := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	ec2 := &fakeEC2{}
	spotCfg := DefaultAWSSpotConfig()
	spotCfg.ModelBucket = "my-7mi-models"
	spotCfg.LaunchTemplateID = "lt-0123456789abcdef0"
	spotCfg.BudgetStatePath = filepath.Join(t.TempDir(), "aws-budget.json")

	budget := config.BudgetConfig{IdleStopMinutes: 15, MaxDailyAwakeHours: 1, MaxMonthlyAwakeHours: 10}
	drv, err := NewAWSSpotDriver(spotCfg, budget, ec2)
	if err != nil {
		t.Fatalf("NewAWSSpotDriver() error: %v", err)
	}
	drv.now = func() time.Time { return t0 }

	st, err := drv.Status(context.Background())
	if err != nil || st.State != StateStopped {
		t.Fatalf("expected stopped status, got (%+v, %v)", st, err)
	}

	// First Up launches Spot worker (never on-demand).
	if err := drv.Up(context.Background()); err != nil {
		t.Fatalf("Up() error: %v", err)
	}
	if ec2.launchCalls != 1 || ec2.lastOnDemand {
		t.Fatalf("expected 1 Spot launch, got calls=%d onDemand=%t", ec2.launchCalls, ec2.lastOnDemand)
	}

	// Duplicate Up while running is a no-op.
	if err := drv.Up(context.Background()); err != nil {
		t.Fatalf("second Up() error: %v", err)
	}
	if ec2.launchCalls != 1 {
		t.Fatalf("duplicate Up() launched another worker: calls=%d", ec2.launchCalls)
	}

	// Advance 90m and terminate via Down -> exceeds 1h daily cap.
	drv.now = func() time.Time { return t0.Add(90 * time.Minute) }
	if err := drv.Down(context.Background()); err != nil {
		t.Fatalf("Down() error: %v", err)
	}
	if len(ec2.terminated) != 1 || ec2.terminated[0] != "i-0123456789abcdef0" {
		t.Fatalf("expected worker terminated, got %v", ec2.terminated)
	}

	// Next Up the same day is blocked by hard budget cap.
	if err := drv.Up(context.Background()); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected budget cap to block Up(), got: %v", err)
	}
	if ec2.launchCalls != 1 {
		t.Fatalf("budget-blocked Up() must not call EC2")
	}
}

func TestAWSSpotDriverSyncBudgetClosesStaleSession(t *testing.T) {
	t0 := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	ec2 := &fakeEC2{}
	spotCfg := DefaultAWSSpotConfig()
	spotCfg.ModelBucket = "my-7mi-models"
	spotCfg.LaunchTemplateID = "lt-0123456789abcdef0"
	spotCfg.BudgetStatePath = filepath.Join(t.TempDir(), "aws-budget.json")

	budget := config.BudgetConfig{IdleStopMinutes: 15, MaxDailyAwakeHours: 4, MaxMonthlyAwakeHours: 40}
	drv, err := NewAWSSpotDriver(spotCfg, budget, ec2)
	if err != nil {
		t.Fatalf("NewAWSSpotDriver() error: %v", err)
	}
	drv.now = func() time.Time { return t0 }

	if err := drv.Up(context.Background()); err != nil {
		t.Fatalf("Up() error: %v", err)
	}

	// Simulate worker self-terminating or Spot reclamation externally.
	ec2.workers = nil
	drv.now = func() time.Time { return t0.Add(30 * time.Minute) }

	st, closed, err := drv.SyncBudget(context.Background())
	if err != nil {
		t.Fatalf("SyncBudget() error: %v", err)
	}
	if !closed || st.LastStartedAt != nil {
		t.Fatalf("expected stale session closed, got closed=%t state=%+v", closed, st)
	}
	daily, _ := st.EffectiveUsage(t0.Add(30 * time.Minute))
	if daily < 0.49 || daily > 0.51 {
		t.Fatalf("expected ~0.50h recorded, got %.2fh", daily)
	}
}
