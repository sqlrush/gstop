package monitor

import (
	"context"
	"testing"
	"time"

	"gstop/internal/config"
	"gstop/internal/dbconn"
)

func TestDaemonMissingUptimeProcessDoesNotBlockBusySamples(t *testing.T) {
	deps := safetyDeps(t)
	deps.Cfg = config.FromMap(map[string]any{"main": map[string]any{"daemon": true}})
	m := NewDBMonitor(deps)
	m.items = []string{"GaussDB", "", "time", "d", "PRI", "MB dyn", "MB pcache", "db%", "WTR%"}
	m.methods = []string{"", "", "", "", "", "", "", "busy sample", ""}
	m.osMethods = []string{"", "", "", "missing gaussdb uptime process", "", "", "", "nproc", ""}
	m.lastBusy = make([]busyResult, len(m.items))
	m.version, m.user = "test version", "operator"
	start := time.Unix(100, 0)
	samples, uptimeCalls := 0, 0
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		if query != "busy sample" {
			t.Fatalf("unexpected query: %s", query)
		}
		samples++
		if samples == 1 {
			return []dbconn.Row{{float64(100_000), float64(200_000), start}}
		}
		return []dbconn.Row{{float64(1_100_000), float64(2_200_000), start.Add(time.Second)}}
	}
	m.runContext = func(_ context.Context, command string, _ bool) (string, bool) {
		if command == "missing gaussdb uptime process" {
			uptimeCalls++
			return "", false
		}
		if command != "nproc" {
			t.Fatalf("unexpected command: %s", command)
		}
		return "2", true
	}
	for range 2 {
		if err := m.RefreshWithContext(context.Background()); err != nil {
			t.Fatalf("unused uptime probe blocked daemon busy collection: %v", err)
		}
	}
	values := m.MonitorValues()
	if uptimeCalls != 0 || samples != 2 || values[7] != "50.0" || values[8] != "50.0" {
		t.Fatalf("uptime calls=%d busy samples=%d values=%v; want no uptime probe and valid 50%% busy/wait deltas", uptimeCalls, samples, values)
	}
}
