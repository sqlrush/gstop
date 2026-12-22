package dbconn

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// These are the callers' SQL shapes, kept independent of the cache's matcher.
const cacheTestSessionSQL = `SELECT unique_sql_id, SUM(n_calls), SUM(n_soft_parse) FROM dbe_perf.statement GROUP BY unique_sql_id;`
const cacheTestPlanSQL = `SELECT unique_sql_id, SUM(n_calls), SUM(db_time), SUM(cpu_time)
FROM dbe_perf.statement
WHERE query !~* '^\s*(start transaction|begin|commit|end)\s*;?\s*$'
GROUP BY unique_sql_id;`
const cacheTestHealthSQL = `SELECT unique_sql_id, current_database(), user_name,
SUM(n_calls), SUM(db_time), MAX(query)
FROM dbe_perf.statement
WHERE query !~* '^\s*(start transaction|begin|commit|end)\s*;?\s*$'
GROUP BY unique_sql_id, user_name;`

// Columns: id, database, user, included by transaction filter, calls, soft
// parses, DB time, CPU time, and database-computed MAX(query).
func cacheTestSnapshot() []Row {
	return []Row{
		{int64(7), "app", "alice", true, []byte("9007199254740993"), int64(2), []byte("10000000000000000001"), int64(12), []byte("select z")},
		{int64(7), "app", "bob", true, int64(3), int64(4), int64(30), int64(18), "select a"},
		{int64(7), "app", "alice", false, int64(5), int64(6), int64(50), int64(20), "begin"},
		{int64(7), "app", "alice", nil, int64(7), int64(8), int64(70), int64(28), nil},
		{int64(8), "app", "bob", false, int64(11), int64(12), int64(110), int64(44), "commit"},
		{int64(9), "app", "carol", nil, int64(13), int64(14), int64(130), int64(52), nil},
		{nil, "app", nil, true, nil, nil, nil, nil, "select null_id"},
	}
}

func TestStatementCacheProjectsOneSnapshotForAllCallers(t *testing.T) {
	var cache statementCache
	loads := 0
	load := func(_ context.Context, query string) []Row {
		loads++
		if !strings.Contains(query, "GROUP BY unique_sql_id, user_name") ||
			!strings.Contains(query, "SUM(n_soft_parse)") ||
			!strings.Contains(query, "MAX(query)") || strings.Contains(query, "WHERE") {
			t.Errorf("loader received SQL that cannot preserve all projections: %s", query)
		}
		return cacheTestSnapshot()
	}
	cases := []struct {
		name  string
		query string
		want  []Row
	}{
		{"session", cacheTestSessionSQL, []Row{
			{int64(7), int64(9007199254741008), int64(20)},
			{int64(8), int64(11), int64(12)},
			{int64(9), int64(13), int64(14)},
			{nil, nil, nil},
		}},
		{"plan", cacheTestPlanSQL, []Row{
			{int64(7), int64(9007199254740996), "10000000000000000031", int64(30)},
			{nil, nil, nil, nil},
		}},
		{"health", cacheTestHealthSQL, []Row{
			{int64(7), "app", "alice", []byte("9007199254740993"), []byte("10000000000000000001"), []byte("select z")},
			{int64(7), "app", "bob", int64(3), int64(30), "select a"},
			{nil, "app", nil, nil, nil, "select null_id"},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, handled := cache.query(context.Background(), tc.query, time.Minute, load)
			if !handled || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("query = (%#v, %v), want (%#v, true)", got, handled, tc.want)
			}
		})
	}
	if loads != 1 {
		t.Fatalf("full aggregations = %d, want one shared snapshot", loads)
	}
}

func TestStatementCacheMatchesOnlyKnownSQL(t *testing.T) {
	cases := []struct {
		name    string
		query   string
		handled bool
	}{
		{"session token whitespace", " \n select\tUNIQUE_SQL_ID , sum ( N_CALLS ) , Sum(n_soft_parse)\nFROM DBE_PERF.STATEMENT group BY UNIQUE_SQL_ID \t", true},
		{"plan case", strings.ReplaceAll(cacheTestPlanSQL, "SELECT", "select"), true},
		{"health whitespace", strings.ReplaceAll(cacheTestHealthSQL, "\n", " \t\n"), true},
		{"detail lookup", "SELECT query FROM dbe_perf.statement WHERE unique_sql_id = 7", false},
		{"different aggregation", "SELECT unique_sql_id, SUM(n_calls) FROM dbe_perf.statement GROUP BY unique_sql_id", false},
		{"additional predicate", strings.Replace(cacheTestPlanSQL, "GROUP BY", "AND n_calls > 10 GROUP BY", 1), false},
		{"literal whitespace", strings.Replace(cacheTestPlanSQL, "start transaction", "start  transaction", 1), false},
		{"literal regex case", strings.Replace(cacheTestPlanSQL, `\s`, `\S`, 1), false},
		{"quoted identifiers", strings.Replace(cacheTestSessionSQL, "unique_sql_id", `"UNIQUE_SQL_ID"`, 1), false},
		{"second statement", cacheTestSessionSQL + " SELECT 1", false},
		{"missing token boundary", strings.Replace(cacheTestSessionSQL, "SELECT unique_sql_id", "SELECTunique_sql_id", 1), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cache statementCache
			loads := 0
			rows, handled := cache.query(context.Background(), tc.query, time.Minute, func(context.Context, string) []Row {
				loads++
				return []Row{}
			})
			if handled != tc.handled {
				t.Fatalf("handled = %v, want %v", handled, tc.handled)
			}
			if !tc.handled && (loads != 0 || rows != nil) {
				t.Fatalf("unrelated SQL loaded %d times and returned %#v", loads, rows)
			}
			if tc.handled && (loads != 1 || rows == nil || len(rows) != 0) {
				t.Fatalf("known empty query loaded %d times and returned %#v", loads, rows)
			}
		})
	}
}

func TestStatementCachePreservesIDGroups(t *testing.T) {
	var cache statementCache
	rows, handled := cache.query(context.Background(), cacheTestSessionSQL, time.Minute, func(context.Context, string) []Row {
		return []Row{
			{1, "app", "alice", true, int64(1), nil, nil, nil, "select 1"},
			{2, "app", "alice", true, int64(2), nil, nil, nil, "select 2"},
			{int64(9007199254740992), "app", "alice", true, int64(3), nil, nil, nil, "select 3"},
			{int64(9007199254740993), "app", "alice", true, int64(4), nil, nil, nil, "select 4"},
			{nil, "app", "alice", true, int64(5), nil, nil, nil, "select 5"},
			{int64(0), "app", "alice", true, int64(6), nil, nil, nil, "select 6"},
		}
	})
	want := []Row{
		{1, int64(1), nil},
		{2, int64(2), nil},
		{int64(9007199254740992), int64(3), nil},
		{int64(9007199254740993), int64(4), nil},
		{nil, int64(5), nil},
		{int64(0), int64(6), nil},
	}
	if !handled || !reflect.DeepEqual(rows, want) {
		t.Fatalf("ID groups = (%#v, %v), want (%#v, true)", rows, handled, want)
	}
}

func TestStatementCacheSnapshotCannotBeMutatedByLoaderOrCaller(t *testing.T) {
	var cache statementCache
	source := cacheTestSnapshot()
	load := func(context.Context, string) []Row { return source }
	first, _ := cache.query(context.Background(), cacheTestHealthSQL, time.Minute, load)
	if len(first) == 0 {
		t.Fatal("missing health snapshot")
	}
	source[0][2] = "changed by loader"
	source[0][4].([]byte)[0] = '1'
	source[0][8].([]byte)[0] = 'X'
	first[0][2] = "changed by caller"
	first[0][3].([]byte)[1] = '2'
	first[0][4].([]byte)[1] = '2'
	first[0][5].([]byte)[1] = 'Y'
	again, _ := cache.query(context.Background(), cacheTestHealthSQL, time.Minute, load)
	want := Row{int64(7), "app", "alice", []byte("9007199254740993"), []byte("10000000000000000001"), []byte("select z")}
	if len(again) == 0 || !reflect.DeepEqual(again[0], want) {
		t.Fatalf("cached snapshot changed: %#v, want first row %#v", again, want)
	}
}

func TestStatementCacheRetriesFailuresAndCachesEmptySuccess(t *testing.T) {
	var cache statementCache
	loads := 0
	load := func(context.Context, string) []Row {
		loads++
		if loads == 1 {
			return nil
		}
		return []Row{}
	}
	if rows, handled := cache.query(context.Background(), cacheTestSessionSQL, time.Minute, load); rows != nil || !handled {
		t.Fatalf("failed load = (%#v, %v), want (nil, true)", rows, handled)
	}
	for _, query := range []string{cacheTestPlanSQL, cacheTestHealthSQL, cacheTestSessionSQL} {
		if rows, handled := cache.query(context.Background(), query, time.Minute, load); rows == nil || len(rows) != 0 || !handled {
			t.Fatalf("empty success = (%#v, %v), want non-nil empty rows", rows, handled)
		}
	}
	if loads != 2 {
		t.Fatalf("loads = %d, want failed load plus one empty success", loads)
	}
}

func TestStatementCacheExpiryDoesNotReturnPreviousSuccess(t *testing.T) {
	var cache statementCache
	loads := 0
	load := func(context.Context, string) []Row {
		loads++
		if loads == 2 {
			return nil
		}
		return []Row{{int64(1), "app", "alice", true, int64(loads), int64(0), int64(0), int64(0), "select 1"}}
	}
	first, _ := cache.query(context.Background(), cacheTestSessionSQL, time.Millisecond, load)
	if len(first) != 1 || first[0].Str(1) != "1" {
		t.Fatalf("initial snapshot = %#v", first)
	}
	time.Sleep(2 * time.Millisecond)
	if expired, _ := cache.query(context.Background(), cacheTestPlanSQL, time.Millisecond, load); expired != nil {
		t.Fatalf("failed refresh returned stale rows: %#v", expired)
	}
	// Increasing TTL must not resurrect the snapshot invalidated by expiry.
	retried, _ := cache.query(context.Background(), cacheTestHealthSQL, time.Minute, load)
	if loads != 3 || len(retried) != 1 || retried[0].Str(3) != "3" {
		t.Fatalf("retry = %#v after %d loads, want fresh third load", retried, loads)
	}
}

func TestStatementCacheNewCycleRefreshesImmediatelyCompletedSnapshot(t *testing.T) {
	var cache statementCache
	loads := 0
	load := func(context.Context, string) []Row {
		loads++
		return []Row{{int64(1), "app", "alice", true, int64(10 * loads), int64(0), int64(0), int64(0), "select 1"}}
	}
	cache.beginCycle()
	first, _ := cache.query(context.Background(), cacheTestSessionSQL, time.Hour, load)
	if len(first) != 1 || first[0].Str(1) != "10" {
		t.Fatalf("first cycle = %#v, want 10 calls", first)
	}
	// A new timer round may start immediately after the preceding load finishes.
	// It must collect again even though the preceding success is well inside TTL.
	cache.beginCycle()
	next, _ := cache.query(context.Background(), cacheTestPlanSQL, time.Hour, load)
	if loads != 2 || len(next) != 1 || next[0].Str(1) != "20" {
		t.Fatalf("next cycle = %#v after %d loads, want fresh 20 calls", next, loads)
	}
	// Once explicitly scheduled, all consumers in this cycle share its result;
	// a caller's TTL no longer changes the cycle boundary.
	same, _ := cache.query(context.Background(), cacheTestHealthSQL, 0, load)
	if loads != 2 || len(same) != 1 || same[0].Str(3) != "20" {
		t.Fatalf("same cycle = %#v after %d loads, want shared 20 calls", same, loads)
	}
}

func TestStatementCacheBeginCycleDuringLoadSharesFlightAndAllowsCancellation(t *testing.T) {
	var cache statementCache
	var loads atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	defer releaseOnce.Do(func() { close(release) })
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	load := func(ctx context.Context, _ string) []Row {
		if loads.Add(1) == 1 {
			close(entered)
		}
		select {
		case <-release:
			return cacheTestSnapshot()
		case <-ctx.Done():
			return nil
		}
	}
	done := make(chan []Row, 2)
	go func() {
		rows, _ := cache.query(ctx, cacheTestSessionSQL, time.Minute, load)
		done <- rows
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("load never started")
	}
	advanced := make(chan struct{})
	go func() {
		cache.beginCycle()
		close(advanced)
	}()
	select {
	case <-advanced:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("beginCycle waited for the blocked SQL load")
	}
	waitCtx, cancelWait := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancelWait()
	canceled := make(chan []Row, 1)
	go func() {
		rows, _ := cache.query(waitCtx, cacheTestPlanSQL, time.Minute, load)
		canceled <- rows
	}()
	go func() {
		rows, _ := cache.query(ctx, cacheTestHealthSQL, time.Minute, load)
		done <- rows
	}()
	select {
	case rows := <-canceled:
		if rows != nil {
			t.Fatalf("canceled current-cycle waiter returned %#v", rows)
		}
	case <-ctx.Done():
		t.Fatal("current-cycle waiter ignored cancellation")
	}
	releaseOnce.Do(func() { close(release) })
	for range 2 {
		select {
		case rows := <-done:
			if len(rows) == 0 {
				t.Fatal("cycle change or waiter cancellation discarded the shared load")
			}
		case <-ctx.Done():
			t.Fatal("shared load did not finish")
		}
	}
	rows, handled := cache.query(context.Background(), cacheTestPlanSQL, 0, load)
	if loads.Load() != 1 || !handled || len(rows) == 0 {
		t.Fatalf("current cycle = (%#v, %v), loads = %d; want one shared load", rows, handled, loads.Load())
	}
}

func TestStatementCacheConcurrentCallersShareOneLoad(t *testing.T) {
	var cache statementCache
	var loads atomic.Int32
	entered := make(chan struct{})
	release := make(chan struct{})
	defer close(release)
	load := func(ctx context.Context, query string) []Row {
		if loads.Add(1) == 1 {
			close(entered)
		}
		select {
		case <-release:
		case <-ctx.Done():
			return nil
		}
		return cacheTestSnapshot()
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	type result struct {
		rows    []Row
		handled bool
	}
	results := make(chan result, 12)
	queries := []string{cacheTestSessionSQL, cacheTestPlanSQL, cacheTestHealthSQL}
	for i := range cap(results) {
		go func() {
			rows, handled := cache.query(ctx, queries[i%len(queries)], time.Minute, load)
			results <- result{rows, handled}
		}()
	}
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("load never started")
	}
	// Release through a value so the deferred close still unblocks a failed test.
	release <- struct{}{}
	for range cap(results) {
		select {
		case got := <-results:
			if !got.handled || len(got.rows) == 0 {
				t.Fatalf("concurrent query = (%#v, %v)", got.rows, got.handled)
			}
		case <-ctx.Done():
			t.Fatal("concurrent callers did not finish")
		}
	}
	if got := loads.Load(); got != 1 {
		t.Fatalf("concurrent full aggregations = %d, want 1", got)
	}
}

func TestStatementCacheWaitingCallerHonorsCancellation(t *testing.T) {
	var cache statementCache
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(release) })
	done := make(chan []Row, 1)
	go func() {
		rows, _ := cache.query(context.Background(), cacheTestSessionSQL, time.Minute, func(context.Context, string) []Row {
			close(entered)
			<-release
			return cacheTestSnapshot()
		})
		done <- rows
	}()
	<-entered
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	waited := make(chan []Row, 1)
	go func() {
		rows, handled := cache.query(ctx, cacheTestPlanSQL, time.Minute, func(context.Context, string) []Row {
			t.Error("waiting caller started a duplicate load")
			return nil
		})
		if !handled {
			t.Error("known SQL was not handled while waiting")
		}
		waited <- rows
	}()
	select {
	case rows := <-waited:
		if rows != nil {
			t.Fatalf("canceled waiter returned %#v", rows)
		}
	case <-time.After(time.Second):
		t.Fatal("waiting caller ignored its context")
	}
	once.Do(func() { close(release) })
	select {
	case rows := <-done:
		if len(rows) == 0 {
			t.Fatal("canceling a waiter canceled the successful loader")
		}
	case <-time.After(time.Second):
		t.Fatal("loader did not finish")
	}
	rows, handled := cache.query(ctx, cacheTestHealthSQL, time.Minute, func(context.Context, string) []Row {
		t.Fatal("already canceled context started a load")
		return nil
	})
	if !handled || rows != nil {
		t.Fatalf("canceled cache hit = (%#v, %v), want (nil, true)", rows, handled)
	}
}
