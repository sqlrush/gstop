package monitor

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"

	"gstop/internal/config"
	"gstop/internal/dbconn"
	"gstop/internal/health"
	"gstop/internal/logging"
	"gstop/internal/model"
)

func safetyDeps(t *testing.T) Deps {
	t.Helper()
	cfg := config.FromMap(map[string]any{"main": map[string]any{
		"dynamic_mem_enable":     true,
		"dynamic_mem_interval":   int64(60),
		"dynamic_mem_cpu_thresh": int64(50),
	}})
	logger := logging.New("monitor-production-safety-test", "")
	db := dbconn.New(cfg, logger)
	t.Cleanup(db.Close)
	return Deps{Cfg: cfg, DB: db, Logger: logger, Health: health.New(cfg)}
}

func TestSessionMemoryHonorsIntervalAndRetainsLastSample(t *testing.T) {
	m := NewSessionMonitor(safetyDeps(t))
	memoryQueries := 0
	raw := make(dbconn.Row, 21)
	raw[0], raw[3] = int64(11), "session-11"
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		switch query {
		case sessionMemQuery:
			memoryQueries++
			return []dbconn.Row{{"session-11", float64(memoryQueries * 12)}}
		case sessionStatementQuery:
			return []dbconn.Row{}
		default:
			return []dbconn.Row{raw}
		}
	}
	for range 2 {
		if err := m.RefreshWithContext(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if memoryQueries != 1 || m.values[0].Get(model.SIdxPGA) != float64(12) {
		t.Fatalf("memory queries=%d, PGA=%v; want one sample retained at 12 MB", memoryQueries, m.values[0].Get(model.SIdxPGA))
	}
}

func TestSessionMemoryHonorsCPUThreshold(t *testing.T) {
	m := NewSessionMonitor(safetyDeps(t))
	m.deps.Health.UpdateCPUUsage(50)
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		if query == sessionMemQuery {
			t.Error("PGA collection ran at the configured CPU threshold")
		}
		return []dbconn.Row{}
	}
	if err := m.RefreshWithContext(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestSessionInvalidMemorySampleDoesNotConsumeGate(t *testing.T) {
	m := NewSessionMonitor(safetyDeps(t))
	attempts := 0
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		if query != sessionMemQuery {
			return []dbconn.Row{}
		}
		attempts++
		if attempts == 1 {
			return []dbconn.Row{{"123", "invalid"}}
		}
		return []dbconn.Row{{"123", float64(12)}}
	}
	if err := m.RefreshWithContext(context.Background()); err == nil {
		t.Fatal("invalid PGA was published as a successful sample")
	}
	if err := m.RefreshWithContext(context.Background()); err != nil || attempts != 2 {
		t.Fatalf("failed sample consumed memory gate: attempts=%d err=%v", attempts, err)
	}
}

func TestDBDynamicMemoryHonorsIntervalAndRetainsLastSample(t *testing.T) {
	m := NewDBMonitor(safetyDeps(t))
	m.items = []string{"", "", "time", "MB dyn"}
	m.methods = []string{"", "", "", "dyn"}
	m.osMethods = []string{"", "", "", ""}
	memoryQueries := 0
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		memoryQueries++
		return []dbconn.Row{{float64(memoryQueries * 42)}}
	}
	for range 2 {
		if err := m.RefreshWithContext(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if memoryQueries != 1 || m.values[3] != "42" {
		t.Fatalf("dynamic queries=%d, value=%q; want one sample retained at 42 MB", memoryQueries, m.values[3])
	}
}

func TestDBInvalidDynamicMemoryDoesNotConsumeGate(t *testing.T) {
	m := NewDBMonitor(safetyDeps(t))
	m.items = []string{"", "", "time", "MB dyn"}
	m.methods = []string{"", "", "", "dyn"}
	m.osMethods = []string{"", "", "", ""}
	m.values = []string{"", "", "", "42"}
	attempts := 0
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		attempts++
		if attempts == 1 {
			return []dbconn.Row{}
		}
		return []dbconn.Row{{float64(84)}}
	}
	if err := m.RefreshWithContext(context.Background()); err == nil || m.values[3] != "42" {
		t.Fatalf("empty dynamic-memory result was published: value=%q err=%v", m.values[3], err)
	}
	if err := m.RefreshWithContext(context.Background()); err != nil || attempts != 2 || m.values[3] != "84" {
		t.Fatalf("failed sample consumed dynamic gate: attempts=%d value=%q err=%v", attempts, m.values[3], err)
	}
}

func TestEmptyPlanCacheAggregateIsValidZero(t *testing.T) {
	m := NewDBMonitor(safetyDeps(t))
	m.items = []string{"", "", "time", "MB pcache"}
	m.methods = []string{"", "", "", "pcache"}
	m.osMethods = []string{"", "", "", ""}
	m.queryContext = func(context.Context, string) []dbconn.Row { return []dbconn.Row{{nil}} }
	if err := m.RefreshWithContext(context.Background()); err != nil || m.values[3] != "0" {
		t.Fatalf("SUM over an empty plan cache must produce valid zero: values=%v err=%v", m.values, err)
	}
}

func TestSelectedSessionUsesLastDisplayedIdentityAfterRefreshPublication(t *testing.T) {
	row := make(model.SessionRow, model.SessionRowLen)
	row[model.SIdxPID], row[model.SIdxSessionID] = int64(11), "session-11"
	m := NewSessionMonitor(Deps{})
	m.base.Init(0, 0, 40)
	m.items, m.widths = []string{"PID"}, []int{10}
	m.values = []model.SessionRow{row}
	screen := tcell.NewSimulationScreen("UTF-8")
	if err := screen.Init(); err != nil {
		t.Fatal(err)
	}
	defer screen.Fini()
	screen.SetSize(40, 40)
	m.Draw(screen)

	replacement := append(model.SessionRow(nil), row...)
	replacement[model.SIdxPID], replacement[model.SIdxSessionID] = int64(22), "session-22"
	m.values = []model.SessionRow{replacement}
	selected, ok := m.selectedSessionRow(1)
	if !ok || selected.Get(model.SIdxPID) != int64(11) {
		t.Fatalf("displayed PID 11 resolved to %v after background publication", selected)
	}
	m.BeginSelection()
	m.Draw(screen)
	if got, _, _, _ := screen.GetContent(0, 1); got != '1' {
		t.Fatalf("selection redraw replaced the frozen displayed PID: %q", got)
	}
	m.EndSelection()
	m.Draw(screen)
	if got, _, _, _ := screen.GetContent(0, 1); got != '2' {
		t.Fatalf("leaving selection did not reveal the latest publication: %q", got)
	}
}

func TestUnknownMaxConnectionsDoesNotDisplayZeroPercent(t *testing.T) {
	m := &InstanceMonitor{}
	values := []string{"", "17", ""}
	m.setConnection(2, values)
	if values[2] != "N/A(17/?)" {
		t.Fatalf("missing capacity displayed as %q, want N/A(17/?)", values[2])
	}
}

func TestFailedStartupConnectionCapacityRecoversOnRefresh(t *testing.T) {
	m := NewInstanceMonitor(safetyDeps(t))
	m.items, m.methods = []string{"unused", "SN", "CONNECTION(c/m)"}, []string{"", "sessions", ""}
	attempts := 0
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		if query == getMaxConnectionsSQL {
			attempts++
			if attempts == 1 {
				return nil
			}
			return []dbconn.Row{{int64(100)}}
		}
		return []dbconn.Row{{int64(17), int64(1), int64(1), int64(0), int64(16)}}
	}
	m.initMaxConnections()
	for range 2 {
		if err := m.RefreshWithContext(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if attempts != 2 || m.MonitorValues()[2] != "17.0%(17/100)" {
		t.Fatalf("attempts=%d connection=%q; failed startup capacity did not recover", attempts, m.MonitorValues()[2])
	}
}

func TestConnectionCapacityRetryIsBoundedWhileOtherCellsRefresh(t *testing.T) {
	m := NewInstanceMonitor(safetyDeps(t))
	m.items, m.methods = []string{"unused", "SN", "CONNECTION(c/m)"}, []string{"", "sessions", ""}
	attempts := 0
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		if query == getMaxConnectionsSQL {
			attempts++
			return nil
		}
		return []dbconn.Row{{int64(17), int64(1), int64(1), int64(0), int64(16)}}
	}
	for range 3 {
		if err := m.RefreshWithContext(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if attempts != 1 || m.MonitorValues()[1] != "17" || m.MonitorValues()[2] != "N/A(17/?)" {
		t.Fatalf("attempts=%d values=%v; missing capacity must not block other metrics or be probed on every cycle", attempts, m.MonitorValues())
	}
	m.lastConnectionAttempt = time.Now().Add(-31 * time.Second)
	if err := m.RefreshWithContext(context.Background()); err != nil || attempts != 2 {
		t.Fatalf("capacity probe did not retry after its cadence: attempts=%d err=%v", attempts, err)
	}
}

func TestConnectionCapacityRetryCancellationCannotPublishFreshValues(t *testing.T) {
	m := NewInstanceMonitor(safetyDeps(t))
	m.items, m.methods = []string{"unused", "SN", "CONNECTION(c/m)"}, []string{"", "sessions", ""}
	m.values = []string{"0", "10", "N/A(10/?)"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		if query == getMaxConnectionsSQL {
			cancel()
			return nil
		}
		return []dbconn.Row{{int64(17), int64(1), int64(1), int64(0), int64(16)}}
	}
	if err := m.RefreshWithContext(ctx); err == nil || m.MonitorValues()[1] != "10" {
		t.Fatalf("canceled capacity probe published a fresh cycle: values=%v err=%v", m.MonitorValues(), err)
	}
}

func TestFailedStartupDiskDiscoveryRecoversOnRefresh(t *testing.T) {
	m := NewOSMonitor(safetyDeps(t))
	m.ioStartOnce.Do(func() {}) // This test exercises synchronous /proc collection.
	m.items, m.valueTypes = []string{"%CPU", "r/s", "MEM"}, []string{"CPU", "IO", "MEM"}
	m.buildCommands()
	probes := 0
	m.runContext = func(_ context.Context, command string, _ bool) (string, bool) {
		switch {
		case strings.HasPrefix(command, "ps -ux"):
			probes++
			return t.TempDir(), true
		case strings.HasPrefix(command, "df -P"):
			return "/dev/sda1", true
		case command == "lsblk -nl -o NAME,TYPE,PKNAME":
			return "sda disk\nsda1 part sda", true
		case strings.Contains(command, "/proc/diskstats"):
			return "8 0 sda 1 0 8 0 2 0 16 0", true
		case strings.Contains(command, "/proc/stat"):
			return "cpu 1 0 2 50 0 0 0", true
		default:
			return "12", true
		}
	}
	for range 2 {
		if err := m.RefreshWithContext(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if probes != 1 || len(m.physicalDevices) != 1 || m.physicalDevices[0] != "sda" || m.MonitorValues()[2] != "12.0" {
		t.Fatalf("probes=%d devices=%v values=%v; discovery failed to recover", probes, m.physicalDevices, m.MonitorValues())
	}
}

func terminationRow(pid int64, sid, user, database string) model.SessionRow {
	row := make(model.SessionRow, model.SessionRowLen)
	row[model.SIdxPID], row[model.SIdxSessionID] = pid, sid
	row[model.SIdxUser], row[model.SIdxDatabase] = user, database
	row[model.SIdxSQLID] = int64(77)
	return row
}

func TestTerminateRechecksDisplayedIdentityInSameStatement(t *testing.T) {
	m := NewSessionMonitor(safetyDeps(t))
	m.deps.Cfg = config.FromMap(map[string]any{"main": map[string]any{"support_terminate": true}})
	issued := ""
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		issued = query
		return []dbconn.Row{{true}}
	}
	if !m.terminateSessionRows([]model.SessionRow{terminationRow(11, "123", "app'user", "prod")}, 0) {
		t.Fatal("matching session was not terminated")
	}
	for _, want := range []string{
		"pg_terminate_session(pid, sessionid)", "pid = 11", "sessionid::text = E'123'",
		"usename = E'app''user'", "datname = E'prod'",
	} {
		if !strings.Contains(issued, want) {
			t.Errorf("termination did not guard %q: %s", want, issued)
		}
	}
	m.queryContext = func(context.Context, string) []dbconn.Row { return []dbconn.Row{} }
	if m.terminateSessionRows([]model.SessionRow{terminationRow(11, "123", "app'user", "prod")}, 0) {
		t.Fatal("vanished or changed identity reported successful termination")
	}
}

func TestTerminateDefaultsDisabledAndRejectsIncompleteIdentity(t *testing.T) {
	m := NewSessionMonitor(safetyDeps(t))
	m.queryContext = func(context.Context, string) []dbconn.Row {
		t.Fatal("unsafe termination reached the database")
		return nil
	}
	if m.terminateSessionRows([]model.SessionRow{terminationRow(11, "123", "app", "prod")}, 0) {
		t.Fatal("termination was enabled by default")
	}
	m.deps.Cfg = config.FromMap(map[string]any{"main": map[string]any{"support_terminate": true}})
	for _, row := range []model.SessionRow{
		terminationRow(11, "0", "app", "prod"),
		terminationRow(11, "123", "", "prod"),
		terminationRow(0, "123", "app", "prod"),
	} {
		if m.terminateSessionRows([]model.SessionRow{row}, 0) {
			t.Fatal("incomplete identity was terminated")
		}
	}
}

func TestTerminationIdentityQuotesBackslashIndependentlyOfSQLStringMode(t *testing.T) {
	predicate, ok := sessionIdentityPredicate(terminationRow(11, "123", `app\'user`, "prod"))
	if !ok || !strings.Contains(predicate, `usename = E'app\\''user'`) {
		t.Fatalf("backslash-containing identity lacks a mode-independent escaped literal: %s", predicate)
	}
}

func TestSameSQLTerminationUsesFrozenIdentities(t *testing.T) {
	m := NewSessionMonitor(safetyDeps(t))
	m.deps.Cfg = config.FromMap(map[string]any{"main": map[string]any{"support_terminate": true}})
	m.values = []model.SessionRow{
		terminationRow(11, "123", "app", "prod"),
		terminationRow(22, "456", "app", "prod"),
	}
	m.BeginSelection()
	m.values = []model.SessionRow{terminationRow(33, "789", "app", "prod")}
	rows := m.sessionsWithSQLID(77)
	if len(rows) != 2 || rows[0].Get(model.SIdxPID) != int64(11) || rows[1].Get(model.SIdxPID) != int64(22) {
		t.Fatalf("same-SQL target list changed after selection: %v", rows)
	}
	var issued string
	m.queryContext = func(_ context.Context, query string) []dbconn.Row {
		issued = query
		return []dbconn.Row{{true}, {true}}
	}
	if !m.terminateSessionRows(rows, 77) || !strings.Contains(issued, "unique_sql_id = 77") || strings.Contains(issued, "pid = 33") {
		t.Fatalf("bulk termination was not bound to frozen SQL identities: %s", issued)
	}
}

func TestDiskDiscoveryRetriesAreBoundedWithoutLosingOtherMetrics(t *testing.T) {
	m := NewOSMonitor(safetyDeps(t))
	m.items, m.valueTypes = []string{"r/s", "MEM"}, []string{"IO", "MEM"}
	m.buildCommands()
	probes := 0
	m.runContext = func(_ context.Context, command string, _ bool) (string, bool) {
		if strings.HasPrefix(command, "ps -ux") {
			probes++
			return "", false
		}
		return "12", true
	}
	for range 3 {
		if err := m.RefreshWithContext(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if probes != 1 || m.MonitorValues()[0] != "N/A" || m.MonitorValues()[1] != "12.0" {
		t.Fatalf("probes=%d values=%v; missing disk suppressed valid metrics or retried without a bound", probes, m.MonitorValues())
	}
	m.lastDiskDiscovery = time.Now().Add(-31 * time.Second)
	if err := m.RefreshWithContext(context.Background()); err != nil || probes != 2 {
		t.Fatalf("disk discovery did not retry after its cadence: probes=%d err=%v", probes, err)
	}
}

func TestDaemonSkipsHiddenMemoryAndPrimaryNodeProbes(t *testing.T) {
	deps := safetyDeps(t)
	deps.Cfg = config.FromMap(map[string]any{"main": map[string]any{
		"daemon": true, "dynamic_mem_enable": true,
	}})
	db := NewDBMonitor(deps)
	db.items = []string{"", "", "time", "PRI", "MB dyn", "MB pcache"}
	db.methods = []string{"", "", "", "", "dynamic", "pcache"}
	db.osMethods = []string{"", "", "", "cm_ctl primary probe", "", ""}
	db.dbInfo = model.NewDBInfo()
	db.dbInfo.SetSnapshot(model.DBInfoSnapshot{Role: "primary"})
	db.queryContext = func(context.Context, string) []dbconn.Row {
		t.Error("daemon ran a hidden memory query")
		return []dbconn.Row{{float64(0)}}
	}
	db.runContext = func(context.Context, string, bool) (string, bool) {
		t.Error("daemon ran the hidden primary-node probe")
		return "", false
	}
	if err := db.RefreshWithContext(context.Background()); err != nil {
		t.Fatal(err)
	}
	if db.MonitorValues()[3] != "N/A" || db.dbInfo.Snapshot().Role != "unknown" {
		t.Fatalf("skipped role probe left misleading metadata: values=%v metadata=%+v", db.MonitorValues(), db.dbInfo.Snapshot())
	}
	session := NewSessionMonitor(deps)
	session.queryContext = func(_ context.Context, query string) []dbconn.Row {
		if query == sessionMemQuery {
			t.Error("daemon ran the hidden PGA query")
		}
		return []dbconn.Row{}
	}
	if err := session.RefreshWithContext(context.Background()); err != nil {
		t.Fatal(err)
	}
}
