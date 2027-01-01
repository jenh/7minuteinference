package gate

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWriteActivityStampAtomicAndParseable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "run", "last-activity")
	ts := time.Date(2027, 1, 1, 15, 30, 45, 0, time.UTC)

	if err := WriteActivityStamp(path, ts); err != nil {
		t.Fatalf("WriteActivityStamp() error: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error: %v", err)
	}
	got, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		t.Fatalf("invalid epoch stamp %q: %v", string(raw), err)
	}
	if got != ts.Unix() {
		t.Fatalf("stamp mismatch: got %d, want %d", got, ts.Unix())
	}

	// Overwrite with newer timestamp cleanly.
	ts2 := ts.Add(2 * time.Minute)
	if err := WriteActivityStamp(path, ts2); err != nil {
		t.Fatalf("second WriteActivityStamp() error: %v", err)
	}
	raw2, _ := os.ReadFile(path)
	got2, _ := strconv.ParseInt(strings.TrimSpace(string(raw2)), 10, 64)
	if got2 != ts2.Unix() {
		t.Fatalf("updated stamp mismatch: got %d, want %d", got2, ts2.Unix())
	}
}
