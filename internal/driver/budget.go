package driver

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jenh/7minuteinference/internal/config"
)

// ErrBudgetExceeded is returned when starting a GPU worker would breach daily or monthly caps.
var ErrBudgetExceeded = errors.New("awake-hour budget cap exceeded")

// BudgetState persists awake-time accounting for wake-on-request drivers.
type BudgetState struct {
	Version             int        `json:"version"`
	DayKey              string     `json:"dayKey"`
	MonthKey            string     `json:"monthKey"`
	DailyAwakeSeconds   int64      `json:"dailyAwakeSeconds"`
	MonthlyAwakeSeconds int64      `json:"monthlyAwakeSeconds"`
	LastStartedAt       *time.Time `json:"lastStartedAt,omitempty"`
}

// LoadBudgetState loads budget state from path, or initializes an empty state if absent.
func LoadBudgetState(path string, now time.Time) (BudgetState, error) {
	now = now.UTC()
	st := BudgetState{
		Version:  1,
		DayKey:   dayKey(now),
		MonthKey: monthKey(now),
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return st, nil
		}
		return BudgetState{}, fmt.Errorf("read budget state %s: %w", path, err)
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return BudgetState{}, fmt.Errorf("parse budget state %s: %w", path, err)
	}
	st.Rollover(now)
	return st, nil
}

// Save writes budget state atomically with mode 0600.
func (s BudgetState) Save(path string) error {
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return fmt.Errorf("encode budget state: %w", err)
	}
	data = append(data, '\n')

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create budget dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".7mi-budget-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp budget file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// Rollover resets daily/monthly counters when the UTC day or month advances.
func (s *BudgetState) Rollover(now time.Time) {
	now = now.UTC()
	mk := monthKey(now)
	if s.MonthKey != mk {
		s.MonthKey = mk
		s.MonthlyAwakeSeconds = 0
		s.DayKey = dayKey(now)
		s.DailyAwakeSeconds = 0
		return
	}
	dk := dayKey(now)
	if s.DayKey != dk {
		s.DayKey = dk
		s.DailyAwakeSeconds = 0
	}
}

// EffectiveUsage returns current daily/monthly awake hours including any in-flight session.
func (s BudgetState) EffectiveUsage(now time.Time) (dailyHours, monthlyHours float64) {
	cp := s
	cp.Rollover(now)
	extra := int64(0)
	if cp.LastStartedAt != nil && now.After(*cp.LastStartedAt) {
		extra = int64(now.Sub(*cp.LastStartedAt).Seconds())
	}
	return float64(cp.DailyAwakeSeconds+extra) / 3600.0, float64(cp.MonthlyAwakeSeconds+extra) / 3600.0
}

// CanWake checks hard daily and monthly awake-hour budget caps before launching a Spot GPU.
func (s BudgetState) CanWake(budget config.BudgetConfig, now time.Time) error {
	daily, monthly := s.EffectiveUsage(now)
	if budget.MaxDailyAwakeHours > 0 && daily >= budget.MaxDailyAwakeHours {
		return fmt.Errorf("%w: daily usage %.2fh >= cap %.2fh", ErrBudgetExceeded, daily, budget.MaxDailyAwakeHours)
	}
	if budget.MaxMonthlyAwakeHours > 0 && monthly >= budget.MaxMonthlyAwakeHours {
		return fmt.Errorf("%w: monthly usage %.2fh >= cap %.2fh", ErrBudgetExceeded, monthly, budget.MaxMonthlyAwakeHours)
	}
	return nil
}

// ShouldAutoStop returns true when idleStopMinutes > 0 and the worker has been silent long enough.
func ShouldAutoStop(budget config.BudgetConfig, lastActivity, now time.Time) bool {
	if budget.IdleStopMinutes <= 0 || lastActivity.IsZero() {
		return false
	}
	return now.Sub(lastActivity) >= time.Duration(budget.IdleStopMinutes)*time.Minute
}

// RecordStart marks a worker session start.
func (s *BudgetState) RecordStart(now time.Time) {
	now = now.UTC()
	s.Rollover(now)
	s.LastStartedAt = &now
}

// RecordStop closes any active worker session and adds elapsed seconds to daily/monthly counters.
func (s *BudgetState) RecordStop(now time.Time) {
	now = now.UTC()
	s.Rollover(now)
	if s.LastStartedAt == nil {
		return
	}
	if now.After(*s.LastStartedAt) {
		elapsed := int64(now.Sub(*s.LastStartedAt).Seconds())
		s.DailyAwakeSeconds += elapsed
		s.MonthlyAwakeSeconds += elapsed
	}
	s.LastStartedAt = nil
}

func dayKey(t time.Time) string   { return t.UTC().Format("2006-01-02") }
func monthKey(t time.Time) string { return t.UTC().Format("2006-01") }
