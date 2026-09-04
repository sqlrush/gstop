package dbconn

import (
	"testing"

	"gstop/internal/dbcompat"
	"gstop/internal/logging"
)

// TestIntegrationViewCompatibility is an opt-in, read-only acceptance test.
// It validates discovery plus legacy-name rewriting against the operator's
// configured openGauss/GaussDB instance without reading view contents.
func TestIntegrationViewCompatibility(t *testing.T) {
	cfg := liveIntegrationConfig(t)
	db := New(cfg, logging.New("view-compat-live-test", ""))
	defer db.Close()
	requireLiveConnection(t, db)

	probes := map[dbcompat.ViewID]string{
		dbcompat.ViewInstanceTime:         "SELECT stat_name, value FROM GS_INSTANCE_TIME LIMIT 0",
		dbcompat.ViewTotalMemory:          "SELECT memorytype, memorymbytes FROM GS_TOTAL_MEMORY_DETAIL LIMIT 0",
		dbcompat.ViewSessionMemoryDetail:  "SELECT sessid, contextname, totalsize, freesize, usedsize FROM GS_SESSION_MEMORY_DETAIL LIMIT 0",
		dbcompat.ViewSharedMemoryDetail:   "SELECT contextname, totalsize, freesize, usedsize FROM GS_SHARED_MEMORY_DETAIL LIMIT 0",
		dbcompat.ViewSessionMemoryContext: "SELECT sessid, threadid, contextname, level, parent, totalsize, freesize, usedsize FROM GS_SESSION_MEMORY_CONTEXT LIMIT 0",
		dbcompat.ViewThreadMemoryContext:  "SELECT threadid, tid, thrdtype, contextname, level, parent, totalsize, freesize, usedsize FROM GS_THREAD_MEMORY_CONTEXT LIMIT 0",
	}

	profile := db.ViewProfile()
	if _, ok := profile.Selection(dbcompat.ViewInstanceTime); !ok {
		t.Fatal("instance_time compatibility source was not resolved")
	}
	for _, selection := range profile.Selections() {
		probe, ok := probes[selection.Logical]
		if !ok {
			t.Fatalf("missing live probe for logical source %s", selection.Logical)
		}
		// Wrapping LIMIT 0 makes success observable as one count row while
		// preventing the compatibility test from scanning monitoring data.
		rows := db.Query("SELECT count(*) FROM (" + probe + ") AS compat_probe")
		if len(rows) != 1 || rows[0].Str(0) != "0" {
			t.Fatalf("legacy-name probe failed for %+v: %+v", selection, rows)
		}
		t.Logf("logical=%s selected=%s fallback=%t", selection.Logical, selection.Selected, selection.Fallback)
	}
}
