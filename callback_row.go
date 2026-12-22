package surrealdb

import (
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

		// GORM's soft-delete filter is `deleted_at IS NULL`, but a record that
		// was never deleted has no deleted_at at all (NONE) in SurrealDB, so it
		// would match nothing. Accept both, as queryCallback does. The table
		// prefix is dropped: in SurrealQL `t`.`f` is a path into a field `t`.
		if db.Statement.Table != "" {
			built := db.Statement.SQL.String()
			col := "`" + db.Statement.Table + "`.`deleted_at` IS NULL"
			fixed := strings.ReplaceAll(built, col, "(`deleted_at` IS NULL OR `deleted_at` IS NONE)")
			if fixed != built {
				db.Statement.SQL.Reset()
				db.Statement.SQL.WriteString(fixed)
			}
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
