package dbconn

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"gstop/internal/config"
	"gstop/internal/dbcompat"
	"gstop/internal/logging"
)

var viewCompatDriverID atomic.Uint64

func TestViewCompatibilityDiscoveryRewritesAndCachesQueries(t *testing.T) {
	script := &viewCompatScript{catalog: instanceTimeCatalogRows("dbe_perf", "instance_time")}
	db := newViewCompatTestDB(t, script)
	query := "SELECT value FROM GS_INSTANCE_TIME WHERE stat_name = 'CPU_TIME'"

	if rows := db.Query(query); len(rows) != 1 || rows[0].Str(0) != "7" {
		t.Fatalf("first query rows=%v", rows)
	}
	if rows := db.Query(query); len(rows) != 1 || rows[0].Str(0) != "7" {
		t.Fatalf("second query rows=%v", rows)
	}

	probes, queries := script.snapshot()
	if probes != 1 {
		t.Fatalf("catalog probes=%d, want 1", probes)
	}
	want := "SELECT value FROM dbe_perf.instance_time WHERE stat_name = 'CPU_TIME'"
	if len(queries) != 2 || queries[0] != want || queries[1] != want {
		t.Fatalf("queries=%q want two %q", queries, want)
	}
	selection, ok := db.ViewProfile().Selection(dbcompat.ViewInstanceTime)
	if !ok || selection.Selected != "dbe_perf.instance_time" || !selection.Fallback {
		t.Fatalf("selection=%+v ok=%v", selection, ok)
	}
}

func TestViewCompatibilityConcurrentQueriesShareOneSuccessfulProbe(t *testing.T) {
	script := &viewCompatScript{catalog: instanceTimeCatalogRows("pg_catalog", "gs_instance_time")}
	db := newViewCompatTestDB(t, script)

	const workers = 12
	start := make(chan struct{})
	done := make(chan struct{}, workers)
	for i := 0; i < workers; i++ {
		go func() {
			<-start
			db.Query("SELECT value FROM GS_INSTANCE_TIME")
			done <- struct{}{}
		}()
	}
	close(start)
	for i := 0; i < workers; i++ {
		<-done
	}

	probes, queries := script.snapshot()
	if probes != 1 {
		t.Fatalf("catalog probes=%d, want 1", probes)
	}
	if len(queries) != workers {
		t.Fatalf("ordinary queries=%d, want %d", len(queries), workers)
	}
}

func TestViewCompatibilityTransientProbeFailureIsRetriedWithoutUnhealthyConnection(t *testing.T) {
	script := &viewCompatScript{
		catalog:       instanceTimeCatalogRows("dbe_perf", "instance_time"),
		probeFailures: 1,
	}
	db := newViewCompatTestDB(t, script)
	query := "SELECT value FROM GS_INSTANCE_TIME"

	if rows := db.Query(query); len(rows) != 1 {
		t.Fatalf("first query rows=%v", rows)
	}
	db.mu.Lock()
	healthyAfterProbeFailure := db.healthy
	detectedAfterProbeFailure := db.viewProfileDetected
	db.mu.Unlock()
	if !healthyAfterProbeFailure || detectedAfterProbeFailure {
		t.Fatalf("after failed probe healthy=%v detected=%v", healthyAfterProbeFailure, detectedAfterProbeFailure)
	}

	if rows := db.Query(query); len(rows) != 1 {
		t.Fatalf("second query rows=%v", rows)
	}
	probes, queries := script.snapshot()
	if probes != 2 {
		t.Fatalf("catalog probes=%d, want retry", probes)
	}
	want := []string{query, "SELECT value FROM dbe_perf.instance_time"}
	if len(queries) != len(want) || queries[0] != want[0] || queries[1] != want[1] {
		t.Fatalf("queries=%q want=%q", queries, want)
	}
}

func TestViewCompatibilityCatalogProbeUsesMetadataAndPrivilegeOnly(t *testing.T) {
	lower := strings.ToLower(viewCompatibilityCatalogQuery)
	for _, required := range []string{"pg_catalog.pg_namespace", "pg_catalog.pg_class", "pg_catalog.pg_attribute", "has_table_privilege"} {
		if !strings.Contains(lower, required) {
			t.Fatalf("catalog query missing %q: %s", required, viewCompatibilityCatalogQuery)
		}
	}
	for _, forbidden := range []string{"from gs_", "from pv_", "from dbe_perf."} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("catalog query selects optional relation via %q: %s", forbidden, viewCompatibilityCatalogQuery)
		}
	}
}

func instanceTimeCatalogRows(schema, name string) [][]driver.Value {
	return [][]driver.Value{
		{schema, name, "stat_name"},
		{schema, name, "value"},
	}
}

func newViewCompatTestDB(t *testing.T, script *viewCompatScript) *DB {
	t.Helper()
	driverName := fmt.Sprintf("gstop-view-compat-%d", viewCompatDriverID.Add(1))
	sql.Register(driverName, &viewCompatDriver{script: script})
	pool, err := sql.Open(driverName, "")
	if err != nil {
		t.Fatalf("open view compatibility test pool: %v", err)
	}
	pool.SetMaxOpenConns(maxPoolConns)
	pool.SetMaxIdleConns(maxPoolConns)

	db := New(config.FromMap(map[string]any{
		"main": map[string]any{"collect_timeout": 5.0},
	}), logging.New("view-compat-test", ""))
	db.mu.Lock()
	db.pool = pool
	db.healthy = true
	db.kind = dbcompat.KindGaussDB
	db.kindDetected = true
	db.mu.Unlock()
	t.Cleanup(db.Close)
	return db
}

type viewCompatScript struct {
	mu            sync.Mutex
	catalog       [][]driver.Value
	probeFailures int
	probes        int
	queries       []string
}

func (s *viewCompatScript) query(query string) (driver.Rows, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if query == viewCompatibilityCatalogQuery {
		s.probes++
		if s.probeFailures > 0 {
			s.probeFailures--
			return nil, errors.New("temporary catalog failure")
		}
		return &viewCompatRows{
			columns: []string{"nspname", "relname", "attname"},
			values:  s.catalog,
		}, nil
	}
	s.queries = append(s.queries, query)
	return &viewCompatRows{
		columns: []string{"value"},
		values:  [][]driver.Value{{int64(7)}},
	}, nil
}

func (s *viewCompatScript) snapshot() (int, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.probes, append([]string(nil), s.queries...)
}

type viewCompatDriver struct{ script *viewCompatScript }

func (d *viewCompatDriver) Open(string) (driver.Conn, error) {
	return &viewCompatConn{script: d.script}, nil
}

type viewCompatConn struct{ script *viewCompatScript }

func (*viewCompatConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare is not supported")
}
func (*viewCompatConn) Close() error { return nil }
func (*viewCompatConn) Begin() (driver.Tx, error) {
	return nil, errors.New("transactions are not supported")
}
func (c *viewCompatConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	return c.script.query(query)
}

type viewCompatRows struct {
	columns []string
	values  [][]driver.Value
	index   int
}

func (r *viewCompatRows) Columns() []string { return r.columns }
func (*viewCompatRows) Close() error        { return nil }
func (r *viewCompatRows) Next(dest []driver.Value) error {
	if r.index >= len(r.values) {
		return io.EOF
	}
	copy(dest, r.values[r.index])
	r.index++
	return nil
}
