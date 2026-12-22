package healthdash

import (
	"context"
	"strings"
	"time"

	"gstop/internal/dbconn"
)

// Legacy plan/catalog fixtures have a known database and user and explicitly
// opt into fallback estimates. Safety/default behavior uses the real constructor
// in detail_safety_test.go without this fixture adapter.
type fixtureDetailQueryer struct{ DetailQueryer }

func (f fixtureDetailQueryer) QueryContext(ctx context.Context, query string) []dbconn.Row {
	if query == "SELECT current_database(), current_user;" {
		return []dbconn.Row{{"fixture_db", "fixture_user"}}
	}
	rows := f.DetailQueryer.QueryContext(ctx, query)
	if strings.Contains(query, "FROM pg_stat_activity") {
		out := make([]dbconn.Row, len(rows))
		for i, row := range rows {
			out[i] = append(dbconn.Row(nil), row...)
			if len(row) == 4 {
				out[i] = append(out[i], "fixture_db", "fixture_user")
			}
		}
		if rows != nil {
			return out
		}
	}
	return rows
}

func (f fixtureDetailQueryer) QueryOnDatabaseContext(ctx context.Context, database, query string) []dbconn.Row {
	return f.QueryContext(ctx, query)
}

func (f fixtureDetailQueryer) QueryOnDatabaseReadOnlyContext(ctx context.Context, database, query string) []dbconn.Row {
	return f.QueryContext(ctx, query)
}

type fixtureDetailLoader struct{ *DetailLoader }

func newFixtureDetailLoader(db DetailQueryer, timeout ...time.Duration) *fixtureDetailLoader {
	loader := NewDetailLoader(fixtureDetailQueryer{db}, timeout...)
	loader.SetSQLReplanEnabled(true)
	return &fixtureDetailLoader{loader}
}

func fixtureTarget(target DetailTarget) DetailTarget {
	target.RepresentativeDatabase = "fixture_db"
	target.RepresentativeUser = "fixture_user"
	return target
}

func (l *fixtureDetailLoader) Load(ctx context.Context, id int64, sql string) Detail {
	return l.LoadTarget(ctx, fixtureTarget(DetailTarget{RequestID: 1, SQLID: id, SQLText: sql}))
}

func (l *fixtureDetailLoader) LoadStream(ctx context.Context, target DetailTarget, emit DetailEmitter) {
	l.DetailLoader.LoadStream(ctx, fixtureTarget(target), emit)
}
