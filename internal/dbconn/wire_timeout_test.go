package dbconn

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"gstop/internal/config"
	"gstop/internal/logging"
)

// These tests use the pinned production driver against a bounded local wire
// peer. A server that accepts TCP but stops answering must not hold the gateway
// or leave the original query connection open after cancellation.
func TestStartupDeadlineClosesOriginalSocket(t *testing.T) {
	s := newWireTestServer(t, true, false)
	db := s.database(0.08)
	t.Cleanup(func() { s.close(); db.Close() })
	done := make(chan []Row, 1)
	go func() { done <- db.Query("SELECT 1") }()
	waitWireEvent(t, s.startup, "startup request")
	select {
	case rows := <-done:
		if rows != nil {
			t.Fatalf("stalled startup returned rows: %v", rows)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("collect_timeout did not stop stalled authentication")
	}
	waitWireEvent(t, s.closed, "original authentication socket close")
}

func TestConnectTimeoutCoversAuthentication(t *testing.T) {
	s := newWireTestServer(t, true, false)
	db := s.database(30)
	t.Cleanup(func() { s.close(); db.Close() })
	done := make(chan []Row, 1)
	go func() { done <- db.Query("SELECT 1") }()
	waitWireEvent(t, s.startup, "startup request")
	select {
	case rows := <-done:
		if rows != nil {
			t.Fatalf("stalled startup returned rows: %v", rows)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("connect_timeout=1 did not bound authentication")
	}
	waitWireEvent(t, s.closed, "authentication socket close")
}

func TestReconnectAfterWireCancellationIsThrottled(t *testing.T) {
	s := newWireTestServer(t, false, false)
	db := s.database(30)
	t.Cleanup(func() { s.close(); db.Close() })
	if rows := db.Query("SELECT 1"); len(rows) != 1 {
		t.Fatalf("preflight rows=%v", rows)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan []Row, 1)
	go func() { done <- db.QueryContext(ctx, "SELECT stall") }()
	waitWireEvent(t, s.query, "stalled query")
	cancel()
	waitWireEvent(t, done, "canceled query")
	if rows := db.Query("SELECT 1"); rows != nil {
		t.Fatalf("gateway reconnected inside the one-second attempt window: %v", rows)
	}
	time.Sleep(1050 * time.Millisecond)
	if rows := db.Query("SELECT 1"); len(rows) != 1 {
		t.Fatalf("gateway did not reconnect after throttle interval: %v", rows)
	}
}

func TestCloseInterruptsStalledStartupWithoutWaitingForMutex(t *testing.T) {
	s := newWireTestServer(t, true, false)
	db := s.database(30)
	t.Cleanup(func() { s.close(); db.Close() })
	queryDone := make(chan []Row, 1)
	go func() { queryDone <- db.Query("SELECT 1") }()
	waitWireEvent(t, s.startup, "startup request")
	closeDone := make(chan struct{})
	go func() { db.Close(); close(closeDone) }()
	waitWireEvent(t, closeDone, "DB.Close during authentication")
	waitWireEvent(t, queryDone, "query cancellation during authentication")
	waitWireEvent(t, s.closed, "original authentication socket close")
}

func TestCancellationClosesOriginalSocketWhenServerIgnoresCancel(t *testing.T) {
	for _, inRows := range []bool{false, true} {
		name := "query"
		if inRows {
			name = "result_stream"
		}
		t.Run(name, func(t *testing.T) {
			s := newWireTestServer(t, false, inRows)
			db := s.database(30)
			t.Cleanup(func() { s.close(); db.Close() })
			if rows := db.Query("SELECT 1"); len(rows) != 1 || rows[0].Str(0) != "1" {
				t.Fatalf("wire preflight rows=%v", rows)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan []Row, 1)
			go func() { done <- db.QueryContext(ctx, "SELECT stall") }()
			waitWireEvent(t, s.query, "stalled query")
			cancel()
			select {
			case rows := <-done:
				if rows != nil {
					t.Fatalf("canceled query returned rows: %v", rows)
				}
			case <-time.After(500 * time.Millisecond):
				t.Fatal("query remained blocked after cancellation")
			}
			waitWireEvent(t, s.closed, "original query socket close")
		})
	}
}

func TestCancelStopsNoReturnOnOriginalSocket(t *testing.T) {
	s := newWireTestServer(t, false, false)
	db := s.database(30)
	t.Cleanup(func() { s.close(); db.Close() })
	if rows := db.Query("SELECT 1"); len(rows) != 1 {
		t.Fatalf("preflight rows=%v", rows)
	}
	done := make(chan bool, 1)
	go func() { done <- db.NoReturn("SELECT stall") }()
	waitWireEvent(t, s.query, "stalled statement")
	db.Cancel()
	if ok := waitWireEvent(t, done, "statement cancellation"); ok {
		t.Fatal("canceled statement succeeded")
	}
	waitWireEvent(t, s.closed, "original statement socket close")
}

func TestDeadlineCoversTLSNegotiation(t *testing.T) {
	s := newWireTestServer(t, true, false)
	db := s.database(0.08)
	db.cfg = db.cfg.With("main.sslmode", "require")
	t.Cleanup(func() { s.close(); db.Close() })
	done := make(chan []Row, 1)
	go func() { done <- db.Query("SELECT 1") }()
	waitWireEvent(t, s.startup, "SSL negotiation request")
	if rows := waitWireEvent(t, done, "TLS negotiation timeout"); rows != nil {
		t.Fatalf("stalled TLS negotiation returned rows: %v", rows)
	}
	waitWireEvent(t, s.closed, "TLS negotiation socket close")
}

func TestConnectionStartupLimitsAndNamesSession(t *testing.T) {
	s := newWireTestServer(t, false, false)
	db := s.database(0.5)
	t.Cleanup(func() { s.close(); db.Close() })
	if rows := db.Query("SELECT 1"); len(rows) != 1 {
		t.Fatalf("preflight rows=%v", rows)
	}
	params := waitWireEvent(t, s.startup, "startup parameters")
	if params["application_name"] != "gstop" {
		t.Errorf("application_name=%q, want gstop", params["application_name"])
	}
	if params["statement_timeout"] != "500" {
		t.Errorf("statement_timeout=%q, want 500 milliseconds", params["statement_timeout"])
	}
}

func TestTargetDatabaseContextRoutesAndReusesMainConnection(t *testing.T) {
	s := newWireTestServer(t, false, false)
	db := s.database(0.5)
	t.Cleanup(func() { s.close(); db.Close() })
	queryer, ok := any(db).(interface {
		QueryOnDatabaseContext(context.Context, string, string) []Row
	})
	if !ok {
		t.Fatal("gateway does not expose bounded target-database queries")
	}
	for _, database := range []string{"postgres", "postgres", "other database"} {
		if rows := queryer.QueryOnDatabaseContext(context.Background(), database, "SELECT 1"); len(rows) != 1 {
			t.Fatalf("target %q rows=%v", database, rows)
		}
	}
	first := waitWireEvent(t, s.startup, "main connection")
	second := waitWireEvent(t, s.startup, "cross-database connection")
	if first["database"] != "postgres" || second["database"] != "other database" {
		t.Fatalf("connected databases=%q/%q", first["database"], second["database"])
	}
	select {
	case params := <-s.startup:
		t.Fatalf("main database was not reused: %+v", params)
	default:
	}
}

func TestTargetDatabaseReadOnlyTransactionRollsBack(t *testing.T) {
	s := newWireTestServer(t, false, false)
	db := s.database(0.5)
	t.Cleanup(func() { s.close(); db.Close() })
	queryer, ok := any(db).(interface {
		QueryOnDatabaseReadOnlyContext(context.Context, string, string) []Row
	})
	if !ok {
		t.Fatal("gateway does not expose bounded read-only target-database queries")
	}
	if rows := queryer.QueryOnDatabaseReadOnlyContext(context.Background(), "other database", "EXPLAIN SELECT 1"); len(rows) != 1 {
		t.Fatalf("read-only explain rows=%v", rows)
	}
	params := waitWireEvent(t, s.startup, "read-only target connection")
	if params["database"] != "other database" {
		t.Fatalf("read-only target database=%q", params["database"])
	}
	for _, want := range []string{"BEGIN READ ONLY", "EXPLAIN SELECT 1", "ROLLBACK"} {
		if query := waitWireEvent(t, s.commands, want); query != want {
			t.Fatalf("wire query=%q, want %q", query, want)
		}
	}
	waitWireEvent(t, s.closed, "read-only connection close")
}

func TestReadOnlyDeadlineCoversBeginQueryAndRollback(t *testing.T) {
	for _, stall := range []string{"BEGIN READ ONLY", "SELECT stall", "ROLLBACK"} {
		t.Run(stall, func(t *testing.T) {
			s := newWireTestServer(t, false, false, wireTestOptions{stallCommands: []string{stall}})
			db := s.database(30)
			t.Cleanup(func() { s.close(); db.Close() })
			ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
			defer cancel()
			query := "EXPLAIN SELECT 1"
			if stall == "SELECT stall" {
				query = stall
			}
			done := make(chan []Row, 1)
			go func() { done <- db.QueryOnDatabaseReadOnlyContext(ctx, "other database", query) }()
			waitWireEvent(t, s.query, "stalled transaction operation")
			if rows := waitWireEvent(t, done, "read-only timeout"); rows != nil {
				t.Fatalf("stalled transaction returned rows: %v", rows)
			}
			waitWireEvent(t, s.closed, "read-only socket close")
			params := waitWireEvent(t, s.startup, "read-only startup")
			limit, err := strconv.Atoi(params["statement_timeout"])
			if err != nil || limit < 1 || limit > 80 {
				t.Fatalf("read-only statement_timeout=%q exceeds caller budget", params["statement_timeout"])
			}
		})
	}
}

func TestFinishedContextDoesNotCloseReusedConnection(t *testing.T) {
	s := newWireTestServer(t, false, false)
	db := s.database(1)
	t.Cleanup(func() { s.close(); db.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	if rows := db.QueryContext(ctx, "SELECT 1"); len(rows) != 1 {
		t.Fatalf("first query rows=%v", rows)
	}
	cancel()
	if rows := db.Query("SELECT 1"); len(rows) != 1 {
		t.Fatalf("reused connection query rows=%v", rows)
	}
	waitWireEvent(t, s.startup, "initial connection")
	select {
	case params := <-s.startup:
		t.Fatalf("completed operation cancellation closed the shared connection: %+v", params)
	default:
	}
}

func TestCallerDeadlineDoesNotWaitForAnotherCompatibilityProbe(t *testing.T) {
	s := newWireTestServer(t, false, false, wireTestOptions{stallCommands: []string{viewCompatibilityCatalogQuery}})
	db := s.database(30)
	db.viewProfileDetected = false
	t.Cleanup(func() { s.close(); db.Close() })
	firstDone := make(chan []Row, 1)
	go func() { firstDone <- db.Query("SELECT 1") }()
	waitWireEvent(t, s.query, "compatibility probe")
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	done := make(chan []Row, 1)
	go func() { done <- db.QueryContext(ctx, "SELECT 1") }()
	if rows := waitWireEvent(t, done, "caller deadline while compatibility probe is locked"); rows != nil {
		t.Fatalf("canceled compatibility wait returned rows: %v", rows)
	}
	db.Cancel()
	waitWireEvent(t, firstDone, "initial compatibility probe cancellation")
}

func TestBoundedConnectionsUsePGPassForMainAndOtherDatabases(t *testing.T) {
	s := newWireTestServer(t, false, false, wireTestOptions{passwordAuth: true})
	db := s.database(1)
	t.Cleanup(func() { s.close(); db.Close() })
	_, port, _ := net.SplitHostPort(s.listener.Addr().String())
	path := filepath.Join(t.TempDir(), "pgpass")
	if err := os.WriteFile(path, []byte("127.0.0.1:"+port+":*:wire_test:local-test-password\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PGPASSWORD", "")
	t.Setenv("PGPASSFILE", path)
	for _, database := range []string{"postgres", "other database"} {
		if rows := db.QueryOnDatabaseContext(context.Background(), database, "SELECT 1"); len(rows) != 1 {
			t.Fatalf("pgpass target %q rows=%v", database, rows)
		}
		if password := waitWireEvent(t, s.password, "password authentication"); password != "local-test-password" {
			t.Fatal("driver did not use the configured pgpass entry")
		}
	}
}

type wireTestServer struct {
	listener net.Listener
	startup  chan map[string]string
	query    chan struct{}
	closed   chan struct{}
	commands chan string
	password chan string
	conns    sync.Map
	wg       sync.WaitGroup
}

type wireTestOptions struct {
	stallCommands []string
	passwordAuth  bool
}

func newWireTestServer(t *testing.T, stallStartup, streamRows bool, options ...wireTestOptions) *wireTestServer {
	t.Helper()
	var opts wireTestOptions
	if len(options) > 0 {
		opts = options[0]
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &wireTestServer{
		listener: listener, startup: make(chan map[string]string, 16),
		query: make(chan struct{}, 16), closed: make(chan struct{}, 16), commands: make(chan string, 32),
		password: make(chan string, 16),
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			s.conns.Store(conn, struct{}{})
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				defer conn.Close()
				defer s.conns.Delete(conn)
				_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
				packet, err := readWirePacket(conn)
				if err != nil || len(packet) < 4 {
					return
				}
				if binary.BigEndian.Uint32(packet) == 80877102 {
					// Deliberately never acknowledge CancelRequest. Neither this
					// socket nor the original query produces a server response.
					_, _ = io.Copy(io.Discard, conn)
					return
				}
				parts := strings.Split(string(packet[4:]), "\x00")
				params := make(map[string]string)
				for i := 0; i+1 < len(parts); i += 2 {
					params[parts[i]] = parts[i+1]
				}
				s.startup <- params
				defer func() { s.closed <- struct{}{} }()
				if stallStartup {
					_, _ = io.Copy(io.Discard, conn)
					return
				}
				if opts.passwordAuth {
					writeWireMessage(conn, 'R', []byte{0, 0, 0, 3})
					var kind [1]byte
					if _, err := io.ReadFull(conn, kind[:]); err != nil || kind[0] != 'p' {
						return
					}
					password, err := readWirePacket(conn)
					if err != nil {
						return
					}
					s.password <- strings.TrimSuffix(string(password), "\x00")
				}
				writeWireMessage(conn, 'R', []byte{0, 0, 0, 0})
				writeWireMessage(conn, 'K', []byte{0, 0, 0, 42, 0, 0, 0, 43})
				writeWireMessage(conn, 'Z', []byte{'I'})
				status := byte('I')
				for {
					var kind [1]byte
					if _, err := io.ReadFull(conn, kind[:]); err != nil || kind[0] == 'X' {
						return
					}
					body, err := readWirePacket(conn)
					if err != nil {
						return
					}
					if kind[0] != 'Q' {
						return
					}
					query := strings.TrimSuffix(string(body), "\x00")
					s.commands <- query
					if query == ";" {
						writeWireMessage(conn, 'I', nil)
						writeWireMessage(conn, 'Z', []byte{'I'})
						continue
					}
					stall := query == "SELECT stall"
					for _, command := range opts.stallCommands {
						stall = stall || command == query
					}
					if stall {
						if streamRows {
							writeWireRowDescription(conn)
							writeWireMessage(conn, 'D', []byte{0, 1, 0, 0, 0, 1, '1'})
						}
						s.query <- struct{}{}
						_, _ = io.Copy(io.Discard, conn)
						return
					}
					if strings.HasPrefix(query, "BEGIN") || query == "ROLLBACK" {
						tag := "BEGIN"
						status = 'T'
						if query == "ROLLBACK" {
							tag, status = "ROLLBACK", 'I'
						}
						writeWireMessage(conn, 'C', []byte(tag+"\x00"))
						writeWireMessage(conn, 'Z', []byte{status})
						continue
					}
					writeWireRowDescription(conn)
					writeWireMessage(conn, 'D', []byte{0, 1, 0, 0, 0, 1, '1'})
					writeWireMessage(conn, 'C', []byte("SELECT 1\x00"))
					writeWireMessage(conn, 'Z', []byte{status})
				}
			}()
		}
	}()
	return s
}

func (s *wireTestServer) database(timeout float64) *DB {
	_, port, _ := net.SplitHostPort(s.listener.Addr().String())
	portNumber, _ := strconv.Atoi(port)
	db := New(config.FromMap(map[string]any{"main": map[string]any{
		"host": "127.0.0.1", "port": portNumber, "user": "wire_test",
		"collect_timeout": timeout, "connect_timeout": 1,
	}}), logging.New("wire-timeout-test", ""))
	db.kindDetected, db.viewProfileDetected = true, true
	return db
}

func (s *wireTestServer) close() {
	_ = s.listener.Close()
	s.conns.Range(func(conn, _ any) bool { _ = conn.(net.Conn).Close(); return true })
	s.wg.Wait()
}

func waitWireEvent[T any](t *testing.T, ch <-chan T, name string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("timed out waiting for %s", name)
		var zero T
		return zero
	}
}

func readWirePacket(conn net.Conn) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[:])
	if size < 4 || size > 1<<20 {
		return nil, io.ErrUnexpectedEOF
	}
	body := make([]byte, size-4)
	_, err := io.ReadFull(conn, body)
	return body, err
}

func writeWireMessage(conn net.Conn, kind byte, body []byte) {
	message := make([]byte, 5+len(body))
	message[0] = kind
	binary.BigEndian.PutUint32(message[1:5], uint32(4+len(body)))
	copy(message[5:], body)
	_, _ = conn.Write(message)
}

func writeWireRowDescription(conn net.Conn) {
	// One text-format int4 column named value, from no table.
	writeWireMessage(conn, 'T', []byte{0, 1, 'v', 'a', 'l', 'u', 'e', 0,
		0, 0, 0, 0, 0, 0, 0, 0, 0, 23, 0, 4, 255, 255, 255, 255, 0, 0})
}
