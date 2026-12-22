package surrealdb

import (
	"regexp"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"
)

// rowCallback backs db.Row() and db.Rows(). Now that QueryContext/QueryRowContext
// return real *sql.Row / *sql.Rows (see sqldriver.go), this executes the built
// statement and stores the result in Statement.Dest — mirroring GORM's default
// RowQuery, with one addition: it yields to edgeAssocCountCallback, which already
// produced the result for many2many association counts.
func rowCallback(db *gorm.DB) {
	if db.Error != nil {
		return
	}

	// Edge association count is fully handled upstream by edgeAssocCountCallback.
	if _, isAssocCount := db.Statement.Settings.Load("gorm:association:count"); isAssocCount {
		return
	}

	// db.Raw(...) has already populated Statement.SQL; for db.Model(...).Rows()
	// build the SELECT here. (Raw is the primary supported path; built SELECTs do
	// not receive the SurrealQL rewrites that executeSQL applies.)
	if db.Statement.SQL.Len() == 0 {
		// The Row processor has no default clauses (registerCallbacks does not
		// use RegisterDefaultCallbacks), so without this the built SQL is empty.
		if len(db.Statement.BuildClauses) == 0 {
			db.Statement.BuildClauses = []string{"SELECT", "FROM", "WHERE", "GROUP BY", "ORDER BY", "LIMIT", "FOR"}
		}
		callbacks.BuildQuerySQL(db)

		built := db.Statement.SQL.String()
		if fixed := rowSQLToSurrealQL(built, db.Statement.Table); fixed != built {
			db.Statement.SQL.Reset()
			db.Statement.SQL.WriteString(fixed)
		}
	}
	if db.DryRun || db.Error != nil {
		return
	}

	sql := db.Statement.SQL.String()
	if isRows, ok := db.Get("rows"); ok && isRows.(bool) {
		db.Statement.Settings.Delete("rows")
		db.Statement.Dest, db.Error = db.Statement.ConnPool.QueryContext(
			db.Statement.Context, sql, db.Statement.Vars...)
	} else {
		db.Statement.Dest = db.Statement.ConnPool.QueryRowContext(
			db.Statement.Context, sql, db.Statement.Vars...)
	}
}

// countStarRe matches SQL's count(*) / count(1) aggregate.
var countStarRe = regexp.MustCompile(`(?i)\bcount\(\s*(\*|1)\s*\)`)

// rowSQLToSurrealQL applies to a SELECT built for Row()/Rows() the SurrealQL
// translations that executeSQL applies to Find/First:
//
//   - GORM's soft-delete filter `t`.`deleted_at` IS NULL also accepts NONE
//     (a record that was never deleted has no deleted_at at all);
//   - table qualifiers are dropped (in SurrealQL `t`.`f` is a path into a
//     field named t);
//   - `<>` becomes `!=`, OFFSET becomes START;
//   - count(*) / count(1) become count(), grouped with GROUP ALL when the
//     query has no GROUP BY.
//
// IN lists are rewritten by the database/sql layer (sqldriver.go).
func rowSQLToSurrealQL(sql, table string) string {
	if table != "" {
		sql = strings.ReplaceAll(sql, "`"+table+"`.`deleted_at` IS NULL", "(`deleted_at` IS NULL OR `deleted_at` IS NONE)")
		sql = strings.ReplaceAll(sql, "`"+table+"`.", "")
	}
	sql = strings.ReplaceAll(sql, "<>", "!=")
	sql = strings.ReplaceAll(sql, " OFFSET ", " START ")
	if countStarRe.MatchString(sql) {
		sql = countStarRe.ReplaceAllString(sql, "count()")
		upper := strings.ToUpper(sql)
		if !strings.Contains(upper, " GROUP ") {
			// GROUP ALL goes before ORDER BY / LIMIT / START, if any.
			cut := len(sql)
			for _, kw := range []string{" ORDER BY ", " LIMIT ", " START "} {
				if i := strings.Index(upper, kw); i >= 0 && i < cut {
					cut = i
				}
			}
			sql = sql[:cut] + " GROUP ALL" + sql[cut:]
		}
	}
	return sql
}
