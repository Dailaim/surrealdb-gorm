package surrealdb

import (
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/dailaim/surrealdb-gorm/v2/clauses"
	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// idInListRe matches an `id IN ($p1, $p2, ...)` predicate, with an optional
// table qualifier and optional backticks.
var idInListRe = regexp.MustCompile("(?:`?[A-Za-z0-9_]+`?\\.)?`?id`? IN \\(((?:\\$p\\d+(?:,\\s*)?)+)\\)")

var placeholderRe = regexp.MustCompile(`\$p(\d+)`)

// optimizeFindByIDList rewrites `SELECT ... FROM table WHERE id IN ($p1,$p2)`
// into direct record access `SELECT ... FROM $p1, $p2`. GORM emits the SQL-style
// `IN (a, b)` which is not SurrealQL array membership (it silently matches
// nothing), so this both fixes correctness and follows SurrealDB's
// direct-record-access performance guidance.
func optimizeFindByIDList(db *gorm.DB) {
	if db.Statement.Table == "" || len(db.Statement.Vars) == 0 {
		return
	}
	sql := db.Statement.SQL.String()
	m := idInListRe.FindStringSubmatch(sql)
	if m == nil || negatedOrAlternative(sql) {
		return
	}
	pred := m[0]  // full "`id` IN ($p1,$p2)"
	inner := m[1] // "$p1,$p2"

	// Every referenced placeholder must be a RecordID var.
	phs := placeholderRe.FindAllStringSubmatch(inner, -1)
	if len(phs) == 0 {
		return
	}
	for _, ph := range phs {
		idx, err := strconv.Atoi(ph[1])
		if err != nil || idx < 1 || idx > len(db.Statement.Vars) {
			return
		}
		switch db.Statement.Vars[idx-1].(type) {
		case *sdkModels.RecordID, sdkModels.RecordID, *TypesM.RecordID, TypesM.RecordID:
		default:
			return
		}
	}

	fromList := strings.Join(placeholderRe.FindAllString(inner, -1), ", ")
	quotedTable := fmt.Sprintf("`%s`", db.Statement.Table)
	sql = strings.Replace(sql, "FROM "+quotedTable, "FROM "+fromList, 1)

	// Drop the id-membership predicate, preserving any remaining WHERE.
	sql = strings.ReplaceAll(sql, "WHERE "+pred+" AND ", "WHERE ")
	sql = strings.ReplaceAll(sql, " AND "+pred, "")
	sql = strings.ReplaceAll(sql, "WHERE "+pred, "")
	sql = strings.TrimRight(strings.TrimSpace(sql), " ")

	db.Statement.SQL.Reset()
	db.Statement.SQL.WriteString(sql)
}

func queryCallback(db *gorm.DB) {
	if db.Error != nil {
		return
	}

	// db.Raw(sql).Find/Scan has already filled Statement.SQL: run it as is
	// instead of appending a generated SELECT to it.
	if db.Statement.SQL.Len() == 0 {
		buildQuerySQL(db)
		if db.Error != nil {
			return
		}
		if !db.DryRun {
			foldColumnCase(db) // Where("Code = ?") on column `code` (column_case.go)
		}
	} else {
		db.Statement.Settings.Delete(joinPlanKey) // raw SQL: not a built join
	}

	// DryRun only builds the statement (db.ToSQL, Session{DryRun: true}).
	if db.DryRun {
		return
	}

	if !translateSQLDialect(db) { // aliases, CASE, COALESCE (dialect_rewrite.go)
		return
	}
	noteStatement(db)
	mapKeyComparisons(db) // before the record-id optimizations look at the vars
	if !hasJoinPlan(db) { // a join query reads a derived row set, not the table
		optimizeFindByID(db)
		optimizeFindByIDList(db)
	}
	executeSQL(db)
}

// buildRowQuerySQL builds the SELECT for db.Row()/db.Rows() (rowCallback):
// the same statement as a query, with the table qualifier dropped from column
// references because the database/sql bridge does not know the table.
func buildRowQuerySQL(db *gorm.DB) {
	if len(db.Statement.Joins) > 0 {
		db.Statement.Settings.Store(joinRowQueryKey, true)
		defer db.Statement.Settings.Delete(joinRowQueryKey)
	}
	buildQuerySQL(db)
	if len(db.Statement.Joins) > 0 && db.DryRun {
		return // GORM's own SQL (buildGormJoinSQL)
	}
	if sql := db.Statement.SQL.String(); db.Statement.Table != "" {
		db.Statement.SQL.Reset()
		db.Statement.SQL.WriteString(stripTablePrefix(sql, db.Statement.Table))
	}
}

// queryBuildClauses is the clause order of a generated SELECT. SurrealQL puts
// GROUP before ORDER/LIMIT/START and FETCH last.
var queryBuildClauses = []string{"SELECT", "FROM", "WHERE", "GROUP BY", "ORDER BY", "LIMIT", "FOR", "INFO", "FETCH"}

// buildQuerySQL builds the SELECT for a GORM query into Statement.SQL. It
// mirrors gorm/callbacks.BuildQuerySQL (soft-delete clause, primary key of the
// destination struct, Select/Omit projection, smaller-struct fields), minus SQL
// joins, plus the SurrealQL-specific parts: graph-traversal fields from
// Preload, DISTINCT as GROUP BY, and HAVING as an outer WHERE.
func buildQuerySQL(db *gorm.DB) {
	stmt := db.Statement
	if len(stmt.BuildClauses) == 0 {
		stmt.BuildClauses = queryBuildClauses
	}
	stmt.Settings.Delete(joinPlanKey)
	rewritePreloadLimitPerRecord(db) // ROW_NUMBER() of LimitPerRecord (preload_limit.go)
	if len(stmt.Joins) > 0 && db.DryRun {
		// ToSQL / DryRun: the SQL GORM itself would send (the JOIN emulation
		// is built at execution).
		buildGormJoinSQL(db)
		return
	}

	addSoftDeleteQueryClause(stmt)
	coerceConditionValues(stmt)

	// First(&user) with user.ID set queries that record (GORM semantics).
	if stmt.Schema != nil && stmt.ReflectValue.Kind() == reflect.Struct && stmt.ReflectValue.Type() == stmt.Schema.ModelType {
		var conds []clause.Expression
		for _, pf := range stmt.Schema.PrimaryFields {
			if v, isZero := pf.ValueOf(stmt.Context, stmt.ReflectValue); !isZero {
				conds = append(conds, clause.Eq{Column: clause.Column{Table: stmt.Table, Name: pf.DBName}, Value: v})
			}
		}
		if len(conds) > 0 {
			stmt.AddClause(clause.Where{Exprs: conds})
		}
	}

	sel := clause.Select{Distinct: stmt.Distinct}
	if c, ok := stmt.Clauses["SELECT"]; ok {
		// clause.Select.MergeClause stores either the Select itself or, when
		// it has an Expression (Count's count(*)), just that expression.
		switch e := c.Expression.(type) {
		case clause.Select:
			sel = e
		case nil:
		default:
			sel = clause.Select{Expression: e}
		}
	}
	if sel.Expression == nil && len(sel.Columns) == 0 {
		sel.Columns = projectionColumns(db)
	}
	if gs, ok := stmt.Clauses["GRAPH_SELECT"]; ok {
		if g, ok := gs.Expression.(clauses.GraphSelect); ok {
			sel = appendRawFields(sel, g.Fields)
		}
	}

	groupBy, hasGroup := stmt.Clauses["GROUP BY"]
	group, _ := groupBy.Expression.(clause.GroupBy)

	// SurrealQL has no DISTINCT: SELECT DISTINCT a, b ≡ SELECT a, b GROUP BY a, b.
	// A DISTINCT over whole records is a no-op (every record is unique by id).
	if sel.Distinct {
		sel.Distinct = false
		if !hasGroup && len(sel.Columns) > 0 && sel.Expression == nil && plainColumns(sel.Columns) {
			group = clause.GroupBy{Columns: sel.Columns}
			hasGroup = true
		}
	}

	// count(*) with GROUP BY yields one row per group; SurrealQL requires the
	// group idioms in the projection. (COUNT(DISTINCT(col)) is translated in
	// executeSQL, see rewriteAggregates.)
	if e, ok := sel.Expression.(clause.Expr); ok {
		lower := strings.ToLower(strings.TrimSpace(e.SQL))
		switch {
		case strings.HasPrefix(lower, "count(") && !strings.Contains(lower, "distinct") && hasGroup && len(group.Columns) > 0:
			sql := e.SQL
			vars := append([]interface{}{}, e.Vars...)
			for _, col := range group.Columns {
				sql += ", ?"
				vars = append(vars, col)
			}
			sel.Expression = clause.Expr{SQL: sql, Vars: vars}
		}
	}

	if hasGroup {
		sel = ensureGroupIdioms(sel, group)
	}

	var having []clause.Expression
	if hasGroup && len(group.Having) > 0 {
		having, sel = havingAsFilter(group.Having, sel)
		group.Having = nil
	}
	if hasGroup {
		stmt.Clauses["GROUP BY"] = clause.Clause{Name: "GROUP BY", Expression: group}
	}
	stmt.AddClause(sel)

	// An empty From renders the current table, which honours Table("`user`")
	// / Table("users AS u") overrides (Statement.TableExpr).
	if _, ok := stmt.Clauses["FROM"]; !ok && (stmt.Table != "" || stmt.TableExpr != nil) {
		stmt.AddClause(clause.From{})
	}

	if len(stmt.Joins) > 0 {
		if len(having) > 0 {
			db.AddError(fmt.Errorf("%w: HAVING with Joins", errJoin))
			return
		}
		buildJoinQuerySQL(db, sel)
		return
	}

	if len(having) == 0 {
		stmt.Build(stmt.BuildClauses...)
		return
	}

	// SELECT * FROM (SELECT … GROUP BY …) WHERE <having> ORDER BY … LIMIT …
	inner, outer := splitBuildClauses(stmt.BuildClauses)
	stmt.WriteString("SELECT * FROM (")
	stmt.Build(inner...)
	stmt.WriteString(") WHERE ")
	clause.Where{Exprs: having}.Build(stmt)
	for _, name := range outer {
		if c, ok := stmt.Clauses[name]; ok {
			stmt.WriteByte(' ')
			c.Build(stmt)
		}
	}
}

// addSoftDeleteQueryClause adds the soft-delete filter. Models whose DeletedAt
// is gorm.DeletedAt (or types.DeletedAt, which embeds it) carry GORM's
// SoftDeleteQueryClause, which groups the user's conditions —
// `(a OR b) AND deleted_at IS NULL` — before adding the filter. A DeletedAt of
// another type gets the same treatment here. executeSQL widens
// `deleted_at IS NULL` to also match NONE (a field that was never set).
func addSoftDeleteQueryClause(stmt *gorm.Statement) {
	if stmt.Schema == nil {
		return
	}
	for _, c := range stmt.Schema.QueryClauses {
		stmt.AddClause(c)
	}
	if _, done := stmt.Clauses["soft_delete_enabled"]; done || stmt.Unscoped {
		return
	}
	f := stmt.Schema.LookUpField("DeletedAt")
	if f == nil || f.DBName == "" {
		return
	}
	if c, ok := stmt.Clauses["WHERE"]; ok {
		if where, ok := c.Expression.(clause.Where); ok {
			if hasLoneOr(where.Exprs) {
				where.Exprs = []clause.Expression{clause.And(where.Exprs...)}
				c.Expression = where
				stmt.Clauses["WHERE"] = c
			}
		}
	}
	stmt.AddClause(clause.Where{Exprs: []clause.Expression{
		clause.Eq{Column: clause.Column{Table: clause.CurrentTable, Name: f.DBName}, Value: nil},
	}})
	stmt.Clauses["soft_delete_enabled"] = clause.Clause{}
}

// hasLoneOr reports whether exprs contains a single-expression OrConditions,
// i.e. the WHERE reads `a OR b` and must be parenthesised before anything is
// ANDed to it.
func hasLoneOr(exprs []clause.Expression) bool {
	for _, e := range exprs {
		if or, ok := e.(clause.OrConditions); ok && len(or.Exprs) == 1 {
			return true
		}
	}
	return false
}

// projectionColumns returns the columns for Select(...)/Omit(...), or for a
// destination struct smaller than the model (or QueryFields mode). nil means
// SELECT *.
func projectionColumns(db *gorm.DB) []clause.Column {
	stmt := db.Statement
	switch {
	case len(stmt.Selects) > 0:
		cols := make([]clause.Column, len(stmt.Selects))
		for i, name := range stmt.Selects {
			if stmt.Schema != nil {
				if f := stmt.Schema.LookUpField(name); f != nil && f.DBName != "" {
					cols[i] = clause.Column{Name: f.DBName}
					continue
				}
			}
			cols[i] = clause.Column{Name: name, Raw: true}
		}
		return cols
	case stmt.Schema != nil && len(stmt.Omits) > 0:
		selected, _ := stmt.SelectAndOmitColumns(false, false)
		cols := make([]clause.Column, 0, len(stmt.Schema.DBNames))
		for _, name := range stmt.Schema.DBNames {
			if v, ok := selected[name]; (ok && v) || !ok {
				cols = append(cols, clause.Column{Table: stmt.Table, Name: name})
			}
		}
		return cols
	case stmt.Schema != nil && stmt.ReflectValue.IsValid():
		queryFields := db.QueryFields
		if !queryFields {
			switch stmt.ReflectValue.Kind() {
			case reflect.Struct:
				queryFields = stmt.ReflectValue.Type() != stmt.Schema.ModelType
			case reflect.Slice:
				queryFields = stmt.ReflectValue.Type().Elem() != stmt.Schema.ModelType
			}
		}
		if !queryFields {
			return nil
		}
		smaller := gorm.Statement{DB: db}
		if err := smaller.Parse(stmt.Dest); err != nil || (!db.QueryFields && smaller.Schema.ModelType == stmt.Schema.ModelType) {
			return nil
		}
		cols := make([]clause.Column, len(smaller.Schema.DBNames))
		for i, name := range smaller.Schema.DBNames {
			cols[i] = clause.Column{Table: stmt.Table, Name: name}
		}
		return cols
	}
	return nil
}

// appendRawFields adds raw SurrealQL projection fields (graph traversals) to a
// SELECT, keeping whatever it already selects (`*` when nothing).
func appendRawFields(sel clause.Select, fields []string) clause.Select {
	if len(fields) == 0 {
		return sel
	}
	extra := strings.Join(fields, ", ")
	if e, ok := sel.Expression.(clause.Expr); ok {
		sel.Expression = clause.Expr{SQL: e.SQL + ", " + extra, Vars: e.Vars, WithoutParentheses: e.WithoutParentheses}
		return sel
	}
	if sel.Expression != nil {
		return sel
	}
	if len(sel.Columns) == 0 {
		sel.Columns = []clause.Column{{Name: "*", Raw: true}}
	}
	for _, f := range fields {
		sel.Columns = append(sel.Columns, clause.Column{Name: f, Raw: true})
	}
	return sel
}

// ensureGroupIdioms adds every GROUP BY column that the projection lacks:
// SurrealQL rejects `SELECT avg(age) AS a FROM t GROUP BY name` ("Missing
// group idiom name in statement selection"), SQL accepts it.
func ensureGroupIdioms(sel clause.Select, group clause.GroupBy) clause.Select {
	if sel.Expression != nil || len(sel.Columns) == 0 {
		return sel
	}
	have := map[string]bool{}
	for _, c := range sel.Columns {
		for _, part := range splitTopCommas.Split(c.Name, -1) {
			if m := selectAliasRe.FindStringSubmatch(part); m != nil {
				part = m[1]
			}
			have[bareField(part)] = true
		}
	}
	for _, g := range group.Columns {
		if g.Raw && !plainColumns([]clause.Column{g}) {
			continue
		}
		if !have[bareField(g.Name)] {
			sel.Columns = append(sel.Columns, clause.Column{Name: g.Name, Raw: g.Raw})
			have[bareField(g.Name)] = true
		}
	}
	return sel
}

// bareField strips backticks and a table qualifier: "`users`.`name`" → "name".
func bareField(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "`", "")
	if i := strings.LastIndex(s, "."); i >= 0 {
		s = s[i+1:]
	}
	return strings.ToLower(s)
}

// plainColumns reports whether every column is a bare field name, so it can be
// used as a GROUP BY idiom.
func plainColumns(cols []clause.Column) bool {
	for _, c := range cols {
		if c.Raw && strings.ContainsAny(strings.TrimSpace(c.Name), " ()+-*/,") {
			return false
		}
	}
	return true
}

var (
	selectAliasRe  = regexp.MustCompile(`(?i)^\s*(.+?)\s+as\s+` + "`?" + `(\w+)` + "`?" + `\s*$`)
	aggregateRe    = regexp.MustCompile(`(?i)\b(?:count|sum|avg|min|max)\s*\([^()]*\)`)
	splitTopCommas = regexp.MustCompile(`\s*,\s*`)
)

// havingAsFilter turns HAVING conditions into a filter over the grouped rows:
// SurrealQL has no HAVING, so the grouped SELECT becomes a subquery and the
// conditions an outer WHERE. An aggregate the conditions use is replaced by the
// alias it has in the projection (`AVG(age) AS avgage` → `avgage`); one that
// is not projected is added to the projection under a generated alias.
func havingAsFilter(having []clause.Expression, sel clause.Select) ([]clause.Expression, clause.Select) {
	aliases := map[string]string{} // lower(expr) -> alias
	var projected []string
	if e, ok := sel.Expression.(clause.Expr); ok {
		projected = splitTopCommas.Split(e.SQL, -1)
	} else {
		for _, c := range sel.Columns {
			projected = append(projected, splitTopCommas.Split(c.Name, -1)...)
		}
	}
	for _, p := range projected {
		if m := selectAliasRe.FindStringSubmatch(p); m != nil {
			aliases[normalizeAggregate(m[1])] = m[2]
		}
	}

	var extra []string
	out := make([]clause.Expression, 0, len(having))
	for _, h := range having {
		e, ok := h.(clause.Expr)
		if !ok {
			out = append(out, h)
			continue
		}
		e.SQL = aggregateRe.ReplaceAllStringFunc(e.SQL, func(agg string) string {
			key := normalizeAggregate(agg)
			if a, ok := aliases[key]; ok {
				return a
			}
			a := fmt.Sprintf("__having_%d", len(aliases)+1)
			aliases[key] = a
			extra = append(extra, agg+" AS "+a)
			return a
		})
		out = append(out, e)
	}
	if len(extra) > 0 {
		if len(sel.Columns) == 0 && sel.Expression == nil {
			// A grouped SELECT * is rejected by SurrealDB anyway; keep it visible.
			sel.Columns = []clause.Column{{Name: "*", Raw: true}}
		}
		sel = appendRawFields(sel, extra)
	}
	return out, sel
}

func normalizeAggregate(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), ""))
}

// splitBuildClauses splits the SELECT build order into the part that goes in
// the grouped subquery and the part that applies to the filtered result.
func splitBuildClauses(all []string) (inner, outer []string) {
	for _, name := range all {
		switch name {
		case "ORDER BY", "LIMIT", "FETCH":
			outer = append(outer, name)
		default:
			inner = append(inner, name)
		}
	}
	return inner, outer
}

// negatedOrAlternative reports whether a SELECT's conditions use NOT or OR,
// so an `id` predicate in them cannot be turned into direct record access
// (FROM $id) without changing the result.
func negatedOrAlternative(sql string) bool {
	// NULL checks (`x IS NOT NULL`, the widened `(x IS NULL OR x IS NONE)`)
	// do not count.
	up := nullCheckNoiseRe.ReplaceAllString(strings.ToUpper(sql), " ")
	return strings.Contains(up, "NOT ") || strings.Contains(up, " OR ") || strings.Contains(up, "!(")
}

var nullCheckNoiseRe = regexp.MustCompile(`IS\s+NULL\s+OR\s+\S+\s+IS\s+NONE|IS\s+NOT\s+(?:NULL|NONE)`)

func optimizeFindByID(db *gorm.DB) {
	if len(db.Statement.Vars) >= 1 {
		isRecordID := false
		switch db.Statement.Vars[0].(type) {
		case *sdkModels.RecordID, sdkModels.RecordID,
			*TypesM.RecordID, TypesM.RecordID:
			isRecordID = true
		}
		if isRecordID {
			sql := db.Statement.SQL.String()
			if negatedOrAlternative(sql) {
				return // NOT id = x / id = x OR ...: not a record lookup
			}
			if db.Statement.Table != "" {
				quotedTable := fmt.Sprintf("`%s`", db.Statement.Table)
				targetFrom := fmt.Sprintf("FROM %s", quotedTable)
				newFrom := "FROM $p1"

				if strings.Contains(sql, targetFrom) && (strings.Contains(sql, "`id` = $p1") || strings.Contains(sql, "id = $p1")) {
					sql = strings.Replace(sql, targetFrom, newFrom, 1)

					sql = strings.ReplaceAll(sql, fmt.Sprintf("WHERE %s.`id` = $p1 AND ", quotedTable), "WHERE ")
					sql = strings.ReplaceAll(sql, "WHERE `id` = $p1 AND ", "WHERE ")
					sql = strings.ReplaceAll(sql, "WHERE id = $p1 AND ", "WHERE ")

					sql = strings.ReplaceAll(sql, fmt.Sprintf(" AND %s.`id` = $p1", quotedTable), "")
					sql = strings.ReplaceAll(sql, " AND `id` = $p1", "")
					sql = strings.ReplaceAll(sql, " AND id = $p1", "")

					sql = strings.ReplaceAll(sql, fmt.Sprintf("WHERE %s.`id` = $p1", quotedTable), "")
					sql = strings.ReplaceAll(sql, "WHERE `id` = $p1", "")
					sql = strings.ReplaceAll(sql, "WHERE id = $p1", "")
					sql = strings.ReplaceAll(sql, "AND id = $p1 AND ", "AND")

					// One record: drop the ordering by id (Last's ORDER BY … DESC too).
					sql = regexp.MustCompile("ORDER BY (?:"+regexp.QuoteMeta(quotedTable)+`\.)?`+"`id`"+`(?:\s+(?:ASC|DESC)\b)?`).ReplaceAllString(sql, "")

					sql = strings.ReplaceAll(sql, "  ", " ")

					db.Statement.SQL.Reset()
					db.Statement.SQL.WriteString(sql)
				}
			}
		}
	}
}
