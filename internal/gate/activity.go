package gate

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// WriteActivityStamp atomically writes unix epoch seconds to path so external
// reapers (such as EC2 7mi-idle-reap.timer) can detect idle workers reliably.
func WriteActivityStamp(path string, ts time.Time) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create activity dir %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".last-activity-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp activity stamp: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	content := strconv.FormatInt(ts.UTC().Unix(), 10) + "\n"
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("commit activity stamp %s: %w", path, err)
	}
	cleanup = false
	return nil
}

// StartActivityFlusher writes an initial boot timestamp immediately, then updates
// path on interval whenever gate.LastActivity() advances.
func StartActivityFlusher(ctx context.Context, g *Gate, path string, interval time.Duration, logger *slog.Logger) {
	if path == "" || g == nil {
		return
	}
	if interval <= 0 {
		interval = 30 * time.Second
	}
	lastWritten := time.Now().UTC()
	if err := WriteActivityStamp(path, lastWritten); err != nil && logger != nil {
		logger.Warn("activity_stamp_write_failed", "path", path, "err", err.Error())
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				active := g.LastActivity()
				if active.IsZero() || !active.After(lastWritten) {
					continue
				}
				if err := WriteActivityStamp(path, active); err != nil {
					if logger != nil {
						logger.Warn("activity_stamp_write_failed", "path", path, "err", err.Error())
					}
					continue
				}
				lastWritten = active
			}
		}
	}()
}
