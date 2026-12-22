package dbconn

import (
	"context"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Keep the filter in SQL: NULL query text must remain a separate group, and
// MAX(query) must use the database's collation rather than Go string ordering.
const statementSnapshotQuery = `SELECT unique_sql_id, current_database(), user_name,
    (query !~* '^\s*(start transaction|begin|commit|end)\s*;?\s*$'),
    SUM(n_calls), SUM(n_soft_parse), SUM(db_time), SUM(cpu_time), MAX(query)
FROM dbe_perf.statement
GROUP BY unique_sql_id, user_name,
    (query !~* '^\s*(start transaction|begin|commit|end)\s*;?\s*$');`

type statementProjection uint8

const (
	statementSession statementProjection = iota + 1
	statementPlan
	statementHealth
)

// Tokenize only for exact shape matching, never for executing rewritten caller
// SQL. Quoted text stays byte-for-byte intact; in particular \s and \S inside
// a regular expression cannot be made equivalent by case normalization.
var statementSQLTokens = regexp.MustCompile(`'([^']|'')*'|"([^"]|"")*"|[a-zA-Z_][a-zA-Z0-9_$]*|[!~*]+|\S`)

var statementQueryForms = map[string]statementProjection{
	statementSQLForm(`SELECT unique_sql_id, SUM(n_calls), SUM(n_soft_parse) FROM dbe_perf.statement GROUP BY unique_sql_id;`): statementSession,
	statementSQLForm(`SELECT unique_sql_id, SUM(n_calls), SUM(db_time), SUM(cpu_time)
FROM dbe_perf.statement
WHERE query !~* '^\s*(start transaction|begin|commit|end)\s*;?\s*$'
GROUP BY unique_sql_id;`): statementPlan,
	statementSQLForm(`SELECT unique_sql_id, current_database(), user_name,
SUM(n_calls), SUM(db_time), MAX(query)
FROM dbe_perf.statement
WHERE query !~* '^\s*(start transaction|begin|commit|end)\s*;?\s*$'
GROUP BY unique_sql_id, user_name;`): statementHealth,
}

func statementSQLForm(query string) string {
	tokens := statementSQLTokens.FindAllString(query, -1)
	if len(tokens) > 0 && tokens[len(tokens)-1] == ";" {
		tokens = tokens[:len(tokens)-1]
	}
	for i, token := range tokens {
		if token[0] != '\'' && token[0] != '"' {
			tokens[i] = strings.ToLower(token)
		}
	}
	return strings.Join(tokens, "\x00")
}

// statementCache owns one immutable full statistics snapshot. Its zero value
// is ready for use. Projections are newly allocated, so neither a loader nor a
// caller can mutate the snapshot observed by another monitor.
type statementCache struct {
	mu       sync.Mutex
	rows     []Row
	loadedAt time.Time
	flight   *statementLoad
	byCycle  bool
}

type statementLoad struct {
	done chan struct{}
	rows []Row
}

// beginCycle switches this cache to explicit sampling rounds. Clearing a
// completed snapshot prevents a slow preceding load's TTL from extending into
// the next timer tick. An in-flight load remains shared: its eventual result
// serves the current round and any existing waiters. This never waits on SQL.
func (c *statementCache) beginCycle() {
	c.mu.Lock()
	c.byCycle = true
	c.rows = nil
	c.loadedAt = time.Time{}
	c.mu.Unlock()
}

func (c *statementCache) query(ctx context.Context, sql string, ttl time.Duration, load func(context.Context, string) []Row) ([]Row, bool) {
	projection, handled := statementQueryForms[statementSQLForm(sql)]
	if !handled {
		return nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, true
	}

	c.mu.Lock()
	if c.rows != nil && (c.byCycle || ttl > 0 && time.Since(c.loadedAt) < ttl) {
		rows := c.rows
		c.mu.Unlock()
		return statementProject(ctx, rows, projection), true
	}
	if flight := c.flight; flight != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, true
		case <-flight.done:
			return statementProject(ctx, flight.rows, projection), true
		}
	}
	// Expiry discards the previous success even if the replacement load fails.
	c.rows = nil
	c.loadedAt = time.Time{}
	flight := &statementLoad{done: make(chan struct{})}
	c.flight = flight
	c.mu.Unlock()

	rows := load(ctx, statementSnapshotQuery)
	if ctx.Err() != nil {
		rows = nil
	}
	rows = statementCloneRows(rows)
	c.mu.Lock()
	if rows != nil {
		c.rows = rows
		c.loadedAt = time.Now()
	}
	flight.rows = rows
	c.flight = nil
	close(flight.done)
	c.mu.Unlock()
	return statementProject(ctx, rows, projection), true
}

func statementCloneRows(rows []Row) []Row {
	if rows == nil {
		return nil
	}
	copyRows := make([]Row, len(rows))
	for i, row := range rows {
		if len(row) != 9 {
			return nil
		}
		copyRows[i] = make(Row, len(row))
		for j, value := range row {
			copyRows[i][j] = statementCloneValue(value)
		}
	}
	return copyRows
}

func statementCloneValue(value any) any {
	if bytes, ok := value.([]byte); ok {
		return append([]byte(nil), bytes...)
	}
	return value
}

func statementProject(ctx context.Context, rows []Row, projection statementProjection) []Row {
	if rows == nil || ctx.Err() != nil {
		return nil
	}
	out := make([]Row, 0, len(rows))
	if projection == statementHealth {
		for _, row := range rows {
			if !statementIncluded(row) {
				continue
			}
			out = append(out, Row{
				statementCloneValue(row[0]), statementCloneValue(row[1]), statementCloneValue(row[2]),
				statementCloneValue(row[4]), statementCloneValue(row[6]), statementCloneValue(row[8]),
			})
		}
		return out
	}

	// SUMs from different users and filter groups must be recombined exactly.
	// In particular numeric values returned as text can exceed both float64's
	// integer precision and int64's range.
	type group struct {
		id   any
		sums [3]statementSum
	}
	type key struct {
		id   string
		null bool
	}
	groups := make([]group, 0, len(rows))
	indexes := make(map[key]int, len(rows))
	columns := []int{4, 5}
	if projection == statementPlan {
		columns = []int{4, 6, 7}
	}
	for _, row := range rows {
		if projection == statementPlan && !statementIncluded(row) {
			continue
		}
		id := row.Str(0)
		if intID, ok := row[0].(int); ok {
			id = strconv.Itoa(intID)
		}
		k := key{id: id, null: row.IsNull(0)}
		index, found := indexes[k]
		if !found {
			index = len(groups)
			indexes[k] = index
			groups = append(groups, group{id: statementCloneValue(row[0])})
		}
		for i, column := range columns {
			if !groups[index].sums[i].add(row[column]) {
				return nil
			}
		}
	}
	for _, group := range groups {
		row := make(Row, len(columns)+1)
		row[0] = group.id
		for i := range columns {
			row[i+1] = group.sums[i].result()
		}
		out = append(out, row)
	}
	return out
}

func statementIncluded(row Row) bool {
	value := row.Str(3)
	return value == "t" || value == "true"
}

type statementSum struct {
	value big.Rat
	seen  bool
}

func (sum *statementSum) add(value any) bool {
	if value == nil {
		return true // SUM ignores NULL, but an all-NULL group stays NULL.
	}
	var text string
	switch value := value.(type) {
	case int:
		text = strconv.Itoa(value)
	case int64:
		text = strconv.FormatInt(value, 10)
	case float64:
		text = strconv.FormatFloat(value, 'f', -1, 64)
	case string:
		text = value
	case []byte:
		text = string(value)
	default:
		return false
	}
	var number big.Rat
	if _, ok := number.SetString(strings.TrimSpace(text)); !ok {
		return false
	}
	sum.value.Add(&sum.value, &number)
	sum.seen = true
	return true
}

func (sum *statementSum) result() any {
	if !sum.seen {
		return nil
	}
	if sum.value.IsInt() {
		if sum.value.Num().IsInt64() {
			return sum.value.Num().Int64()
		}
		return sum.value.Num().String()
	}
	// Database numerics have finite decimal expansions. The denominator's bit
	// length bounds the decimal places needed to represent their sum exactly.
	return strings.TrimRight(strings.TrimRight(sum.value.FloatString(sum.value.Denom().BitLen()), "0"), ".")
}
