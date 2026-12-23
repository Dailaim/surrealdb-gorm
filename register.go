package surrealdb

import (
	"reflect"

	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"
)

// registerCallbacks registers SurrealDB-specific GORM callbacks. It is called
// by Dialector.Initialize (i.e. gorm.Open); users never need to call it.
//
// We do NOT call callbacks.RegisterDefaultCallbacks: the create, query,
// update, delete and row callbacks are the driver's own (SurrealQL), and the
// default transaction wraps a statement only when it saves associations
// (beginAssociationTx). GORM's lifecycle hooks, association saving and
// foreign-key preloading are registered as they are, since they work through
// those callbacks.
func registerCallbacks(db *gorm.DB) {
	// ── Create ──────────────────────────────────────────────────────────────
	// GORM's association saving (belongs-to before the record; has-one,
	// has-many and many2many after it) runs in one transaction with the
	// statement when there are associations; many2many through an edge table
	// is left to the edge callbacks (see saveAssociations).
	db.Callback().Create().Register("gorm:begin_transaction", beginAssociationTx)
	db.Callback().Create().After("gorm:begin_transaction").Register("gorm:before_create", callbacks.BeforeCreate)
	db.Callback().Create().After("gorm:before_create").Register("gorm:save_before_associations", saveAssociations(callbacks.SaveBeforeAssociations(true)))
	db.Callback().Create().After("gorm:save_before_associations").Register("gorm:create", createCallback)
	db.Callback().Create().After("gorm:create").Register("gorm:save_after_associations", saveAssociations(callbacks.SaveAfterAssociations(true)))
	db.Callback().Create().After("gorm:save_after_associations").Register("gorm:after_create", callbacks.AfterCreate)
	db.Callback().Create().After("gorm:after_create").Register("gorm:commit_or_rollback_transaction", commitOrRetry(func(db *gorm.DB) { db.Callback().Create().Execute(db) }))

	// ── Update ──────────────────────────────────────────────────────────────
	// SetupUpdateReflectValue ensures db.Statement.ReflectValue points to the
	// Model (not Dest) so that BeforeUpdate's callMethod can find the struct.
	db.Callback().Update().Register("gorm:begin_transaction", beginAssociationTx)
	db.Callback().Update().After("gorm:begin_transaction").Register("gorm:setup_reflect_value", callbacks.SetupUpdateReflectValue)
	db.Callback().Update().After("gorm:setup_reflect_value").Register("gorm:before_update", callbacks.BeforeUpdate)
	db.Callback().Update().After("gorm:before_update").Register("gorm:save_before_associations", saveAssociations(callbacks.SaveBeforeAssociations(false)))
	db.Callback().Update().After("gorm:save_before_associations").Register("gorm:update", updateCallback)
	db.Callback().Update().After("gorm:update").Register("gorm:save_after_associations", saveAssociations(callbacks.SaveAfterAssociations(false)))
	db.Callback().Update().After("gorm:save_after_associations").Register("gorm:after_update", callbacks.AfterUpdate)
	db.Callback().Update().After("gorm:after_update").Register("gorm:commit_or_rollback_transaction", commitOrRetry(func(db *gorm.DB) { db.Callback().Update().Execute(db) }))

	// ── Delete ──────────────────────────────────────────────────────────────
	db.Callback().Delete().Register("gorm:begin_transaction", beginAssociationTx)
	db.Callback().Delete().After("gorm:begin_transaction").Register("gorm:before_delete", callbacks.BeforeDelete)
	db.Callback().Delete().After("gorm:before_delete").Register("gorm:delete_before_associations", saveAssociations(callbacks.DeleteBeforeAssociations))
	db.Callback().Delete().After("gorm:delete_before_associations").Register("surreal:edge_assoc_delete", edgeAssocDeleteCallback)
	db.Callback().Delete().After("surreal:edge_assoc_delete").Register("surreal:edge_assoc_replace", edgeAssocReplaceCallback)
	db.Callback().Delete().After("surreal:edge_assoc_replace").Register("gorm:delete", deleteCallback)
	db.Callback().Delete().After("gorm:delete").Register("gorm:after_delete", callbacks.AfterDelete)
	db.Callback().Delete().After("gorm:after_delete").Register("gorm:commit_or_rollback_transaction", commitOrRetry(func(db *gorm.DB) { db.Callback().Delete().Execute(db) }))

	// ── Row (used internally by GORM for association counts, etc.) ───────────
	db.Callback().Row().Register("surreal:edge_assoc_count", edgeAssocCountCallback)
	db.Callback().Row().After("surreal:edge_assoc_count").Register("gorm:row", rowCallback)

	// ── Query ────────────────────────────────────────────────────────────────
	// Preloads of GORM relationships (belongs-to, has-one, has-many,
	// many2many) run GORM's own foreign-key preloader (gorm:preload, one query
	// per relation); record-link fields become FETCH and edge many2many a
	// graph traversal (handlePreloadAsFetch).
	db.Callback().Query().Register("surreal:handle_preload", handlePreloadAsFetch)
	db.Callback().Query().After("surreal:handle_preload").Register("gorm:query", queryCallback)
	db.Callback().Query().After("gorm:query").Register("gorm:preload", callbacks.Preload)
	db.Callback().Query().After("gorm:preload").Register("gorm:after_query", callbacks.AfterQuery)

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

// beginAssociationTx is GORM's default transaction (gorm:begin_transaction),
// limited to statements that may also write associations or run hooks: a
// create, update or delete of a model with relationships or with lifecycle
// hooks (a hook's error, e.g. from AfterSave, rolls the write back, and the
// hook's own writes go with it). Other statements are one SurrealQL statement,
// atomic on its own, and skip the BEGIN/COMMIT round trips.
// SkipDefaultTransaction turns it off, as in GORM; inside db.Transaction it is
// a no-op.
func beginAssociationTx(db *gorm.DB) {
	if db.Error != nil || db.SkipDefaultTransaction || db.Statement.Schema == nil {
		return
	}
	if _, inTx := txFromStatement(db); inTx {
		return
	}
	sch := db.Statement.Schema
	rels := &sch.Relationships
	hooks := !db.Statement.SkipHooks && (sch.BeforeCreate || sch.AfterCreate || sch.BeforeUpdate || sch.AfterUpdate ||
		sch.BeforeSave || sch.AfterSave || sch.BeforeDelete || sch.AfterDelete)
	if !hooks && len(rels.BelongsTo)+len(rels.HasOne)+len(rels.HasMany)+len(rels.Many2Many) == 0 && len(rels.EmbeddedRelations) == 0 {
		return
	}
	if db.Statement.ReflectValue.IsValid() && db.Statement.ReflectValue.Kind() == reflect.Map {
		return
	}
	callbacks.BeginTransaction(db)
	if _, started := db.InstanceGet("gorm:started_transaction"); started {
		snapshotForRetry(db) // for commitOrRetry (tx_retry.go)
	}
}

// saveAssociations runs one of GORM's association callbacks with the
// many2many relationships that go through an edge table left out: those are
// written by the edge callbacks as RELATE (callback_edge.go, updateCallback).
func saveAssociations(fn func(*gorm.DB)) func(*gorm.DB) {
	return func(db *gorm.DB) {
		if db.Error != nil || db.Statement.Schema == nil {
			return
		}
		d, _ := db.Dialector.(*Dialector)
		var edges []string
		for _, rel := range db.Statement.Schema.Relationships.Many2Many {
			if d != nil && rel.JoinTable != nil {
				if _, ok := d.FindEdgeTable(rel.JoinTable.Table); ok {
					edges = append(edges, rel.Name)
				}
			}
		}
		if len(edges) == 0 {
			fn(db)
			return
		}
		omits := db.Statement.Omits
		db.Statement.Omits = append(append([]string{}, omits...), edges...)
		fn(db)
		db.Statement.Omits = omits
	}
}

// preparedConnPoolKey stores, in Statement.Settings, the PrepareStmt wrapper
// that unwrapPreparedStmt removed, so rewrapPreparedStmt can put it back.
const preparedConnPoolKey = "surrealdb:prepared_stmt_conn_pool"

// unwrapPreparedStmt makes gorm's PrepareStmt mode (gorm.Config.PrepareStmt /
// Session{PrepareStmt: true}) work with the driver.
//
// The driver's callbacks recognise a transaction by its connection type.
// PrepareStmt wraps the connection (*gorm.PreparedStmtDB, and
// *gorm.PreparedStmtTX inside a transaction), which would hide the open
// transaction from them. So for the duration of each operation the wrapper is
// replaced by the connection it wraps and kept in the statement's settings;
// runStatement (prepared_stmt.go) runs the callbacks' SurrealQL through it, so
// gorm's statement cache is used as with any SQL driver.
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
