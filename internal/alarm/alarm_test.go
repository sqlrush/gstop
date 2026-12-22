package alarm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gstop/internal/config"
)

func TestStartCreatesPrivateAlarmParent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "logs", "alarm.log")
	a := New(config.FromMap(map[string]any{"alarm": map[string]any{"alarm_file": path}}))
	if err := a.Start(); err != nil {
		t.Fatalf("start with missing parent: %v", err)
	}
	defer a.Stop()
	for _, name := range []string{filepath.Dir(path), path} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("new alarm path %s permissions = %v, want private", name, info.Mode())
		}
	}
}

func TestStartPreservesExistingAlarmFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "custom.log")
	if err := os.WriteFile(path, []byte("previous\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	a := New(config.FromMap(map[string]any{"alarm": map[string]any{"alarm_file": path}}))
	if err := a.Start(); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()
	if _, err := a.file.WriteString("new\n"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "previous\nnew\n" {
		t.Fatalf("configured file was not appended: %q", data)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("existing permissions changed: %v", info.Mode())
	}
}

func TestStartReportsUnusableAlarmParent(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(parent, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(parent, "alarm.log")
	a := New(config.FromMap(map[string]any{"alarm": map[string]any{"alarm_file": path}}))
	if err := a.Start(); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("want actionable alarm path error, got %v", err)
	}
}

func testAlarm(t *testing.T) (*Alarm, *time.Time) {
	t.Helper()
	cfg := config.FromMap(map[string]any{
		"alarm": map[string]any{
			"observation_window": int64(600),
			"report_thresh":      int64(3),
			"suppression_window": int64(600),
		},
	})
	clock := time.Unix(1_700_000_000, 0)
	a := New(cfg)
	a.now = func() time.Time { return clock }
	return a, &clock
}

func TestConsecutiveThreshold(t *testing.T) {
	a, clock := testAlarm(t)
	// First two occurrences within the window do not report.
	if a.ShouldReport("cpu", true) {
		t.Fatal("1st occurrence should not report")
	}
	*clock = clock.Add(1 * time.Second)
	if a.ShouldReport("cpu", true) {
		t.Fatal("2nd occurrence should not report")
	}
	*clock = clock.Add(1 * time.Second)
	if !a.ShouldReport("cpu", true) {
		t.Fatal("3rd occurrence should report (thresh=3)")
	}
	// After reporting, suppression window silences further occurrences.
	*clock = clock.Add(1 * time.Second)
	if a.ShouldReport("cpu", true) {
		t.Fatal("suppressed right after report")
	}
}

func TestObservationWindowExpiry(t *testing.T) {
	a, clock := testAlarm(t)
	a.ShouldReport("io", true) // t0
	*clock = clock.Add(601 * time.Second)
	// The t0 occurrence has aged past the 600s observation window, so this is
	// treated as the first fresh occurrence and must not report.
	if a.ShouldReport("io", true) {
		t.Fatal("stale occurrence should have been pruned")
	}
}

func TestNonConsecutiveReportsImmediately(t *testing.T) {
	a, clock := testAlarm(t)
	if !a.ShouldReport("stall", false) {
		t.Fatal("non-consecutive should report on first occurrence")
	}
	// but still suppressed within the suppression window
	*clock = clock.Add(10 * time.Second)
	if a.ShouldReport("stall", false) {
		t.Fatal("should be suppressed within window")
	}
	*clock = clock.Add(600 * time.Second)
	if !a.ShouldReport("stall", false) {
		t.Fatal("should report again after suppression window")
	}
}

func TestCleanExpiredKeys(t *testing.T) {
	a, clock := testAlarm(t)
	a.ShouldReport("k", false) // records lastReported
	*clock = clock.Add(1300 * time.Second)
	a.CleanExpiredKeys()
	a.mu.Lock()
	_, present := a.lastReported["k"]
	a.mu.Unlock()
	if present {
		t.Fatal("expired key should be cleaned")
	}
}
