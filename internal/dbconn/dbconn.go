// Package dbconn manages gstop's connection to GaussDB/openGauss and exposes the
// query executors the monitors and emergency modules rely on. It uses the
// openGauss driver (a lib/pq fork that speaks openGauss's SHA256 auth), matching
// the original tool which linked psycopg2 against the openGauss libpq.
//
// The original kept a single autocommit connection, throttled reconnects to at
// most one attempt per second, and returned "no rows" rather than blocking when
// the connection was down, so the refresh loop degrades gracefully during an
// outage. This package preserves that behaviour: a failed query marks the
// connection unhealthy, and further queries are skipped for one second before a
// reconnect is attempted.
package dbconn

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"gstop/internal/config"
	"gstop/internal/dbcompat"
	"gstop/internal/logging"
	"gstop/internal/timing"
)

// maxPoolConns intentionally preserves the original gstop gateway semantics:
// every resident monitor shares one physical database connection. In
// particular, the openGauss connector/thread-pool combination must not have
// multiple result streams active through one gateway because that can associate
// a response with the wrong monitor under pressure. database/sql still queues
// callers with context-aware cancellation, and separate DB gateways remain
// independent.
const maxPoolConns = 1

// DB is the shared database gateway. It is safe for concurrent use.
type DB struct {
	cfg        *config.Config
	logger     *logging.Logger
	now        func() time.Time
	ctx        context.Context
	cancel     context.CancelFunc
	statements statementCache

	mu                  sync.Mutex
	viewProfileMu       contextMutex
	pool                *sql.DB
	connecting          chan struct{}
	healthy             bool
	lastAttempt         time.Time
	kind                dbcompat.Kind
	kindDetected        bool
	viewProfile         dbcompat.ViewProfile
	viewProfileDetected bool
}

// New builds a DB bound to cfg. The underlying pool is created lazily on first
// use, so New never blocks on the network.
func New(cfg *config.Config, logger *logging.Logger) *DB {
	ctx, cancel := context.WithCancel(context.Background())
	return &DB{cfg: cfg, logger: logger, now: time.Now, ctx: ctx, cancel: cancel}
}

// operationContext bounds one foreground database operation and also inherits
// the process-wide cancellation used by q. A non-positive value falls back to
// the safe default instead of disabling the guard accidentally.
func (d *DB) operationContext(parents ...context.Context) (context.Context, context.CancelFunc) {
	parent := context.Background()
	if len(parents) > 0 && parents[0] != nil {
		parent = parents[0]
	}
	base, cancelBase := context.WithCancel(parent)
	stopGlobal := context.AfterFunc(d.ctx, cancelBase)
	if d.ctx.Err() != nil {
		cancelBase()
	}
	ctx, cancelTimeout := context.WithTimeout(base, config.CollectTimeout(d.cfg))
	return ctx, func() {
		stopGlobal()
		cancelTimeout()
		cancelBase()
	}
}

// Cancel immediately interrupts every in-flight and future database operation.
// It is idempotent and is intentionally separate from Close so the app can make
// cancellation the first action taken on q.
func (d *DB) Cancel() { d.cancel() }

func (d *DB) slowThreshold() time.Duration {
	return time.Duration(d.cfg.GetFloat("main.sql_command_time_thresh", 3) * float64(time.Second))
}

// ensure returns a usable pool or nil. It enforces the one-attempt-per-second
// reconnect throttle. No network operation runs while d.mu is held. Concurrent
// callers wait for the same initialization attempt with their own cancellation.
func (d *DB) ensure(ctx context.Context) *sql.DB {
	d.mu.Lock()
	if ctx.Err() != nil || d.ctx.Err() != nil {
		d.mu.Unlock()
		return nil
	}
	if d.pool != nil && d.healthy {
		pool := d.pool
		d.mu.Unlock()
		return pool
	}
	if ready := d.connecting; ready != nil {
		d.mu.Unlock()
		select {
		case <-ready:
			return d.ensure(ctx)
		case <-ctx.Done():
			return nil
		}
	}
	if !d.lastAttempt.IsZero() && d.now().Sub(d.lastAttempt) <= time.Second {
		d.mu.Unlock()
		return nil
	}
	d.lastAttempt = d.now()
	ready := make(chan struct{})
	d.connecting = ready
	pool := d.pool
	d.mu.Unlock()

	var err error
	if pool == nil {
		pool, err = openPool(d.ctx, d.databaseDSN(d.cfg.GetString("main.database", "postgres")), config.CollectTimeout(d.cfg))
		// The Python implementation shared one psycopg connection across the
		// monitor threads. Keep one physical connection here as well; database/sql
		// safely serialises concurrent callers and honours their contexts while
		// they wait.
		if err == nil {
			pool.SetMaxOpenConns(maxPoolConns)
			pool.SetMaxIdleConns(maxPoolConns)
		}
	}
	if err == nil {
		err = pool.PingContext(ctx)
	}
	d.mu.Lock()
	closed := d.ctx.Err() != nil
	if !closed {
		d.pool = pool
		d.healthy = err == nil
	}
	d.connecting = nil
	close(ready)
	d.mu.Unlock()
	if closed {
		if pool != nil {
			_ = pool.Close()
		}
		return nil
	}
	if err != nil {
		d.logger.Error("database connection failed: %v", err)
		return nil
	}
	return pool
}

// markUnhealthy forces a reconnect (subject to the throttle) on the next call.
func (d *DB) markUnhealthy() {
	d.mu.Lock()
	d.healthy = false
	d.mu.Unlock()
}

// Kind returns the detected database family (GaussDB or openGauss), used to route
// diverging queries. It reads Unknown until the first successful query completes
// detection; Unknown behaves as GaussDB at the call sites.
func (d *DB) Kind() dbcompat.Kind {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.kind
}

// ViewProfile returns the immutable local-view compatibility bindings found on
// the connected database. It is empty until discovery succeeds.
func (d *DB) ViewProfile() dbcompat.ViewProfile {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.viewProfile
}

// detectKind classifies the server from version() once, retrying on failure. It
// must be called without holding d.mu.
func (d *DB) detectKind(ctx context.Context, pool *sql.DB) {
	d.mu.Lock()
	done := d.kindDetected
	d.mu.Unlock()
	if done {
		return
	}
	var version string
	if err := pool.QueryRowContext(ctx, "select version();").Scan(&version); err != nil {
		return // leave undetected; retried on the next query
	}
	kind := dbcompat.Detect(version)
	d.mu.Lock()
	d.kind = kind
	d.kindDetected = true
	d.mu.Unlock()
	d.logger.Info("Detected database kind: %s", kind)
}

// Query runs a SELECT and returns its rows, or nil on any failure (connection
// down, SQL error), logging the cause. Mirrors util.execute_query.
func (d *DB) Query(query string) []Row {
	return d.QueryContext(context.Background(), query)
}

// QueryContext is Query with an additional caller deadline. The effective
// lifetime is the earliest of the caller, collect_timeout, and global q cancel.
func (d *DB) QueryContext(parent context.Context, query string) []Row {
	ctx, cancel := d.operationContext(parent)
	defer cancel()
	if ctx.Err() != nil {
		return nil
	}
	interval := d.cfg.GetInt("main.interval", 3)
	if interval <= 0 {
		interval = 3
	}
	if rows, handled := d.statements.query(ctx, query, time.Duration(interval)*time.Second, d.queryUncachedContext); handled {
		return rows
	}
	return d.queryUncachedContext(ctx, query)
}

// BeginStatisticsCycle starts the shared sample for one scheduler cadence.
// It is a bounded state update and never performs network I/O.
func (d *DB) BeginStatisticsCycle() { d.statements.beginCycle() }

func (d *DB) queryUncachedContext(parent context.Context, query string) []Row {
	var out []Row
	timing.LogSlow(d.logger, "query", query, d.slowThreshold(), func() {
		out = d.doQuery(parent, query)
	})
	return out
}

func (d *DB) doQuery(parent context.Context, query string) []Row {
	ctx, cancel := d.operationContext(parent)
	defer cancel()
	contextFailure := func(fallback error) error {
		if parent != nil && parent.Err() != nil {
			return parent.Err()
		}
		return firstError(ctx.Err(), fallback)
	}

	pool := d.ensure(ctx)
	if pool == nil {
		if ctx.Err() != nil {
			d.logContextFailure("query", query, contextFailure(nil))
			return nil
		}
		d.logger.Warning("Connection is None when exec query: %s", query)
		return nil
	}
	d.detectKind(ctx, pool)
	d.ensureViewCompatibility(ctx, pool)
	d.mu.Lock()
	if d.viewProfileDetected {
		query = d.viewProfile.Rewrite(query)
	}
	d.mu.Unlock()

	rows, err := pool.QueryContext(ctx, query)
	if err != nil {
		if isContextError(err) || ctx.Err() != nil {
			d.logContextFailure("query", query, contextFailure(err))
			return nil
		}
		d.logger.Error("Exec query '%s' failed: %v", query, err)
		d.markUnhealthy()
		return nil
	}
	defer rows.Close()

	out, err := scanRows(rows)
	if err != nil {
		if isContextError(err) || ctx.Err() != nil {
			d.logContextFailure("query", query, contextFailure(err))
			return nil
		}
		d.logger.Error("Scan query '%s' failed: %v", query, err)
		d.markUnhealthy()
		return nil
	}
	return out
}

// NoReturn runs a statement whose result set is irrelevant, returning whether it
// succeeded. Mirrors util.execute_noreturn_query.
func (d *DB) NoReturn(query string) bool {
	ok := false
	timing.LogSlow(d.logger, "query", query, d.slowThreshold(), func() {
		ctx, cancel := d.operationContext()
		defer cancel()
		pool := d.ensure(ctx)
		if pool == nil {
			if ctx.Err() != nil {
				d.logContextFailure("query", query, ctx.Err())
				return
			}
			d.logger.Warning("Connection is None when exec query: %s", query)
			return
		}
		if _, err := pool.ExecContext(ctx, query); err != nil {
			if isContextError(err) || ctx.Err() != nil {
				d.logContextFailure("query", query, firstError(ctx.Err(), err))
				return
			}
			d.logger.Error("Exec query '%s' failed: %v", query, err)
			d.markUnhealthy()
			return
		}
		ok = true
	})
	return ok
}

// ExecuteOnUserDB runs query against every user database (datdba <> 10, i.e.
// excluding system-owned databases), opening a short-lived connection per
// database, and returns a map of database name to its rows. Mirrors
// util.execute_query_on_user_db.
func (d *DB) ExecuteOnUserDB(query string) map[string][]Row {
	ctx, cancel := d.operationContext()
	defer cancel()

	pool := d.ensure(ctx)
	if pool == nil {
		if ctx.Err() != nil {
			d.logContextFailure("cross-database query", query, ctx.Err())
			return nil
		}
		d.logger.Warning("Connection is None when exec query: %s", query)
		return nil
	}

	dbRows, err := pool.QueryContext(ctx, "SELECT datname FROM pg_database WHERE datdba <> 10;")
	if err != nil {
		if isContextError(err) || ctx.Err() != nil {
			d.logContextFailure("cross-database query", query, firstError(ctx.Err(), err))
			return nil
		}
		d.logger.Error("list user databases failed: %v", err)
		d.markUnhealthy()
		return nil
	}
	names, err := scanRows(dbRows)
	dbRows.Close()
	if err != nil {
		d.logger.Error("scan user databases failed: %v", err)
		return nil
	}

	result := make(map[string][]Row, len(names))
	for _, row := range names {
		if ctx.Err() != nil {
			d.logContextFailure("cross-database query", query, ctx.Err())
			return nil
		}
		name := Row(row).Str(0)
		if name == "" {
			continue
		}
		result[name] = d.queryOnDatabase(ctx, name, query)
	}
	return result
}

func (d *DB) queryOnDatabase(ctx context.Context, database, query string) []Row {
	pool, err := openPool(d.ctx, d.databaseDSN(database), config.CollectTimeout(d.cfg))
	if err != nil {
		d.logger.Warning("Create connection to database %s failed: %v", database, err)
		return nil
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)

	rows, err := pool.QueryContext(ctx, query)
	if err != nil {
		if isContextError(err) || ctx.Err() != nil {
			d.logContextFailure("query in database "+database, query, firstError(ctx.Err(), err))
			return nil
		}
		d.logger.Error("Exec query '%s' in database '%s' failed: %v", query, database, err)
		return nil
	}
	defer rows.Close()
	out, err := scanRows(rows)
	if err != nil {
		if isContextError(err) || ctx.Err() != nil {
			d.logContextFailure("query in database "+database, query, firstError(ctx.Err(), err))
			return nil
		}
		d.logger.Error("Scan query '%s' in database '%s' failed: %v", query, database, err)
		return nil
	}
	return out
}

// QueryOnDatabaseContext reads from the requested database, sharing the primary
// pool when possible and bounding short-lived cross-database connections by the
// same caller, collection and global cancellation limits.
func (d *DB) QueryOnDatabaseContext(parent context.Context, database, query string) []Row {
	if database == d.cfg.GetString("main.database", "postgres") {
		return d.QueryContext(parent, query)
	}
	ctx, cancel := d.operationContext(parent)
	defer cancel()
	return d.queryOnDatabase(ctx, database, query)
}

// QueryOnDatabaseReadOnlyContext uses a dedicated connection and a real
// read-only transaction, for opt-in diagnostic queries such as replanning.
// The caller budget covers startup, query consumption, rollback and cleanup.
func (d *DB) QueryOnDatabaseReadOnlyContext(parent context.Context, database, query string) []Row {
	ctx, cancel := d.operationContext(parent)
	defer cancel()
	deadline, _ := ctx.Deadline()
	pool, err := openPool(d.ctx, d.databaseDSN(database), time.Until(deadline))
	if err != nil {
		d.logger.Warning("Create read-only connection to database %s failed: %v", database, err)
		return nil
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	tx, err := pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		d.logger.Warning("Begin read-only transaction in database %s failed: %v", database, err)
		return nil
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		d.logger.Warning("Read-only query in database %s failed: %v", database, err)
		return nil
	}
	out, scanErr := scanRows(rows)
	closeErr := rows.Close()
	rollbackErr := tx.Rollback()
	if err := firstError(scanErr, firstError(closeErr, rollbackErr)); err != nil {
		d.logger.Warning("Read-only query cleanup in database %s failed: %v", database, err)
		return nil
	}
	return out
}

// databaseDSN builds a connection string for any database using the same
// authentication mode as the primary connection. In particular, password-based
// launches can inspect every user database just like password-free launches.
func (d *DB) databaseDSN(database string) string { return buildDSN(d.cfg, database) }

// BackgroundQuery runs a statement on a detached goroutine, used by emergency
// modules to fire off remediation without blocking the loop. Mirrors
// util.run_query_background.
func (d *DB) BackgroundQuery(query string) {
	go func() {
		d.logger.Warning("Exec background query: %s", query)
		if d.NoReturn(query) {
			d.logger.Warning("Exec background query finished")
		}
	}()
}

// Close releases the pool.
func (d *DB) Close() {
	d.Cancel()
	d.mu.Lock()
	pool := d.pool
	d.pool = nil
	d.healthy = false
	d.mu.Unlock()
	if pool == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_ = pool.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(250 * time.Millisecond):
		d.logger.Warning("Database pool close exceeded 250ms; exiting without further wait.")
	}
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func firstError(primary, fallback error) error {
	if primary != nil {
		return primary
	}
	return fallback
}

func (d *DB) logContextFailure(operation, query string, err error) {
	if errors.Is(err, context.Canceled) {
		d.logger.Warning("Database %s canceled: %s", operation, query)
		return
	}
	d.logger.Warning("Database %s exceeded collect_timeout: %s", operation, query)
}

func scanRows(rows *sql.Rows) ([]Row, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	// A non-nil empty slice distinguishes an empty result set from a failed
	// query (which returns nil), matching psycopg2's []-vs-None. Monitors treat
	// nil as "connection down / abort" and an empty slice as "no rows".
	out := make([]Row, 0)
	for rows.Next() {
		values := make([]any, len(cols))
		pointers := make([]any, len(cols))
		for i := range values {
			pointers[i] = &values[i]
		}
		if err := rows.Scan(pointers...); err != nil {
			return nil, err
		}
		out = append(out, Row(values))
	}
	return out, rows.Err()
}
