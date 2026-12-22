package healthdash

import (
	"context"
	"errors"
	"strings"
	"time"

	"gstop/internal/dbconn"
	"gstop/internal/sqlshape"
)

const sqlReplanBudget = 3 * time.Second

type databaseDetailQueryer interface {
	QueryOnDatabaseContext(context.Context, string, string) []dbconn.Row
}

type readOnlyDatabaseDetailQueryer interface {
	QueryOnDatabaseReadOnlyContext(context.Context, string, string) []dbconn.Row
}

type detailScopeKey struct{}
type detailScope struct{ database, user string }

func detailScopeFrom(ctx context.Context) detailScope {
	scope, _ := ctx.Value(detailScopeKey{}).(detailScope)
	return scope
}

func selectedDetailScope(target DetailTarget, session validatedSession, valid bool) detailScope {
	// The merged Databases/Users lists cannot identify which database/user owns
	// the selected SQL text. Only the representative session supplies that pair.
	scope := detailScope{database: target.RepresentativeDatabase, user: target.RepresentativeUser}
	if valid && session.Database != "" {
		scope = detailScope{database: session.Database, user: session.User}
	}
	return scope
}

func (l *DetailLoader) catalogContextMessage(ctx context.Context) string {
	if detailScopeFrom(ctx).database == "" {
		return "缺少代表会话的数据库身份，已保留捕获证据并停止目录建议"
	}
	if _, ok := l.db.(databaseDetailQueryer); !ok {
		return "当前连接不支持目标数据库路由，已停止目录建议"
	}
	return ""
}

func (l *DetailLoader) estimateCandidate(ctx context.Context, sqlText string, havePlan bool) planCandidate {
	candidate := planCandidate{stage: StageEstimate, state: StageDone, sqlText: sqlText}
	switch {
	case havePlan:
		candidate.message = "已复用捕获计划，未重新规划 SQL"
		return candidate
	case !l.allowSQLReplan.Load():
		candidate.message = "SQL 重新规划默认关闭（main.allow_sql_replan=false）"
		return candidate
	}
	statement, err := safeExplainStatement(sqlText)
	if err != nil {
		candidate.message = err.Error()
		candidate.notices = []DiagnosticNotice{{Area: "plan", Message: err.Error()}}
		return candidate
	}
	if message := l.catalogContextMessage(ctx); message != "" {
		candidate.message = message + "；未执行 EXPLAIN"
		return candidate
	}
	evidence, err := sqlshape.RelationEvidenceFor(statement)
	if err != nil || len(evidence.Unqualified) != 0 {
		candidate.message = "无法确认原会话 search_path；未限定 schema 的 SQL 不重新规划"
		return candidate
	}
	for _, relation := range evidence.Qualified {
		if reason := schemaContextReason(TableAccess{Schema: relation.Schema.Value}); reason != "" {
			candidate.message = reason + "；未执行 EXPLAIN"
			return candidate
		}
	}
	scope := detailScopeFrom(ctx)
	if scope.user == "" {
		candidate.message = "缺少代表会话的用户身份，未执行 EXPLAIN"
		return candidate
	}
	readOnly, ok := l.db.(readOnlyDatabaseDetailQueryer)
	if !ok {
		candidate.message = "目标连接不支持独立只读事务，未执行 EXPLAIN"
		return candidate
	}
	budget := sqlReplanBudget
	if l.stageTimeout > 0 && l.stageTimeout < budget {
		budget = l.stageTimeout
	}
	budgetCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	identity := l.query(budgetCtx, "SELECT current_database(), current_user;")
	if len(identity) != 1 || identity[0].Str(0) != scope.database || identity[0].Str(1) != scope.user {
		candidate.message = "监控连接与代表会话的数据库/用户不一致，未执行 EXPLAIN"
		return candidate
	}
	// Read-only prevents ordinary writes; it is not an isolation boundary for
	// optimizer-time functions. The explicit configuration opts into that risk.
	rows := readOnly.QueryOnDatabaseReadOnlyContext(budgetCtx, scope.database, "EXPLAIN (VERBOSE) "+statement)
	candidate.lines = planLines(rows)
	candidate.quality, candidate.identity, candidate.source = PlanQualityExplain, "explain/"+statement, PlanSourceExplain
	candidate.state, candidate.message = l.stageOutcome(budgetCtx, "EXPLAIN 未返回计划")
	if errors.Is(budgetCtx.Err(), context.DeadlineExceeded) {
		candidate.message = "EXPLAIN 超过独立预算" + budget.String()
	}
	if rows == nil && budgetCtx.Err() == nil {
		candidate.state, candidate.message = StageError, "执行计划查询失败或无权限"
	}
	if len(candidate.lines) > 0 && budgetCtx.Err() == nil {
		candidate.state, candidate.message = StageReady, ""
		candidate.notices = []DiagnosticNotice{{Area: "plan", Message: "估算采用监控连接环境；未复制原会话 search_path、角色或优化器设置"}}
	}
	return candidate
}

func evidenceDatabasePredicate(columns map[string]bool, database string) (string, bool) {
	if database == "" {
		return "", true
	}
	for _, column := range []string{"db_name", "datname", "database_name"} {
		if columns[column] {
			return " AND " + column + " = " + sqlLiteral(database), true
		}
	}
	for _, column := range []string{"databaseid", "database_id", "datid"} {
		if columns[column] {
			return " AND " + column + " = (SELECT oid FROM pg_catalog.pg_database WHERE datname = " + sqlLiteral(database) + ")", true
		}
	}
	return "", false
}

func schemaContextReason(access TableAccess) string {
	if strings.TrimSpace(access.Schema) == "" {
		return "原会话 search_path 不可用，未限定 schema 的表不提供索引或统计信息建议"
	}
	if strings.HasPrefix(access.Schema, "pg_temp") || strings.HasPrefix(access.Schema, "pg_toast_temp") {
		return "会话临时表身份不可可靠复现，已停止目录建议"
	}
	return ""
}
