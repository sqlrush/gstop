package dbconn

import (
	"context"
	"database/sql"
	"fmt"
	"sync"

	"gstop/internal/dbcompat"
)

// viewCompatibilityCatalogQuery discovers only fixed local-view candidates.
// It never selects from an optional relation, so a missing candidate is a
// normal absence rather than a database error.
const viewCompatibilityCatalogQuery = `SELECT n.nspname, c.relname, a.attname
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
JOIN pg_catalog.pg_attribute a ON a.attrelid = c.oid
WHERE c.relkind IN ('r', 'v', 'm')
  AND a.attnum > 0
  AND NOT a.attisdropped
  AND has_table_privilege(c.oid, 'SELECT')
  AND (
    (n.nspname = 'pg_catalog' AND c.relname IN (
      'gs_instance_time', 'pv_instance_time',
      'gs_total_memory_detail', 'pv_total_memory_detail',
      'gs_session_memory_detail', 'pv_session_memory_detail',
      'gs_shared_memory_detail', 'pg_shared_memory_detail',
      'gs_session_memory_context', 'pv_session_memory_context',
      'gs_thread_memory_context', 'pv_thread_memory_context'
    ))
    OR
    (n.nspname = 'dbe_perf' AND c.relname IN (
      'instance_time', 'session_memory_detail', 'shared_memory_detail'
    ))
  )
ORDER BY n.nspname, c.relname, a.attnum`

// ensureViewCompatibility performs one successful discovery per DB. Failures
// stay retryable and do not affect transport health.
func (d *DB) ensureViewCompatibility(ctx context.Context, pool *sql.DB) {
	if !d.viewProfileMu.Lock(ctx) {
		return
	}
	defer d.viewProfileMu.Unlock()

	d.mu.Lock()
	detected := d.viewProfileDetected
	d.mu.Unlock()
	if detected {
		return
	}

	rows, err := pool.QueryContext(ctx, viewCompatibilityCatalogQuery)
	if err != nil {
		d.logger.Warning("View compatibility discovery failed and will be retried: %v", err)
		return
	}
	relations, err := scanViewRelations(rows)
	if err != nil {
		d.logger.Warning("View compatibility discovery scan failed and will be retried: %v", err)
		return
	}
	profile := dbcompat.SelectViewProfile(relations)

	d.mu.Lock()
	d.viewProfile = profile
	d.viewProfileDetected = true
	d.mu.Unlock()

	for _, selection := range profile.Selections() {
		if selection.Fallback {
			d.logger.Info(
				"VIEW_COMPAT logical=%s selected=%s fallback_from=%s",
				selection.Logical, selection.Selected, selection.Original,
			)
		} else {
			d.logger.Debug("VIEW_COMPAT logical=%s selected=%s", selection.Logical, selection.Selected)
		}
	}
	for _, unresolved := range profile.Unresolved() {
		d.logger.Warning(
			"VIEW_COMPAT logical=%s selected=none original=%s reason=no_compatible_view",
			unresolved.Logical, unresolved.Original,
		)
	}
}

// contextMutex is a lazily initialized gate for discovery work that may wait
// on the network. A short-deadline caller must not inherit a previous caller's
// longer collection budget merely by waiting for its catalog probe.
type contextMutex struct {
	once sync.Once
	gate chan struct{}
}

func (m *contextMutex) Lock(ctx context.Context) bool {
	m.once.Do(func() { m.gate = make(chan struct{}, 1) })
	if ctx.Err() != nil {
		return false
	}
	select {
	case m.gate <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (m *contextMutex) Unlock() { <-m.gate }

func scanViewRelations(rows *sql.Rows) ([]dbcompat.Relation, error) {
	defer rows.Close()
	var relations []dbcompat.Relation
	indexes := make(map[string]int)
	for rows.Next() {
		var schema, name, column string
		if err := rows.Scan(&schema, &name, &column); err != nil {
			return nil, err
		}
		key := schema + "\x00" + name
		index, ok := indexes[key]
		if !ok {
			index = len(relations)
			indexes[key] = index
			relations = append(relations, dbcompat.Relation{Schema: schema, Name: name})
		}
		relations[index].Columns = append(relations[index].Columns, column)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("scan compatibility catalog: %w", err)
	}
	return relations, nil
}
