package surrealdb

import (
	"fmt"
	"reflect"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	localModels "github.com/dailaim/surrealdb-gorm/v2/models"
	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// hasDeletedAt checks whether the given value (expected to be a struct or pointer
// to struct) contains a field named "DeletedAt" at any nesting level (embedded).
func hasDeletedAt(v interface{}) bool {
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Ptr {
		rv = rv.Elem()
	}
	if !rv.IsValid() || rv.Kind() != reflect.Struct {
		return false
	}
	return lookUpDeletedAt(rv.Type())
}

func lookUpDeletedAt(rt reflect.Type) bool {
	if rt.Kind() != reflect.Struct {
		return false
	}
	for i := 0; i < rt.NumField(); i++ {
		field := rt.Field(i)
		if field.Name == "DeletedAt" {
			return true
		}
		if field.Anonymous && field.Type.Kind() == reflect.Struct {
			if lookUpDeletedAt(field.Type) {
				return true
			}
		}
	}
	return false
}

// hasWhereConditions reports whether the statement carries any WHERE
// expressions. Used to avoid emitting a dangling "WHERE" (which SurrealDB
// rejects) for global, unconditional deletes.
func hasWhereConditions(stmt *gorm.Statement) bool {
	if c, ok := stmt.Clauses["WHERE"]; ok {
		if w, ok := c.Expression.(clause.Where); ok {
			return len(w.Exprs) > 0
		}
	}
	return false
}

func deleteCallback(db *gorm.DB) {
	if db.Error != nil {
		return
	}

	dialector := db.Dialector.(*Dialector)

	// NOTE: Schema.DeleteClauses are intentionally not added (unlike GORM's
	// default delete callback): gorm.DeletedAt's SoftDeleteDeleteClause builds
	// its own UPDATE ... WHERE into stmt.SQL as soon as it is added. The soft
	// delete statement is assembled below instead, for gorm.DeletedAt and
	// types.DeletedAt alike.

	// Detect an edge model being deleted directly.
	rv := db.Statement.ReflectValue
	for rv.Kind() == reflect.Pointer {
		rv = rv.Elem()
	}
	if !db.DryRun && rv.IsValid() && rv.CanAddr() {
		if edge, ok := rv.Addr().Interface().(localModels.EdgeRelation); ok {
			if model, ok := db.Statement.Model.(TypesM.Identifiable); ok && model.GetID() != nil {
				recID := model.GetID()

				// If the edge model has DeletedAt and is not Unscoped, perform soft-delete.
				if hasDeletedAt(db.Statement.Model) && !db.Statement.Unscoped {
					_, err := execTxQuery(db, dialector,
						"UPDATE $id SET deleted_at = time::now(), updated_at = time::now()",
						map[string]interface{}{"id": &recID.RecordID})
					if err != nil {
						db.AddError(err)
						return
					}
					db.RowsAffected = 1
					_ = edge
					return
				}

				// Hard delete for edges without DeletedAt or when Unscoped.
				results, err := execTxQuery(db, dialector,
					"DELETE $id",
					map[string]interface{}{"id": &recID.RecordID})
				if err != nil {
					db.AddError(err)
					return
				}
				if len(*results) > 0 && (*results)[0].Status != "OK" {
					db.AddError(fmt.Errorf("surrealdb delete edge error: %v", (*results)[0]))
					return
				}
				db.RowsAffected = 1
				_ = edge
				return
			}
		}
	}

	if db.Statement.SQL.Len() == 0 {
		db.Statement.SQL.Grow(100)
		coerceConditionValues(db.Statement)

		// The records addressed by the value being deleted (db.Delete(&p),
		// db.Delete(&[]T{...})) — by record id, see record_key.go. Without a
		// primary key on the value, fall back to the model (db.Model(&p)).
		targets, ok := statementRecordTargets(db, db.Statement.ReflectValue)
		if !ok && db.Statement.Model != nil && db.Statement.Model != db.Statement.Dest {
			targets, ok = statementRecordTargets(db, reflect.ValueOf(db.Statement.Model))
		}
		if !ok {
			targets = nil
		}

		softDelete := !db.Statement.Unscoped && db.Statement.Schema != nil &&
			db.Statement.Schema.LookUpField("DeletedAt") != nil

		// GORM's guard: deleting without a target or a condition would wipe
		// the table; require AllowGlobalUpdate (gorm.ErrMissingWhereClause).
		if len(targets) == 0 && !hasWhereConditions(db.Statement) && !db.AllowGlobalUpdate {
			db.AddError(gorm.ErrMissingWhereClause)
			return
		}

		// What to touch: the record ids themselves, or the table.
		var what clause.Expr
		if len(targets) > 0 {
			what = clause.Expr{SQL: strings.TrimSuffix(strings.Repeat("?, ", len(targets)), ", ")}
			for _, t := range targets {
				what.Vars = append(what.Vars, t)
			}
		} else {
			what = clause.Expr{SQL: "?", Vars: []interface{}{clause.Table{Name: clause.CurrentTable}}}
		}

		if softDelete {
			// Soft delete: set deleted_at on records that are not already
			// deleted. (GORM's SoftDeleteDeleteClause would build a second
			// WHERE, so the statement is assembled here.)
			// The deletion time comes from GORM's NowFunc and is written into
			// the value too (as GORM does), so u.DeletedAt is set after
			// db.Delete(&u).
			db.Statement.Clauses["UPDATE"] = clause.Clause{Name: "UPDATE", Expression: what}
			now := db.Statement.DB.NowFunc()
			deletedAt := "deleted_at"
			if f := db.Statement.Schema.LookUpField("DeletedAt"); f != nil && f.DBName != "" {
				deletedAt = f.DBName
			}
			set := clause.Set{{Column: clause.Column{Name: deletedAt}, Value: now}}
			if f := db.Statement.Schema.LookUpField("UpdatedAt"); f != nil && f.DBName != "" {
				set = append(set, clause.Assignment{Column: clause.Column{Name: f.DBName}, Value: clause.Expr{SQL: "time::now()"}})
			}
			db.Statement.AddClause(set)
			if rv := reflect.Indirect(db.Statement.ReflectValue); rv.Kind() == reflect.Struct && rv.CanAddr() {
				if f := db.Statement.Schema.LookUpField(deletedAt); f != nil {
					_ = f.Set(db.Statement.Context, rv, now) // best effort, like a RETURNING
				}
			}
			// Only live records, with the user's OR conditions grouped
			// (`(a OR b) AND deleted_at IS NULL`, NONE included by executeSQL).
			addSoftDeleteQueryClause(db.Statement)
			db.Statement.BuildClauses = []string{"UPDATE", "SET"}
		} else {
			// Hard delete. RETURN BEFORE makes the statement report the
			// deleted records, so RowsAffected is exact.
			db.Statement.Clauses["DELETE"] = clause.Clause{Name: "DELETE", Expression: what}
			db.Statement.Clauses["RETURN"] = clause.Clause{Name: "RETURN", Expression: clause.Expr{SQL: "BEFORE"}}
			db.Statement.BuildClauses = []string{"DELETE"}
		}
		if hasWhereConditions(db.Statement) {
			db.Statement.BuildClauses = append(db.Statement.BuildClauses, "WHERE")
		}
		if !softDelete {
			db.Statement.BuildClauses = append(db.Statement.BuildClauses, "RETURN")
		}
		db.Statement.Build(db.Statement.BuildClauses...)
		if !db.DryRun {
			foldColumnCase(db) // Where("Code = ?") on column `code` (column_case.go)
		}
	} else if strings.HasPrefix(db.Statement.SQL.String(), "-- edge assoc") {
		return // handled by edgeAssocDeleteCallback / edgeAssocReplaceCallback
	}

	if db.DryRun || db.Error != nil {
		return
	}
	// The result rows are the deleted (or soft-deleted) records; only their
	// count matters. Keep them out of Dest so the caller's value (possibly a
	// slice in a different order) is not overwritten.
	dest := db.Statement.Dest
	db.Statement.Dest = nil
	executeSQL(db)
	db.Statement.Dest = dest
}
