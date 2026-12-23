package surrealdb

import (
	"fmt"
	"strings"

	"gorm.io/gorm"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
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
	// build the SELECT here.
	if db.Statement.SQL.Len() == 0 {
		// The Row processor has no default clauses (registerCallbacks does not
		// use RegisterDefaultCallbacks), so without this the built SQL is empty.
		if len(db.Statement.BuildClauses) == 0 {
			db.Statement.BuildClauses = []string{"SELECT", "FROM", "WHERE", "GROUP BY", "ORDER BY", "LIMIT", "FOR"}
		}
		// Same SELECT as a query (soft delete, Select/Omit, GROUP BY/HAVING);
		// the database/sql bridge applies the SurrealQL text rewrites.
		buildRowQuerySQL(db)
		if !db.DryRun {
			foldColumnCase(db) // Where("Code = ?") on column `code` (column_case.go)
		}
		// SurrealQL has no `<>` (GORM's Not/Neq); values are bound, so the
		// operator is the only place it can appear.
		if built := db.Statement.SQL.String(); strings.Contains(built, "<>") {
			db.Statement.SQL.Reset()
			db.Statement.SQL.WriteString(strings.ReplaceAll(built, "<>", "!="))
		}
	}
	if db.DryRun || db.Error != nil {
		return
	}

	// Plain integer keys (gorm.Model): `id = 5` → the record id, max(id) →
	// the largest integer key (autoincrement.go).
	if !translateSQLDialect(db) { // aliases, CASE, COALESCE (dialect_rewrite.go)
		return
	}
	noteStatement(db)
	mapKeyComparisons(db)
	sql := db.Statement.SQL.String()
	if statementKeyKind(db) == keyInteger {
		sql = rewriteIDAggregates(sql)
	}
	ctx := rawJoinRowsContext(db, db.Statement.Context) // raw SQL joins (raw_join.go)
	if isRows, ok := db.Get("rows"); ok && isRows.(bool) {
		db.Statement.Settings.Delete("rows")
		db.Statement.Dest, db.Error = db.Statement.ConnPool.QueryContext(
			ctx, sql, db.Statement.Vars...)
	} else {
		db.Statement.Dest = db.Statement.ConnPool.QueryRowContext(
			ctx, sql, db.Statement.Vars...)
	}
	// GORM logs Statement.SQL once the processor is done: make it the text
	// the database/sql bridge sends (sdConn applies the same rewrites).
	params := make(map[string]interface{}, len(db.Statement.Vars))
	for i, v := range db.Statement.Vars {
		params[fmt.Sprintf("p%d", i+1)] = TypesM.ToSDKValue(v)
	}
	setLoggedSQL(db.Statement, rewriteSQLText(sql, params), params)
}
