package healthdash

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"gstop/internal/dbcompat"
	"gstop/internal/dbconn"
	"gstop/internal/sqlshape"
)

type routedDetailQueryer struct {
	*orderedDetailQueryer
	routeMu    sync.Mutex
	routes     []string
	readOnly   []string
	readOnlyFn func(context.Context, string, string) []dbconn.Row
}

func (f *routedDetailQueryer) QueryOnDatabaseContext(ctx context.Context, database, query string) []dbconn.Row {
	f.routeMu.Lock()
	f.routes = append(f.routes, database+"\x00"+query)
	f.routeMu.Unlock()
	return f.QueryContext(ctx, query)
}

func (f *routedDetailQueryer) QueryOnDatabaseReadOnlyContext(ctx context.Context, database, query string) []dbconn.Row {
	f.routeMu.Lock()
	f.readOnly = append(f.readOnly, database+"\x00"+query)
	f.routeMu.Unlock()
	if f.readOnlyFn != nil {
		return f.readOnlyFn(ctx, database, query)
	}
	return f.QueryOnDatabaseContext(ctx, database, query)
}

func loadTargetForTest(loader *DetailLoader, target DetailTarget) Detail {
	detail := NewLoadingDetail(target)
	loader.LoadStream(context.Background(), target, func(p DetailPatch) bool { MergeDetailPatch(&detail, p); return true })
	return detail
}

func TestDetailDoesNotReplanByDefault(t *testing.T) {
	fake := newOrderedDetailQueryer(dbcompat.KindOpenGauss)
	fake.respond = func(query string) []dbconn.Row {
		if strings.HasPrefix(query, "EXPLAIN ") {
			return []dbconn.Row{{"Result  (cost=0..1 rows=1 width=4)"}}
		}
		return []dbconn.Row{}
	}
	detail := NewDetailLoader(fake).Load(context.Background(), 1, "select 1")
	for _, query := range fake.orderedQueries() {
		if strings.Contains(query, "EXPLAIN ") {
			t.Fatalf("default loader replanned business SQL: %s", query)
		}
	}
	if !strings.Contains(detail.Stages[StageEstimate].Message, "main.allow_sql_replan=false") {
		t.Fatalf("missing opt-in status: %+v", detail.Stages)
	}
}

func TestDetailCapturedPlanUsesRepresentativeDatabaseWithoutReplanning(t *testing.T) {
	fake := &routedDetailQueryer{orderedDetailQueryer: newOrderedDetailQueryer(dbcompat.KindGaussDB)}
	fake.respond = func(query string) []dbconn.Row {
		switch {
		case strings.Contains(query, "FROM pg_stat_activity"):
			return []dbconn.Row{{int64(10), "s10", int64(1), "select * from sales.orders", "business", "alice"}}
		case strings.Contains(query, "gs_get_explain(10)"):
			return []dbconn.Row{{"Seq Scan on sales.orders  (cost=0.00..10.00 rows=1 width=4)"}}
		default:
			return []dbconn.Row{}
		}
	}
	loader := NewDetailLoader(fake)
	loader.SetSQLReplanEnabled(true)
	detail := loadTargetForTest(loader, DetailTarget{RequestID: 1, SQLID: 1, SQLText: "select * from sales.orders", Databases: []string{"postgres", "business"}, RepresentativePID: 10, RepresentativeSessionID: "s10", RepresentativeDatabase: "business", RepresentativeUser: "alice"})
	if detail.PlanQuality != PlanQualityCapturedRuntime {
		t.Fatalf("missing captured plan: %+v", detail)
	}
	for _, query := range fake.orderedQueries() {
		if strings.Contains(query, "EXPLAIN ") {
			t.Fatalf("captured plan unnecessarily replanned: %s", query)
		}
	}
	if len(fake.routes) == 0 {
		t.Fatal("no query routed to representative database")
	}
	for _, route := range fake.routes {
		if !strings.HasPrefix(route, "business\x00") {
			t.Fatalf("wrong database route: %q", route)
		}
	}
}

func TestDetailAmbiguousDatabasePreservesHistoryWithoutCatalogAdvice(t *testing.T) {
	fake := newOrderedDetailQueryer(dbcompat.KindOpenGauss)
	fake.respond = func(query string) []dbconn.Row {
		if isStatementHistoryProbe(query) {
			return statementHistoryDetailColumns()
		}
		if strings.Contains(query, "SELECT query_plan FROM") {
			return []dbconn.Row{{"Seq Scan on public.orders  (cost=0.00..10.00 rows=1 width=4)"}}
		}
		return []dbconn.Row{}
	}
	detail := loadTargetForTest(NewDetailLoader(fake), DetailTarget{RequestID: 1, SQLID: 1, SQLText: "select * from public.orders", Databases: []string{"postgres", "business"}})
	if detail.PlanQuality != PlanQualityHistory || len(detail.Tables) != 0 {
		t.Fatalf("unsafe/missing unbound history: %+v", detail)
	}
	for _, query := range fake.orderedQueries() {
		if strings.Contains(query, "pg_index") || strings.Contains(query, "pg_stat_user_tables") || strings.Contains(query, "EXPLAIN ") {
			t.Fatalf("ambiguous database reached diagnosis: %s", query)
		}
	}
}

func TestCatalogDoesNotGuessOriginalSearchPath(t *testing.T) {
	fake := newOrderedDetailQueryer(dbcompat.KindOpenGauss)
	fake.respond = func(string) []dbconn.Row { return []dbconn.Row{{"public"}} }
	result := NewDetailLoader(fake).collectTableDiagnosesResult(context.Background(), []TableAccess{{Table: "orders"}}, RuntimeEvidence{}, PlanAnalysis{}, "select * from orders")
	if len(result.Tables) != 1 || result.Tables[0].Index.SuggestedDDL != "" || result.Tables[0].Access.Schema != "" {
		t.Fatalf("guessed schema: %+v", result)
	}
	if len(fake.orderedQueries()) != 0 {
		t.Fatalf("unqualified relation queried monitor catalog: %v", fake.orderedQueries())
	}
}

func TestOptInEstimateRequiresMatchingDatabaseUserAndQualifiedRelations(t *testing.T) {
	for _, tt := range []struct {
		name, database, user, connectionDB, connectionUser, sql string
		wantEstimate                                            bool
	}{
		{"qualified matching identity", "sales", "alice", "sales", "alice", "select * from public.orders", true},
		{"ambiguous database", "", "alice", "postgres", "alice", "select * from public.orders", false},
		{"unknown user", "sales", "", "sales", "alice", "select * from public.orders", false},
		{"monitor user differs", "sales", "alice", "sales", "admin", "select * from public.orders", false},
		{"wrong database", "sales", "alice", "postgres", "alice", "select * from public.orders", false},
		{"unknown search path", "sales", "alice", "sales", "alice", "select * from orders", false},
		{"temporary relation", "sales", "alice", "sales", "alice", "select * from pg_temp.orders", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fake := &routedDetailQueryer{orderedDetailQueryer: newOrderedDetailQueryer(dbcompat.KindOpenGauss)}
			fake.respond = func(query string) []dbconn.Row {
				if query == "SELECT current_database(), current_user;" {
					return []dbconn.Row{{tt.connectionDB, tt.connectionUser}}
				}
				if strings.HasPrefix(query, "EXPLAIN (VERBOSE) ") {
					return []dbconn.Row{{"Result  (cost=0.00..1.00 rows=1 width=4)"}}
				}
				return []dbconn.Row{}
			}
			loader := NewDetailLoader(fake)
			loader.SetSQLReplanEnabled(true)
			detail := loader.LoadTarget(context.Background(), DetailTarget{RequestID: 1, SQLID: 1, SQLText: tt.sql, RepresentativeDatabase: tt.database, RepresentativeUser: tt.user})
			if (detail.PlanQuality == PlanQualityExplain) != tt.wantEstimate {
				t.Fatalf("unexpected estimate: %+v", detail)
			}
			want := 0
			if tt.wantEstimate {
				want = 1
			}
			if len(fake.readOnly) != want {
				t.Fatalf("read-only EXPLAIN attempts=%d, want %d", len(fake.readOnly), want)
			}
			for _, query := range fake.orderedQueries() {
				if strings.Contains(strings.ToUpper(query), "SET ROLE") || strings.Contains(strings.ToUpper(query), "EXPLAIN ANALYZE") {
					t.Fatalf("unexpected execution: %s", query)
				}
			}
		})
	}
}

func TestOptInEstimateHasIndependentBudgetAndNoRetry(t *testing.T) {
	for _, timeout := range []time.Duration{20 * time.Millisecond, 30 * time.Second} {
		fake := &routedDetailQueryer{orderedDetailQueryer: newOrderedDetailQueryer(dbcompat.KindOpenGauss)}
		fake.respond = func(query string) []dbconn.Row {
			if query == "SELECT current_database(), current_user;" {
				return []dbconn.Row{{"sales", "alice"}}
			}
			return []dbconn.Row{}
		}
		var observedBudget time.Duration
		fake.readOnlyFn = func(ctx context.Context, database, query string) []dbconn.Row {
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("replan has no independent deadline")
			}
			observedBudget = time.Until(deadline)
			if timeout < time.Second {
				<-ctx.Done()
			}
			return nil
		}
		loader := NewDetailLoader(fake, timeout)
		loader.SetSQLReplanEnabled(true)
		detail := loader.LoadTarget(context.Background(), DetailTarget{RequestID: 1, SQLID: 1, SQLText: "select 1", RepresentativeDatabase: "sales", RepresentativeUser: "alice"})
		if len(fake.readOnly) != 1 || observedBudget <= 0 || observedBudget > sqlReplanBudget {
			t.Fatalf("attempts=%d budget=%s", len(fake.readOnly), observedBudget)
		}
		if timeout < time.Second && detail.Stages[StageEstimate].State != StageTimeout {
			t.Fatalf("budget failure not exposed: %+v", detail.Stages[StageEstimate])
		}
	}
}

func TestPlanBindingDoesNotFoldQuotedPlanTableCase(t *testing.T) {
	evidence, err := sqlshape.RelationEvidenceFor("select * from public.orders")
	if err != nil {
		t.Fatal(err)
	}
	access := bindAccessSchemasWithEvidence([]TableAccess{{Table: `"Orders"`}}, evidence)
	if access[0].Schema != "" {
		t.Fatalf("different quoted relation borrowed schema: %+v", access)
	}
}
