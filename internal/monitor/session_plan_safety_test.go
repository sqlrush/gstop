package monitor

import (
	"context"
	"strings"
	"testing"

	"gstop/internal/dbcompat"
	"gstop/internal/dbconn"
	"gstop/internal/model"
	"gstop/internal/tui"
)

func TestOpenGaussSessionRuntimePlanDoesNotReplanSelectedSQL(t *testing.T) {
	row := make(model.SessionRow, model.SessionRowLen)
	row[model.SIdxPID], row[model.SIdxSessionID], row[model.SIdxSQLID] = int64(11), "123", int64(22)
	row[model.SIdxUser], row[model.SIdxDatabase] = "operator", "business"
	row[model.SIdxSQL] = "SELECT application_function()"
	m := &SessionMonitor{
		queryContext: func(_ context.Context, query string) []dbconn.Row {
			t.Fatalf("openGauss runtime-plan view must not issue SQL: %s", query)
			return nil
		},
	}
	pad := tui.NewPad(6, 160)
	w := &lineWriter{pad: pad, height: 6}
	m.appendRuntimePlan(w, row, dbcompat.KindOpenGauss)
	text := pad.DumpData().Text()
	if !strings.Contains(text, "unavailable") || !strings.Contains(text, "recorded history") {
		t.Fatalf("unsupported runtime plan did not direct the operator to recorded history: %q", text)
	}
}
