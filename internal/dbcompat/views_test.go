package dbcompat

import "testing"

func TestSelectViewProfilePrefersExistingGSViews(t *testing.T) {
	relations := []Relation{
		{Schema: "dbe_perf", Name: "instance_time", Columns: []string{"stat_name", "value"}},
		{Schema: "pg_catalog", Name: "gs_instance_time", Columns: []string{"stat_name", "value"}},
		{Schema: "pg_catalog", Name: "pv_instance_time", Columns: []string{"stat_name", "value"}},
		{Schema: "pg_catalog", Name: "gs_total_memory_detail", Columns: []string{"memorytype", "memorymbytes"}},
	}

	profile := SelectViewProfile(relations)
	instance, ok := profile.Selection(ViewInstanceTime)
	if !ok {
		t.Fatal("instance_time was not resolved")
	}
	if instance.Selected != "pg_catalog.gs_instance_time" || instance.Fallback {
		t.Fatalf("instance selection=%+v", instance)
	}
	total, ok := profile.Selection(ViewTotalMemory)
	if !ok || total.Selected != "pg_catalog.gs_total_memory_detail" || total.Fallback {
		t.Fatalf("total-memory selection=%+v ok=%v", total, ok)
	}
}

func TestSelectViewProfileFallsBackOnlyToCompleteRelation(t *testing.T) {
	relations := []Relation{
		{Schema: "pg_catalog", Name: "gs_session_memory_detail", Columns: []string{"sessid", "contextname", "totalsize"}},
		{Schema: "dbe_perf", Name: "session_memory_detail", Columns: []string{"sessid", "contextname", "totalsize", "freesize", "usedsize"}},
		{Schema: "pg_catalog", Name: "pv_session_memory_detail", Columns: []string{"sessid", "contextname", "totalsize", "freesize", "usedsize"}},
	}

	profile := SelectViewProfile(relations)
	selection, ok := profile.Selection(ViewSessionMemoryDetail)
	if !ok {
		t.Fatal("session_memory_detail was not resolved")
	}
	if selection.Selected != "dbe_perf.session_memory_detail" || !selection.Fallback {
		t.Fatalf("selection=%+v", selection)
	}
	if selection.Original != "pg_catalog.gs_session_memory_detail" {
		t.Fatalf("original=%q", selection.Original)
	}
}

func TestSelectViewProfileTreatsNamesAndColumnsCaseInsensitively(t *testing.T) {
	profile := SelectViewProfile([]Relation{{
		Schema: "PG_CATALOG", Name: "PV_INSTANCE_TIME", Columns: []string{"STAT_NAME", "VALUE"},
	}})
	selection, ok := profile.Selection(ViewInstanceTime)
	if !ok || selection.Selected != "pg_catalog.pv_instance_time" || !selection.Fallback {
		t.Fatalf("selection=%+v ok=%v", selection, ok)
	}
}

func TestSelectViewProfileLeavesSourceUnresolvedWhenNoCandidateIsComplete(t *testing.T) {
	profile := SelectViewProfile([]Relation{{
		Schema: "pg_catalog", Name: "pv_thread_memory_context",
		Columns: []string{"threadid", "tid", "contextname", "totalsize"},
	}})
	if selection, ok := profile.Selection(ViewThreadMemoryContext); ok {
		t.Fatalf("incomplete relation unexpectedly selected: %+v", selection)
	}

	original := "SELECT * FROM GS_THREAD_MEMORY_CONTEXT"
	if got := profile.Rewrite(original); got != original {
		t.Fatalf("unresolved rewrite=%q want=%q", got, original)
	}
	unresolved := profile.Unresolved()
	if len(unresolved) != 6 {
		t.Fatalf("unresolved sources=%d, want 6: %+v", len(unresolved), unresolved)
	}
	if unresolved[0].Logical != ViewInstanceTime || unresolved[0].Original != "pg_catalog.gs_instance_time" {
		t.Fatalf("first unresolved source=%+v", unresolved[0])
	}
}

func TestViewProfileRewriteKnownQualifiedAndUnqualifiedIdentifiers(t *testing.T) {
	profile := SelectViewProfile([]Relation{
		{Schema: "dbe_perf", Name: "instance_time", Columns: []string{"stat_name", "value"}},
		{Schema: "pg_catalog", Name: "pv_total_memory_detail", Columns: []string{"memorytype", "memorymbytes"}},
		{Schema: "dbe_perf", Name: "session_memory_detail", Columns: []string{"sessid", "contextname", "totalsize", "freesize", "usedsize"}},
	})

	query := "SELECT i.value, m.memorymbytes FROM GS_INSTANCE_TIME i " +
		"JOIN pg_catalog.GS_TOTAL_MEMORY_DETAIL m ON true " +
		"JOIN PV_SESSION_MEMORY_DETAIL s ON true"
	want := "SELECT i.value, m.memorymbytes FROM dbe_perf.instance_time i " +
		"JOIN pg_catalog.pv_total_memory_detail m ON true " +
		"JOIN dbe_perf.session_memory_detail s ON true"
	if got := profile.Rewrite(query); got != want {
		t.Fatalf("rewrite:\n got: %s\nwant: %s", got, want)
	}
}

func TestViewProfileRewriteDoesNotTouchStringsQuotedIdentifiersOrComments(t *testing.T) {
	profile := SelectViewProfile([]Relation{{
		Schema: "dbe_perf", Name: "instance_time", Columns: []string{"stat_name", "value"},
	}})
	query := "SELECT 'GS_INSTANCE_TIME', \"GS_INSTANCE_TIME\" FROM GS_INSTANCE_TIME\n" +
		"-- GS_INSTANCE_TIME\n/* GS_INSTANCE_TIME */"
	want := "SELECT 'GS_INSTANCE_TIME', \"GS_INSTANCE_TIME\" FROM dbe_perf.instance_time\n" +
		"-- GS_INSTANCE_TIME\n/* GS_INSTANCE_TIME */"
	if got := profile.Rewrite(query); got != want {
		t.Fatalf("rewrite:\n got: %s\nwant: %s", got, want)
	}
}

func TestViewProfileRewriteDoesNotTouchDollarQuotedStrings(t *testing.T) {
	profile := SelectViewProfile([]Relation{{
		Schema: "dbe_perf", Name: "instance_time", Columns: []string{"stat_name", "value"},
	}})
	query := "SELECT $$ GS_INSTANCE_TIME $$, $body$ GS_INSTANCE_TIME $body$ FROM GS_INSTANCE_TIME"
	want := "SELECT $$ GS_INSTANCE_TIME $$, $body$ GS_INSTANCE_TIME $body$ FROM dbe_perf.instance_time"
	if got := profile.Rewrite(query); got != want {
		t.Fatalf("rewrite:\n got: %s\nwant: %s", got, want)
	}
}

func TestViewProfileRewriteLeavesUnrelatedSQLByteForByteUnchanged(t *testing.T) {
	profile := SelectViewProfile([]Relation{{
		Schema: "pg_catalog", Name: "gs_instance_time", Columns: []string{"stat_name", "value"},
	}})
	query := "SELECT * FROM pg_catalog.pg_stat_activity WHERE query = 'select 1';"
	if got := profile.Rewrite(query); got != query {
		t.Fatalf("unrelated SQL changed: %q", got)
	}
}

func TestViewProfileRewriteDoesNotRewriteSameNamedFunctionCall(t *testing.T) {
	profile := SelectViewProfile([]Relation{{
		Schema: "pg_catalog", Name: "gs_total_memory_detail", Columns: []string{"memorytype", "memorymbytes"},
	}})
	query := "SELECT * FROM pg_catalog.pv_total_memory_detail();"
	if got := profile.Rewrite(query); got != query {
		t.Fatalf("function call changed: %q", got)
	}
}
