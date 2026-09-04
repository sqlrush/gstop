# gstop View Compatibility Design

## Goal

Keep the current local-node monitoring behavior unchanged when the existing
`GS_*` views are available, while selecting an equivalent local view when a
database version, patch, or compatibility mode exposes the same data under a
`DBE_PERF`, `PV_*`, or `PG_*` name.

This release does not implement distributed topology discovery, cluster-wide
aggregation, `GLOBAL_*`/`SUMMARY_*` routing, cross-node actions, or UI changes.

## Compatibility boundary

The following logical sources are resolved once per process after the first
successful database connection:

| Logical source | Ordered candidates | Required columns |
| --- | --- | --- |
| `instance_time` | `pg_catalog.gs_instance_time`, `dbe_perf.instance_time`, `pg_catalog.pv_instance_time` | `stat_name`, `value` |
| `total_memory` | `pg_catalog.gs_total_memory_detail`, `pg_catalog.pv_total_memory_detail` | `memorytype`, `memorymbytes` |
| `session_memory_detail` | `pg_catalog.gs_session_memory_detail`, `dbe_perf.session_memory_detail`, `pg_catalog.pv_session_memory_detail` | `sessid`, `contextname`, `totalsize`, `freesize`, `usedsize` |
| `shared_memory_detail` | `pg_catalog.gs_shared_memory_detail`, `dbe_perf.shared_memory_detail`, `pg_catalog.pg_shared_memory_detail` | `contextname`, `totalsize`, `freesize`, `usedsize` |
| `session_memory_context` | `pg_catalog.gs_session_memory_context`, `pg_catalog.pv_session_memory_context` | `sessid`, `threadid`, `contextname`, `level`, `parent`, `totalsize`, `freesize`, `usedsize` |
| `thread_memory_context` | `pg_catalog.gs_thread_memory_context`, `pg_catalog.pv_thread_memory_context` | `threadid`, `tid`, `thrdtype`, `contextname`, `level`, `parent`, `totalsize`, `freesize`, `usedsize` |

Candidate order is part of the compatibility contract. Existing `GS_*` views
remain authoritative whenever they are selectable and contain the required
columns.

## Detection

`dbconn.DB` runs one read-only catalog query against `pg_namespace`, `pg_class`,
and `pg_attribute`. The query returns the available columns only for the fixed
candidate schema/name pairs and only when `has_table_privilege(oid, 'SELECT')`
is true. It never references a candidate relation in a `FROM` clause, so a
missing optional view does not produce an undefined-relation error.

The pure selector in `internal/dbcompat` chooses the first candidate whose
required column set is complete. Detection is concurrency-safe and cached after
success. A transient catalog-query failure leaves detection retryable; it does
not mark the shared database transport unhealthy.

## Query routing

Before an internal SELECT is sent, `dbconn.DB` passes it through the cached view
profile. A SQL-aware identifier rewriter replaces only the six known relation
identifiers. It is case-insensitive, understands qualified identifiers, and
does not rewrite text inside single-quoted or dollar-quoted string literals,
quoted identifiers, comments, or same-named function calls.

The selected target is always schema-qualified. This avoids `search_path`
shadowing and makes the selected source visible in logs. Queries without a
known view are returned byte-for-byte unchanged.

If no candidate is compatible, the original identifier is retained. The
existing monitor error behavior remains in force because no equivalent data
source exists; this release does not fabricate zero values or change panel
rendering.

## Observability

Selection is logged once after successful discovery. A fallback records the
logical source, selected relation, original relation, and reason. An unresolved
source records one warning. Passwords, connection strings, and query results
are never logged.

## Version and verification

The gstop version becomes `v1.6.4`. Tests must prove candidate priority,
required-column rejection, privilege-filtered discovery input, SQL-aware
rewriting, unchanged unrelated SQL, concurrent one-time detection, and retry
after a transient detection failure. The full Go test suite, race suite, vet,
cross-platform build script, package checksum validation, and local openGauss 5
live smoke test are required before committing and pushing `main`.
