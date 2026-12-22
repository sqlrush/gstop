package monitor

import (
	"context"
	"fmt"
	"strings"

	"gstop/internal/dbcompat"
	"gstop/internal/model"
	"gstop/internal/tui"
)

// detailsExtraRows is how much taller the details pad is than the session pad,
// borrowing the emergency window area (self.height + 20 in the original).
const detailsExtraRows = 20

// lineWriter accumulates lines into a pad, tracking the next row and stopping at
// the pad height, reproducing the print_string_to_pad closure.
type lineWriter struct {
	pad    *tui.Pad
	y      int
	height int
}

// line writes text at the current row and advances. A prefix (used for block-tree
// branches) is drawn first, then the text one column past it.
func (w *lineWriter) line(text string, style model.Style) {
	w.prefixed("", text, style)
}

func (w *lineWriter) prefixed(prefix, text string, style model.Style) {
	if w.y >= w.height {
		return
	}
	x := 0
	if prefix != "" {
		w.pad.AddStr(w.y, 0, prefix, model.Normal)
		x = len(prefix) + 1
	}
	if text != "" {
		w.pad.AddStr(w.y, x, text, style)
	}
	w.y++
}

// PrintMoreDetails renders the session detail panel for the selected row and runs
// its command menu until the user quits. Port of session.print_more_details.
func (m *SessionMonitor) PrintMoreDetails(screen *tui.Screen, cursorY int) {
	row, ok := m.selectedSessionRow(cursorY)
	if !ok {
		return
	}
	pad := tui.NewPad(m.height+detailsExtraRows, m.width)
	for {
		w := &lineWriter{pad: pad, y: 0, height: m.height + detailsExtraRows}
		pad.Clear()

		m.drawDetailHeader(w, row)
		sessionPID := row.Get(model.SIdxPID)
		_, lockHolder, sqlIDs := m.printBlockedTree(w, sessionPID)
		if lockHolder == "" {
			w.line("", model.Normal)
		}
		m.drawDetailMenu(w, lockHolder)

		pad.Blit(screen.Raw(), m.beginX, m.beginY)
		screen.Show()

		key, ok := screen.GetKey(tui.BlockForever)
		if !ok {
			continue
		}
		screen.FlushInput()
		if m.handleDetailKey(screen, key, row, sessionPID, sqlIDs, lockHolder, w) {
			return
		}
	}
}

// drawDetailHeader renders the session's descriptive fields.
func (m *SessionMonitor) drawDetailHeader(w *lineWriter, row model.SessionRow) {
	header := "SESSION DETAILS"
	w.line(header+strings.Repeat(" ", max0(m.width-1-len(header))), model.Style{Pair: model.PairReverse})
	w.line(fmt.Sprintf("DATABASE: %v    USERNAME: %v    CLIENT_ADDR: %v    CLIENT_PORT: %v    CLIENT_HOSTNAME: %v",
		row.Display(model.SIdxDatabase), row.Display(model.SIdxUser), row.Display(model.SIdxClientAddr),
		row.Display(model.SIdxClientPort), row.Display(model.SIdxClientHost)), model.Normal)
	w.line(fmt.Sprintf("SESSION_ID: %v    QUERY_START: %v    XACT_START: %v",
		row.Display(model.SIdxSessionID), row.Display(model.SIdxQueryStart), row.Display(model.SIdxXactStart)), model.Normal)
	sqlText := sTruncate(row.Display(model.SIdxSQL), 110)
	w.line(fmt.Sprintf("SQL_ID: %v    SQL_TEXT: %v", row.Display(model.SIdxSQLID), sqlText), model.Normal)
	w.line("", model.Normal)
}

// drawDetailMenu renders the support-command menu, gated on the terminate switch
// and whether a lock holder was found.
func (m *SessionMonitor) drawDetailMenu(w *lineWriter, lockHolder string) {
	support := m.deps.Cfg.GetBool("main.support_terminate", false)
	w.line("[SUPPORT COMMANDS]", model.Normal)
	w.line("  [1] Print the full SQL text", model.Normal)
	w.line("  [2] Print the execution plan", model.Normal)
	if support {
		w.line("  [3] Terminate single selected session", model.Normal)
		w.line("  [4] Terminate part of sessions with same SQL id", model.Normal)
		w.line("  [5] Terminate all sessions with same SQL id", model.Normal)
	}
	if lockHolder != "" {
		if support {
			w.line(fmt.Sprintf("  [6] Terminate the blocker session '%s'", lockHolder), model.Normal)
		}
		w.line("  [7] Print the full SQL text of block tree", model.Normal)
	}
	w.line("  [*] Quit", model.Normal)
	w.line("", model.Normal)
}

// handleDetailKey applies one menu keypress; returns true to leave the panel.
func (m *SessionMonitor) handleDetailKey(screen *tui.Screen, key tui.Key, row model.SessionRow, sessionPID any, sqlIDs []any, lockHolder string, w *lineWriter) bool {
	support := m.deps.Cfg.GetBool("main.support_terminate", false)
	sessionID := row.Get(model.SIdxSessionID)
	confirmY := m.beginY + w.y
	quit := false
	onQuit := func() { quit = true }

	switch {
	case key.IsRune('1'):
		return m.printDetailSQLText(screen, sessionID)
	case key.IsRune('2'):
		return m.printExecutePlan(screen, row)
	case key.IsRune('3') && support:
		if tui.TerminateConfirmTarget(screen, 0, confirmY, sessionIdentityLabel(row), onQuit) {
			m.terminateSessionRows([]model.SessionRow{row}, 0)
		}
	case key.IsRune('4') && support:
		return m.terminateSameSQLID(screen, row, confirmY, true)
	case key.IsRune('5') && support:
		return m.terminateSameSQLID(screen, row, confirmY, false)
	case key.IsRune('6') && support && lockHolder != "":
		blocker, found := m.sessionRowByPID(lockHolder)
		if found && tui.TerminateConfirmTarget(screen, 0, confirmY, "BLOCKER: "+sessionIdentityLabel(blocker), onQuit) {
			m.terminateBlockerSession(row, blocker)
		}
	case key.IsRune('7') && lockHolder != "":
		return m.printBlockTreeSQL(screen, sqlIDs, confirmY)
	default:
		return true
	}
	return quit
}

// terminateSameSQLID confirms an immutable set of sessions sharing the selected
// SQL id. The returned quit flag unwinds every enclosing detail overlay.
func (m *SessionMonitor) terminateSameSQLID(screen *tui.Screen, selected model.SessionRow, confirmY int, limited bool) bool {
	sqlID, _ := sInt64(selected.Get(model.SIdxSQLID))
	if sqlID == 0 {
		m.deps.Logger.Error("Cannot terminate the sessions with SQL ID is 0")
		return false
	}
	rows := m.sessionsWithSQLID(sqlID)
	quit := false
	onQuit := func() { quit = true }
	if limited {
		screen.SetString(0, confirmY, "Number of snapshot sessions to terminate: ", model.Normal)
		screen.Show()
		n := tui.GetInputNumber(screen, 42, confirmY, onQuit)
		if quit || n <= 0 {
			return quit
		}
		if n < len(rows) {
			rows = rows[:n]
		}
	}
	label := fmt.Sprintf("%s; terminate %d snapshot sessions with SQL ID %d", sessionIdentityLabel(selected), len(rows), sqlID)
	if len(rows) == 0 || !tui.TerminateConfirmTarget(screen, 0, confirmY, label, onQuit) {
		return quit
	}
	m.terminateSessionRows(rows, sqlID)
	return quit
}

// printBlockTreeSQL prompts for a block-tree entry number and prints that
// session's full SQL text.
func (m *SessionMonitor) printBlockTreeSQL(screen *tui.Screen, sqlIDs []any, confirmY int) bool {
	quit := false
	n := tui.GetInputNumber(screen, 22, confirmY, func() { quit = true })
	if quit {
		return true
	}
	if n >= 0 && n < len(sqlIDs) {
		return m.printDetailSQLText(screen, sqlIDs[n])
	}
	return false
}

// printExecutePlan shows the runtime and history execution plans in an overlay.
// Port of print_execute_plan.
func (m *SessionMonitor) printExecutePlan(screen *tui.Screen, row model.SessionRow) bool {
	pad := tui.NewPad(m.height+detailsExtraRows, m.width)
	w := &lineWriter{pad: pad, y: 0, height: m.height + detailsExtraRows}
	header := "SESSION DETAILS"
	w.line(header+strings.Repeat(" ", max0(m.width-1-len(header))), model.Style{Pair: model.PairReverse})

	w.line("[THE RUNTIME PLAN]", model.Normal)
	m.appendRuntimePlan(w, row, m.deps.DB.Kind())
	w.line("[THE STATEMENT HISTORY PLAN]", model.Normal)
	sqlID, _ := sInt64(row.Get(model.SIdxSQLID))
	if sqlID != 0 {
		q := fmt.Sprintf("SELECT query_plan FROM dbe_perf.statement_history WHERE start_time >= current_timestamp - interval '10 minutes' AND unique_query_id = '%d' ORDER BY start_time DESC LIMIT 1;", sqlID)
		m.appendPlan(w, q, "No recorded query plan in dbe_perf.statement_history.")
	}

	w.line("", model.Normal)
	w.line("Press any key to continue...", model.Normal)
	pad.Blit(screen.Raw(), m.beginX, m.beginY)
	screen.Show()
	key, _ := screen.GetKey(tui.BlockForever)
	screen.FlushInput()
	return key.IsRune('q')
}

// appendRuntimePlan writes the live runtime plan. On GaussDB it uses
// gs_get_explain(pid) (the actual plan of the running thread). openGauss has no
// such function, so this view directs the operator to recorded history without
// replanning the selected SQL.
func (m *SessionMonitor) appendRuntimePlan(w *lineWriter, row model.SessionRow, kind dbcompat.Kind) {
	if !dbcompat.SupportsGsGetExplain(kind) {
		w.line("Runtime plan unavailable on openGauss; use recorded history below.", model.Normal)
		return
	}
	_, active := m.validatedActiveQuery(row)
	if !active {
		w.line("The selected PID/session/SQL tuple is no longer active; runtime plan skipped.", model.Normal)
		return
	}
	sessionPID := row.Get(model.SIdxPID)
	if pid, ok := sInt64(sessionPID); ok && pid != 0 {
		m.appendPlan(w, fmt.Sprintf("SELECT * FROM gs_get_explain(%d);", pid), "No recorded query plan in gs_get_explain().")
	}
}

// validatedActiveQuery rechecks the complete selected identity immediately
// before runtime-plan lookup. This prevents PID reuse from showing the plan or
// SQL text of a different session after the user entered the details panel.
func (m *SessionMonitor) validatedActiveQuery(row model.SessionRow) (string, bool) {
	identity, identityOK := sessionIdentityPredicate(row)
	sqlID, sqlIDOK := sInt64(row.Get(model.SIdxSQLID))
	if !identityOK || !sqlIDOK || sqlID == 0 {
		return "", false
	}
	validation := fmt.Sprintf(
		"SELECT query FROM pg_stat_activity WHERE state = 'active'"+
			" AND (%s)"+
			" AND unique_sql_id = %d LIMIT 1;",
		identity, sqlID,
	)
	rows := m.query(context.Background(), validation)
	if len(rows) != 1 || len(rows[0]) != 1 {
		return "", false
	}
	return rows[0].Str(0), true
}

// fullQueryByPID returns the full (untruncated) query text of the session with
// the given pid from the raw session result.
func (m *SessionMonitor) fullQueryByPID(pid any) string {
	target, ok := sInt64(pid)
	if !ok {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range m.rawSessionRowsLocked() {
		if p, ok := row.Int(0); ok && p == target {
			return row.Str(5)
		}
	}
	return ""
}

// appendPlan runs a plan query and writes up to 20 non-empty lines, or a fallback.
func (m *SessionMonitor) appendPlan(w *lineWriter, query, fallback string) {
	rows := m.deps.DB.Query(query)
	if len(rows) == 0 || rows[0].Str(0) == "" {
		m.deps.Logger.Error("Exec query %s failed.", query)
		w.line(fallback, model.Normal)
		return
	}
	lines := strings.Split(rows[0].Str(0), "\n")
	for i, line := range lines {
		if i >= 20 {
			break
		}
		if line != "" {
			w.line(line, model.Normal)
		}
	}
}

// printDetailSQLText shows a session's full SQL text in an overlay. Port of
// print_detail_sql_text.
func (m *SessionMonitor) printDetailSQLText(screen *tui.Screen, sessionID any) bool {
	pad := tui.NewPad(m.height+detailsExtraRows, m.width)
	w := &lineWriter{pad: pad, y: 0, height: m.height + detailsExtraRows}
	header := "SESSION DETAILS"
	w.line(header+strings.Repeat(" ", max0(m.width-1-len(header))), model.Style{Pair: model.PairReverse})
	w.line("[THE SQL TEXT]", model.Normal)

	if text := m.sqlFullTextBySessionID(sessionID); text != "" {
		for _, line := range strings.Split(text, "\n") {
			w.line(line, model.Normal)
		}
	}
	w.line("", model.Normal)
	w.line("Press any key to continue...", model.Normal)
	pad.Blit(screen.Raw(), m.beginX, m.beginY)
	screen.Show()
	key, _ := screen.GetKey(tui.BlockForever)
	screen.FlushInput()
	return key.IsRune('q')
}

// sqlFullTextBySessionID returns the full query text for a session id from the
// raw result. Port of get_sql_full_text_by_session_id.
func (m *SessionMonitor) sqlFullTextBySessionID(sessionID any) string {
	target := model.DisplayValue(sessionID)
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range m.rawSessionRowsLocked() {
		if row.Str(3) == target {
			return row.Str(5)
		}
	}
	return ""
}

// sqlTextByPID returns the displayed SQL for a pid from the current rows. Port of
// get_sql_text_by_pid.
func (m *SessionMonitor) sqlTextByPID(pid any) string {
	target, ok := sInt64(pid)
	if !ok {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, row := range m.viewRowsLocked() {
		if p, ok := sInt64(row.Get(model.SIdxPID)); ok && p == target {
			return row.Display(model.SIdxSQL)
		}
	}
	return ""
}

func fmtInt64(n int64) string { return fmt.Sprintf("%d", n) }

func max0(n int) int {
	if n < 0 {
		return 0
	}
	return n
}
