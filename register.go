package surrealdb

import (
	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"
)

// registerCallbacks registers SurrealDB-specific GORM callbacks. It is called
// by Dialector.Initialize (i.e. gorm.Open); users never need to call it.
//
// We do NOT call callbacks.RegisterDefaultCallbacks because it registers
// association-handling and preload callbacks that generate SQL incompatible
// with SurrealDB. Instead we manually register only the lifecycle-hook
// callbacks (BeforeCreate, AfterCreate, etc.) so that models can implement
// BeforeSave, AfterFind, etc. normally.
func registerCallbacks(db *gorm.DB) {
	// ── Create ──────────────────────────────────────────────────────────────
	db.Callback().Create().Register("gorm:before_create", callbacks.BeforeCreate)
	db.Callback().Create().Replace("gorm:create", createCallback)
	db.Callback().Create().After("gorm:create").Register("gorm:after_create", callbacks.AfterCreate)

	// ── Update ──────────────────────────────────────────────────────────────
	// SetupUpdateReflectValue ensures db.Statement.ReflectValue points to the
	// Model (not Dest) so that BeforeUpdate's callMethod can find the struct.
	db.Callback().Update().Register("gorm:setup_reflect_value", callbacks.SetupUpdateReflectValue)
	db.Callback().Update().After("gorm:setup_reflect_value").Register("gorm:before_update", callbacks.BeforeUpdate)
	db.Callback().Update().After("gorm:before_update").Replace("gorm:update", updateCallback)
	db.Callback().Update().After("gorm:update").Register("gorm:after_update", callbacks.AfterUpdate)

	// ── Delete ──────────────────────────────────────────────────────────────
	db.Callback().Delete().Register("gorm:before_delete", callbacks.BeforeDelete)
	db.Callback().Delete().After("gorm:before_delete").Register("surreal:edge_assoc_delete", edgeAssocDeleteCallback)
	db.Callback().Delete().After("surreal:edge_assoc_delete").Register("surreal:edge_assoc_replace", edgeAssocReplaceCallback)
	db.Callback().Delete().After("surreal:edge_assoc_replace").Register("gorm:delete", deleteCallback)
	db.Callback().Delete().After("gorm:delete").Register("gorm:after_delete", callbacks.AfterDelete)

	// ── Row (used internally by GORM for association counts, etc.) ───────────
	db.Callback().Row().Register("surreal:edge_assoc_count", edgeAssocCountCallback)
	db.Callback().Row().After("surreal:edge_assoc_count").Register("gorm:row", rowCallback)

	// ── Query ────────────────────────────────────────────────────────────────
	db.Callback().Query().Register("surreal:handle_preload", handlePreloadAsFetch)
	db.Callback().Query().After("surreal:handle_preload").Register("gorm:query", queryCallback)
	db.Callback().Query().After("gorm:query").Register("gorm:after_query", callbacks.AfterQuery)

	// ── Raw ──────────────────────────────────────────────────────────────────
	db.Callback().Raw().Register("gorm:raw", rawCallback)

	// ── PrepareStmt mode ─────────────────────────────────────────────────────
	// Run first/last in every processor (GORM sorts "*" to the ends).
	db.Callback().Create().Before("*").Register("surreal:unwrap_prepared_stmt", unwrapPreparedStmt)
	db.Callback().Query().Before("*").Register("surreal:unwrap_prepared_stmt", unwrapPreparedStmt)
	db.Callback().Update().Before("*").Register("surreal:unwrap_prepared_stmt", unwrapPreparedStmt)
	db.Callback().Delete().Before("*").Register("surreal:unwrap_prepared_stmt", unwrapPreparedStmt)
	db.Callback().Row().Before("*").Register("surreal:unwrap_prepared_stmt", unwrapPreparedStmt)
	db.Callback().Raw().Before("*").Register("surreal:unwrap_prepared_stmt", unwrapPreparedStmt)
	db.Callback().Create().After("*").Register("surreal:rewrap_prepared_stmt", rewrapPreparedStmt)
	db.Callback().Query().After("*").Register("surreal:rewrap_prepared_stmt", rewrapPreparedStmt)
	db.Callback().Update().After("*").Register("surreal:rewrap_prepared_stmt", rewrapPreparedStmt)
	db.Callback().Delete().After("*").Register("surreal:rewrap_prepared_stmt", rewrapPreparedStmt)
	db.Callback().Row().After("*").Register("surreal:rewrap_prepared_stmt", rewrapPreparedStmt)
	db.Callback().Raw().After("*").Register("surreal:rewrap_prepared_stmt", rewrapPreparedStmt)
}

// preparedConnPoolKey stores, in Statement.Settings, the PrepareStmt wrapper
// that unwrapPreparedStmt removed, so rewrapPreparedStmt can put it back.
const preparedConnPoolKey = "surrealdb:prepared_stmt_conn_pool"

// unwrapPreparedStmt makes gorm's PrepareStmt mode (gorm.Config.PrepareStmt /
// Session{PrepareStmt: true}) work with the driver.
//
// SurrealDB has no server-side prepared statements, and the driver's callbacks
// send their statements through the SDK, recognising a transaction by its
// connection type. PrepareStmt wraps the connection (*gorm.PreparedStmtDB, and
// *gorm.PreparedStmtTX inside a transaction), which would hide the open
// transaction from them. So for the duration of each operation the wrapper is
// replaced by the connection it wraps; PrepareStmt mode is accepted and
// behaves exactly like normal mode (no statement cache is used).
func unwrapPreparedStmt(db *gorm.DB) {
	orig := db.Statement.ConnPool
	pool, unwrapped := orig, false
	for {
		if p, ok := pool.(*gorm.PreparedStmtTX); ok {
			pool, unwrapped = p.Tx, true
		} else if p, ok := pool.(*gorm.PreparedStmtDB); ok {
			pool, unwrapped = p.ConnPool, true
		} else {
			break
		}
	}
	if unwrapped {
		db.Statement.Settings.Store(preparedConnPoolKey, orig)
		db.Statement.ConnPool = pool
	}
}

// rewrapPreparedStmt restores the connection removed by unwrapPreparedStmt.
func rewrapPreparedStmt(db *gorm.DB) {
	if v, ok := db.Statement.Settings.LoadAndDelete(preparedConnPoolKey); ok {
		db.Statement.ConnPool = v.(gorm.ConnPool)
	}
}
