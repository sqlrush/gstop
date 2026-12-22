package dbconn

import (
	"strconv"
	"strings"
	"time"

	"gstop/internal/config"
)

// buildDSN assembles a lib/pq keyword DSN for the given database from config.
//
// Fidelity to the original: the Python tool called psycopg2.connect with only
// dbname/port/user (and password when not password-free), letting libpq read
// the host/socket from the deploy user's environment (gauss_env_file). We mirror
// that by omitting host unless main.host is explicitly configured, so PGHOST and
// friends still drive a peer-authenticated unix-socket connection. sslmode and
// connect_timeout default sensibly and are overridable.
func buildDSN(cfg *config.Config, database string) string {
	parts := []string{
		kv("dbname", database),
		kv("port", strconv.Itoa(cfg.GetInt("main.port", 8000))),
		kv("user", cfg.GetString("main.user", "rdsAdmin")),
		kv("sslmode", cfg.GetString("main.sslmode", "disable")),
		kv("connect_timeout", strconv.Itoa(cfg.GetInt("main.connect_timeout", 5))),
		kv("application_name", "gstop"),
		kv("statement_timeout", statementTimeout(config.CollectTimeout(cfg))),
	}

	if host := cfg.GetString("main.host", ""); host != "" {
		parts = append(parts, kv("host", host))
	}
	if !cfg.GetBool("main.password_free", true) {
		parts = append(parts, kv("password", cfg.GetString("main.db_password", "")))
	}
	return strings.Join(parts, " ")
}

func statementTimeout(timeout time.Duration) string {
	// Startup parameters apply to this session only, including every reconnect
	// and short-lived cross-database connection. Round up sub-millisecond values
	// because zero disables the server guard.
	timeoutMS := timeout.Milliseconds()
	if timeout%time.Millisecond != 0 {
		timeoutMS++
	}
	if timeoutMS < 1 {
		timeoutMS = 1
	}
	if timeoutMS > 1<<31-1 {
		timeoutMS = 1<<31 - 1
	}
	return strconv.FormatInt(timeoutMS, 10)
}

// kv renders a single lib/pq keyword=value pair with the value single-quoted and
// backslashes/quotes escaped, so values containing spaces or special characters
// are transmitted verbatim.
func kv(key, value string) string {
	escaped := strings.ReplaceAll(value, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `'`, `\'`)
	return key + "='" + escaped + "'"
}
