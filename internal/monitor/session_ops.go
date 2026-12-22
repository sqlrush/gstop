package monitor

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"gstop/internal/model"
	"gstop/internal/tui"
)

// TerminateSelected terminates the currently selected session after a second
// confirmation. Port of session.terminate_selected_session.
func (m *SessionMonitor) TerminateSelected(screen *tui.Screen, cursorY int) {
	if !m.terminationEnabled() {
		return
	}
	row, ok := m.selectedSessionRow(cursorY)
	if !ok {
		return
	}
	if !tui.TerminateConfirmTarget(screen, 0, cursorY, sessionIdentityLabel(row)) {
		return
	}
	m.terminateSessionRows([]model.SessionRow{row}, 0)
}

// TerminateAll terminates every session sharing the selected row's unique SQL id.
// Port of session.terminate_all_sessions.
func (m *SessionMonitor) TerminateAll(screen *tui.Screen, cursorY int) {
	if !m.terminationEnabled() {
		return
	}
	row, ok := m.selectedSessionRow(cursorY)
	if !ok {
		return
	}
	sqlID, ok := sInt64(row.Get(model.SIdxSQLID))
	if !ok || sqlID == 0 {
		m.deps.Logger.Error("Cannot terminate the sessions with SQL ID is 0")
		return
	}
	rows := m.sessionsWithSQLID(sqlID)
	label := fmt.Sprintf("%s; terminate %d snapshot sessions with SQL ID %d", sessionIdentityLabel(row), len(rows), sqlID)
	if len(rows) == 0 || !tui.TerminateConfirmTarget(screen, 0, cursorY, label) {
		return
	}
	m.terminateSessionRows(rows, sqlID)
}

func (m *SessionMonitor) terminationEnabled() bool {
	return m.deps.Cfg != nil && m.deps.Cfg.GetBool("main.support_terminate", false)
}

func sessionIdentityLabel(row model.SessionRow) string {
	return fmt.Sprintf("PID %s  USER %s  DB %s  SESSION %s",
		row.Display(model.SIdxPID), row.Display(model.SIdxUser),
		row.Display(model.SIdxDatabase), row.Display(model.SIdxSessionID))
}

// sessionIdentityPredicate rejects identities that cannot distinguish a reused
// PID and escapes every text value before it becomes part of a SQL literal.
func sessionIdentityPredicate(row model.SessionRow) (string, bool) {
	pid, pidOK := sInt64(row.Get(model.SIdxPID))
	sid := row.Display(model.SIdxSessionID)
	user, database := row.Display(model.SIdxUser), row.Display(model.SIdxDatabase)
	if !pidOK || pid <= 0 || sid == "" || sid == "0" || sid == "None" ||
		user == "" || user == "None" || database == "" || database == "None" {
		return "", false
	}
	literal := func(value string) string {
		value = strings.ReplaceAll(value, "\\", "\\\\")
		return "E'" + strings.ReplaceAll(value, "'", "''") + "'"
	}
	return fmt.Sprintf("pid = %d AND sessionid::text = %s AND usename = %s AND datname = %s",
		pid, literal(sid), literal(user), literal(database)), true
}

// terminateSessionRows rechecks the confirmed identities in the same statement
// that terminates them. Newly appeared sessions and changed SQL IDs are excluded.
func (m *SessionMonitor) terminateSessionRows(rows []model.SessionRow, sqlID int64) bool {
	if !m.terminationEnabled() || len(rows) == 0 {
		return false
	}
	predicates := make([]string, 0, len(rows))
	for _, row := range rows {
		predicate, ok := sessionIdentityPredicate(row)
		if !ok {
			m.deps.Logger.Warning("Cannot terminate session with incomplete identity: %s", sessionIdentityLabel(row))
			return false
		}
		predicates = append(predicates, "("+predicate+")")
	}
	query := "SELECT pg_terminate_session(pid, sessionid) FROM pg_stat_activity WHERE (" + strings.Join(predicates, " OR ") + ")"
	if sqlID != 0 {
		query += fmt.Sprintf(" AND unique_sql_id = %d", sqlID)
	}
	return m.executeGuardedTermination(query + ";")
}

func (m *SessionMonitor) executeGuardedTermination(query string) bool {
	m.deps.Logger.Warning("Exec guarded session termination: %s", query)
	rows := m.query(context.Background(), query)
	succeeded := false
	for _, row := range rows {
		succeeded = succeeded || isGranted(row.Col(0))
	}
	return succeeded
}

func (m *SessionMonitor) sessionsWithSQLID(sqlID int64) []model.SessionRow {
	m.mu.Lock()
	defer m.mu.Unlock()
	var matches []model.SessionRow
	for _, row := range m.viewRowsLocked() {
		if id, ok := sInt64(row.Get(model.SIdxSQLID)); ok && id == sqlID {
			if _, valid := sessionIdentityPredicate(row); valid {
				matches = append(matches, row)
			}
		}
	}
	return copySessionRows(matches)
}

func (m *SessionMonitor) sessionRowByPID(pid any) (model.SessionRow, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range m.viewRowsLocked() {
		if samePID(row.Get(model.SIdxPID), pid) {
			return copySessionRows([]model.SessionRow{row})[0], true
		}
	}
	return nil, false
}

// blockerPIDSet provides O(1) holder lookup while classifying a session snapshot.
// Values that are blank, NULL, or nonnumeric never enter the set.
type blockerPIDSet map[int64]struct{}

func newBlockerPIDSet(values []any) blockerPIDSet {
	set := make(blockerPIDSet, len(values))
	for _, value := range values {
		if id, ok := sInt64(value); ok {
			set[id] = struct{}{}
		}
	}
	return set
}

func (s blockerPIDSet) contains(value any) bool {
	id, ok := sInt64(value)
	if !ok {
		return false
	}
	_, ok = s[id]
	return ok
}

// sortKeyGreater orders a before b for a descending sort, comparing numerically
// when both values are numeric and lexically otherwise (nil sorts as "").
func sortKeyGreater(a, b any) bool {
	af, aok := sFloat(a)
	bf, bok := sFloat(b)
	if aok && bok {
		return af > bf
	}
	return sortStr(a) > sortStr(b)
}

func sortStr(v any) string {
	if v == nil {
		return ""
	}
	return model.DisplayValue(v)
}

func containsInt64(list []int64, v int64) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// sInt64 coerces a dynamically-typed cell to int64.
func sInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int:
		return int64(x), true
	case float64:
		return int64(x), true
	case []byte:
		return parseInt64(string(x))
	case string:
		return parseInt64(x)
	}
	return 0, false
}

// sFloat coerces a dynamically-typed cell to float64.
func sFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case []byte:
		return parseFloat64(string(x))
	case string:
		return parseFloat64(x)
	}
	return 0, false
}

func parseInt64(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return n, true
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return int64(f), true
	}
	return 0, false
}

func parseFloat64(s string) (float64, bool) {
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f, err == nil
}

// sTruncate returns the first n runes of s, or "" when n <= 0, matching the
// Python slice s[:width-1].
func sTruncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}
