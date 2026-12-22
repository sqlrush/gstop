package healthdash

import (
	"strings"
	"testing"

	"gstop/internal/dbconn"
)

func TestCollectorStatementRetentionIsBoundedDuringChurn(t *testing.T) {
	fake := &fakeQueryer{queryFn: func(query string, call int) []dbconn.Row {
		if query == statementQuery {
			// Every post-start SQL resets once, then is evicted by the server.
			id := int64(1 + call/2)
			calls := int64(10)
			if call%2 == 1 {
				calls = 1
			}
			return []dbconn.Row{{id, calls, float64(calls * 100), strings.Repeat("long SQL ", 1024)}}
		}
		if query == cpuQuery {
			return []dbconn.Row{{int64(1)}}
		}
		return []dbconn.Row{}
	}}
	c := newTestCollector(fake, false)
	c.lastSlowRefresh = c.now()
	for i := 0; i < 200; i++ {
		c.RefreshFast()
		if len(c.lastStatements) > 2 || len(c.statementBaseline) > 2 {
			t.Fatalf("retained historic SQL IDs after churn: previous=%d baselines=%d", len(c.lastStatements), len(c.statementBaseline))
		}
		for _, samples := range [][]StatementSample{c.statementBaseline} {
			for _, sample := range samples {
				if sample.Query != "" || len(sample.Databases) != 0 || len(sample.Users) != 0 {
					t.Fatalf("counter baseline retained SQL text/identity: %+v", sample)
				}
			}
		}
		for _, sample := range c.lastStatements {
			if sample.Query != "" || len(sample.Databases) != 0 || len(sample.Users) != 0 {
				t.Fatal("previous counters retained SQL text/identity")
			}
		}
	}
}

func TestCollectorPreservesStartupBaselineAndResetAcrossEviction(t *testing.T) {
	samples := [][]dbconn.Row{
		{{int64(1), int64(100), float64(10000), "startup"}},
		{{int64(1), int64(200), float64(20000), "startup"}},
		{},
		{{int64(1), int64(150), float64(15000), "reset while absent"}},
		{{int64(1), int64(153), float64(15300), "after reset"}},
	}
	fake := &fakeQueryer{queryFn: func(query string, call int) []dbconn.Row {
		if query == statementQuery {
			return samples[call-1]
		}
		if query == cpuQuery {
			return []dbconn.Row{{int64(1)}}
		}
		return []dbconn.Row{}
	}}
	c := newTestCollector(fake, false)
	c.lastSlowRefresh = c.now()
	for i, want := range []int64{0, 100, 0, 0, 3} {
		c.RefreshFast()
		rows := c.Snapshot().ExecutionSQL
		var got int64
		if len(rows) > 0 {
			got = rows[0].CallsDelta
		}
		if got != want {
			t.Fatalf("sample %d delta=%d, want %d", i, got, want)
		}
	}
}
