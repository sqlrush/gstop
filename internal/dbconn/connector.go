package dbconn

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net"
	"sync"
	"sync/atomic"
	"time"

	pq "gitcode.com/opengauss/openGauss-connector-go-pq"
)

// openPool retains pq's authentication, TLS, environment and pgpass handling,
// but bounds the actual socket lifetime as well as database/sql's caller wait.
// pq v1.0.8 does not bound startup reads and its CancelRequest alone cannot
// interrupt a peer that ignores cancellation.
func openPool(base context.Context, dsn string, timeout time.Duration) (*sql.DB, error) {
	cfg, err := pq.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.RuntimeParams["statement_timeout"] = statementTimeout(timeout)
	return sql.OpenDB(&boundedConnector{base: base, cfg: cfg, timeout: timeout}), nil
}

type boundedConnector struct {
	base        context.Context
	cfg         *pq.Config
	timeout     time.Duration
	mu          sync.Mutex
	lastAttempt time.Time
}

type reconnectThrottledError struct{}

func (reconnectThrottledError) Error() string   { return "database reconnect throttled for one second" }
func (reconnectThrottledError) Temporary() bool { return true }

func (c *boundedConnector) Driver() driver.Driver { return &pq.Driver{} }

func (c *boundedConnector) Connect(parent context.Context) (driver.Conn, error) {
	timeout := c.timeout
	if c.cfg.ConnectTimeout > 0 && c.cfg.ConnectTimeout < timeout {
		timeout = c.cfg.ConnectTimeout
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	stopBase := context.AfterFunc(c.base, cancel)
	defer func() { stopBase(); cancel() }()
	if c.base.Err() != nil {
		cancel()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// database/sql may reconnect on its own after a canceled wire is discarded.
	// Apply the gateway's attempt limit here too, without delaying healthy reuse
	// or sleeping through a caller cancellation.
	c.mu.Lock()
	if !c.lastAttempt.IsZero() && time.Since(c.lastAttempt) < time.Second {
		c.mu.Unlock()
		return nil, reconnectThrottledError{}
	}
	c.lastAttempt = time.Now()
	c.mu.Unlock()

	// A fresh config/closure belongs to each physical connection. Later pq
	// CancelRequests also receive a socket guard, using their own dial context,
	// so an unacknowledged cancellation cannot leak a socket indefinitely.
	cfg := c.cfg.Copy()
	dial := cfg.DialFunc
	var mu sync.Mutex
	initializing := true
	var startupSockets []*wireConn
	cfg.DialFunc = func(dialCtx context.Context, network, address string) (net.Conn, error) {
		raw, err := dial(dialCtx, network, address)
		if err != nil {
			return nil, err
		}
		wire := &wireConn{Conn: raw}
		wire.initial, err = wire.guard(dialCtx)
		if err != nil {
			_ = wire.abort()
			return nil, err
		}
		mu.Lock()
		if initializing {
			startupSockets = append(startupSockets, wire)
		}
		mu.Unlock()
		return wire, nil
	}
	connector, err := pq.NewConnectorConfig(cfg)
	if err != nil {
		return nil, err
	}
	conn, err := connector.Connect(ctx)
	connected := err == nil
	mu.Lock()
	initializing = false
	mu.Unlock()
	for _, wire := range startupSockets {
		wire.initial.stop()
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		for _, wire := range startupSockets {
			_ = wire.Close()
		}
		if connected {
			_ = conn.Close()
		}
		return nil, err
	}
	return &boundedConn{Conn: conn, wire: startupSockets[len(startupSockets)-1]}, nil
}

// wireConn.Close also releases the startup/dial guard. abort is separate so a
// cancellation callback can close the transport without waiting on itself.
type wireConn struct {
	net.Conn
	initial *wireGuard
	closed  atomic.Bool
}

func (c *wireConn) abort() error {
	c.closed.Store(true)
	return c.Conn.Close()
}

func (c *wireConn) Close() error {
	if c.initial != nil {
		c.initial.stop()
	}
	return c.abort()
}

type wireGuard struct {
	wire     *wireConn
	stopFunc func() bool
	done     chan struct{}
	once     sync.Once
}

func (c *wireConn) guard(ctx context.Context) (*wireGuard, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	if err := c.SetDeadline(deadline); err != nil {
		return nil, err
	}
	g := &wireGuard{wire: c, done: make(chan struct{})}
	g.stopFunc = context.AfterFunc(ctx, func() {
		_ = c.abort()
		close(g.done)
	})
	return g, nil
}

func (g *wireGuard) stop() {
	g.once.Do(func() {
		if !g.stopFunc() {
			<-g.done
		}
		_ = g.wire.SetDeadline(time.Time{})
	})
}

type boundedConn struct {
	driver.Conn
	wire *wireConn
}

func (c *boundedConn) Close() error {
	// Driver.Close writes a Terminate packet. Close the socket first so even
	// shutdown cannot block on a peer that has stopped reading.
	err := c.wire.Close()
	_ = c.Conn.Close()
	return err
}

func (c *boundedConn) IsValid() bool { return !c.wire.closed.Load() }

func (c *boundedConn) Ping(ctx context.Context) error {
	guard, err := c.wire.guard(ctx)
	if err != nil {
		return err
	}
	defer guard.stop()
	return c.contextError(ctx, c.Conn.(driver.Pinger).Ping(ctx))
}

func (c *boundedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	guard, err := c.wire.guard(ctx)
	if err != nil {
		return nil, err
	}
	defer guard.stop()
	result, err := c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
	return result, c.contextError(ctx, err)
}

func (c *boundedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	guard, err := c.wire.guard(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
	if err != nil {
		guard.stop()
		return nil, c.contextError(ctx, err)
	}
	// Keep the guard through Rows.Next/Close: QueryContext can return a header
	// while the server is still producing the result stream.
	return &boundedRows{Rows: rows, conn: c, ctx: ctx, guard: guard}, nil
}

func (c *boundedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	guard, err := c.wire.guard(ctx)
	if err != nil {
		return nil, err
	}
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
	if err != nil {
		guard.stop()
		return nil, c.contextError(ctx, err)
	}
	// Keep cancellation armed while idle in the transaction and during rollback.
	return &boundedTx{Tx: tx, conn: c, ctx: ctx, guard: guard}, nil
}

type boundedTx struct {
	driver.Tx
	conn  *boundedConn
	ctx   context.Context
	guard *wireGuard
}

func (tx *boundedTx) Commit() error {
	defer tx.guard.stop()
	return tx.conn.contextError(tx.ctx, tx.Tx.Commit())
}

func (tx *boundedTx) Rollback() error {
	defer tx.guard.stop()
	return tx.conn.contextError(tx.ctx, tx.Tx.Rollback())
}

func (c *boundedConn) contextError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		_ = c.wire.abort()
		return ctx.Err()
	}
	if deadline, ok := ctx.Deadline(); err != nil && ok && !time.Now().Before(deadline) {
		// A socket deadline can fire just before the context timer is scheduled.
		_ = c.wire.abort()
		return context.DeadlineExceeded
	}
	return err
}

type boundedRows struct {
	driver.Rows
	conn  *boundedConn
	ctx   context.Context
	guard *wireGuard
}

func (r *boundedRows) Next(values []driver.Value) error {
	return r.conn.contextError(r.ctx, r.Rows.Next(values))
}

func (r *boundedRows) Close() error {
	defer r.guard.stop()
	return r.conn.contextError(r.ctx, r.Rows.Close())
}
