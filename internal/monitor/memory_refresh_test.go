package monitor

import (
	"context"
	"strings"
	"testing"
	"time"

	"gstop/internal/config"
	"gstop/internal/dbconn"
	"gstop/internal/health"
	"gstop/internal/logging"
)

func TestMemoryMonitorDefaultsToFiveSecondInterval(t *testing.T) {
	m := NewMemoryMonitor(Deps{Cfg: config.FromMap(map[string]any{})})
	if got := m.memInterval(); got != 5*time.Second {
		t.Fatalf("memInterval() = %s, want 5s", got)
	}
}

func memorySummaryFixture() []dbconn.Row {
	return []dbconn.Row{
		{"max_process_memory", float64(1000)}, {"process_used_memory", float64(400)},
		{"max_dynamic_memory", float64(700)}, {"dynamic_used_memory", float64(200)},
		{"max_shared_memory", float64(300)}, {"shared_used_memory", float64(100)},
	}
}

func TestMemoryRefreshSharesFractionalModuleTimeout(t *testing.T) {
	deps := safetyDeps(t)
	deps.Cfg = deps.Cfg.With("main.collect_timeout", 0.08)
	m := NewMemoryMonitor(deps)
	m.base.Init(0, 0, 120)
	m.queryContext = func(ctx context.Context, query string) []dbconn.Row {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(50 * time.Millisecond):
		}
		if query == memSummaryQuery {
			return memorySummaryFixture()
		}
		return []dbconn.Row{}
	}
	m.Refresh()
	if state := m.RefreshState(); state.Phase != RefreshTimeout || !state.LastSuccess.IsZero() {
		t.Fatalf("sequential collectors exceeded their shared 80ms budget without a timeout: %+v", state)
	}
}

func TestHiddenMemoryCollectsOnlyThrottledSummary(t *testing.T) {
	m := NewMemoryMonitor(safetyDeps(t))
	m.base.Init(0, 0, 120)
	m.SetVisible(false)
	calls := map[string]int{}
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		calls[query]++
		if query == memSummaryQuery {
			return memorySummaryFixture()
		}
		return []dbconn.Row{}
	}
	for range 2 {
		if err := m.RefreshWithContext(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(calls) != 1 || calls[memSummaryQuery] != 1 || len(m.GetPanels()[0].Value) != 1 {
		t.Fatalf("hidden dashboard queries=%v; want one summary and no contexts", calls)
	}
	m.SetVisible(true)
	m.deps.Health.UpdateCPUUsage(50)
	m.Refresh()
	if len(calls) != 1 {
		t.Fatal("visible dashboard ignored CPU gate")
	}
	m.deps.Health.UpdateCPUUsage(0)
	m.deps.Health.CommitMemoryRefresh("session_pga")
	m.deps.Health.CommitMemoryRefresh("db_dyn")
	for range 2 {
		if err := m.RefreshWithContext(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []string{memSummaryQuery, memDynamicQuery, memSessionQuery, memThreadQuery} {
		if calls[query] != 1 {
			t.Errorf("query %q ran %d times; collectors must not starve or bypass their intervals", query, calls[query])
		}
	}
}

func TestMemoryDetailFailureRetainsValuesAndRetriesWithoutFalseFreshness(t *testing.T) {
	m := NewMemoryMonitor(safetyDeps(t))
	m.base.Init(0, 0, 120)
	m.panels[2] = memPanel{title: memPanel2Title, value: [][]any{{"old-session", float64(42)}}}
	sessionAttempts := 0
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		switch query {
		case memSummaryQuery:
			return memorySummaryFixture()
		case memSessionQuery:
			sessionAttempts++
			if sessionAttempts == 1 {
				return nil
			}
		}
		return []dbconn.Row{}
	}
	if err := m.RefreshWithContext(context.Background()); err == nil {
		t.Fatal("failed detail query reported success")
	}
	if state := m.RefreshState(); state.Phase != RefreshError || !state.LastSuccess.IsZero() {
		t.Fatalf("failed detail collection appeared fresh: %+v", state)
	}
	if got := m.GetPanels()[2].Value; len(got) != 1 || got[0][0] != "old-session" {
		t.Fatalf("failed detail collection erased last valid values: %v", got)
	}
	if err := m.RefreshWithContext(context.Background()); err != nil || sessionAttempts != 2 {
		t.Fatalf("failed details consumed throttle: attempts=%d err=%v", sessionAttempts, err)
	}
	if state := m.RefreshState(); state.Phase != RefreshFresh || state.LastSuccess.IsZero() {
		t.Fatalf("successful retry did not publish freshness: %+v", state)
	}
}

func TestMissingMemoryUsageCannotBecomeFreshZero(t *testing.T) {
	m := NewMemoryMonitor(safetyDeps(t))
	m.queryContext = func(context.Context, string) []dbconn.Row {
		return []dbconn.Row{
			{"max_process_memory", float64(1000)},
			{"max_dynamic_memory", float64(700)},
			{"max_shared_memory", float64(300)},
		}
	}
	if err := m.RefreshWithContext(context.Background()); err == nil {
		t.Fatal("missing usage values were published as fresh zeros")
	}
}

func TestThreadMemoryQueryPinsParserColumnOrder(t *testing.T) {
	normalized := strings.Join(strings.Fields(memThreadQuery), " ")
	want := "SELECT threadid, tid, thrdtype, contextname, level, parent, totalsize, freesize, usedsize FROM GS_THREAD_MEMORY_CONTEXT;"
	if normalized != want {
		t.Fatalf("thread-memory query column contract:\n got: %s\nwant: %s", normalized, want)
	}
}

func TestMemoryMonitorRefreshHonorsDynamicMemoryHealthGate(t *testing.T) {
	cfg := config.FromMap(map[string]any{"main": map[string]any{
		"dynamic_mem_cpu_thresh": int64(50),
		"dynamic_mem_interval":   int64(60),
	}})
	logger := logging.New("memory-refresh-test", "")
	db := dbconn.New(cfg, logger)
	db.Cancel()
	defer db.Close()

	memHealth := health.New(cfg)
	memHealth.UpdateCPUUsage(100)
	m := NewMemoryMonitor(Deps{Cfg: cfg, DB: db, Logger: logger, Health: memHealth})
	m.panels[2] = memPanel{title: "stale session panel"}
	m.panels[3] = memPanel{title: "stale thread panel"}

	m.Refresh()

	if got := m.panels[2].title; got != "stale session panel" {
		t.Fatalf("CPU-gated session panel changed to %q", got)
	}
	if got := m.panels[3].title; got != "stale thread panel" {
		t.Fatalf("CPU-gated thread panel changed to %q", got)
	}
}
