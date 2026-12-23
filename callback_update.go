package surrealdb

import (
	"reflect"

	"github.com/surrealdb/surrealdb.go/v2"
	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

func updateCallback(db *gorm.DB) {
	// Save edge join tables NOW before building the UPDATE SQL.
	if db.Statement.Schema != nil && db.Error == nil {
		dialector := db.Dialector.(*Dialector)
		rv := db.Statement.ReflectValue
		for rv.Kind() == reflect.Pointer {
			rv = rv.Elem()
		}
		if rv.Kind() == reflect.Struct {
			for _, rel := range db.Statement.Schema.Relationships.Many2Many {
				if rel.JoinTable == nil {
					continue
				}
				registeredEdge, ok := dialector.FindEdgeTable(rel.JoinTable.Table)
				if !ok {
					continue
				}
				fieldVal := rel.Field.ReflectValueOf(db.Statement.Context, rv)
				if fieldVal.Kind() == reflect.Pointer {
					fieldVal = fieldVal.Elem()
				}
				if fieldVal.Kind() != reflect.Slice || fieldVal.Len() == 0 {
					continue
				}

				var inID *sdkModels.RecordID
				for _, ref := range rel.References {
					if ref.OwnPrimaryKey {
						v, isZero := ref.PrimaryKey.ValueOf(db.Statement.Context, rv)
						if !isZero {
							inID = extractRecordID(v)
						}
						break
					}
				}
				if inID == nil {
					continue
				}

				for i := 0; i < fieldVal.Len(); i++ {
					elem := fieldVal.Index(i)
					for elem.Kind() == reflect.Pointer {
						elem = elem.Elem()
					}
					var outID *sdkModels.RecordID
					for _, ref := range rel.References {
						if !ref.OwnPrimaryKey && ref.PrimaryValue == "" {
							v, isZero := ref.PrimaryKey.ValueOf(db.Statement.Context, elem)
							if !isZero {
								outID = extractRecordID(v)
							}
							break
						}
					}
					if outID == nil {
						continue
					}
					rel2 := &surrealdb.Relationship{
						In:       *inID,
						Out:      *outID,
						Relation: sdkModels.Table(registeredEdge),
					}
					var relErr error
					if txConn, ok := db.Statement.ConnPool.(*surrealTx); ok {
						_, relErr = surrealdb.InsertRelation[interface{}](db.Statement.Context, txConn.SDKTx(), rel2)
					} else {
						_, relErr = surrealdb.InsertRelation[interface{}](db.Statement.Context, dialector.Conn, rel2)
					}
					if relErr != nil {
						db.AddError(relErr)
						return
					}
				}
			}
		}
	}

	if db.Error != nil {
		return
	}

	if db.Statement.Schema != nil {
		for _, c := range db.Statement.Schema.UpdateClauses {
			db.Statement.AddClause(c)
		}
	}

	if db.Statement.SQL.Len() == 0 {
		db.Statement.SQL.Grow(180)
		coerceConditionValues(db.Statement)

		// A struct model whose primary key is set is updated by record id
		// (`UPDATE $id SET ...`): no table scan, and it works for every
		// primary key type (see record_key.go). Slices keep GORM's
		// `WHERE pk IN (...)` condition.
		var target *sdkModels.RecordID
		if rv := reflect.Indirect(db.Statement.ReflectValue); rv.Kind() == reflect.Struct {
			target = recordTargetOf(db.Statement, rv)
		}

		db.Statement.AddClauseIfNotExists(clause.Update{})

		// GORM computes the SET list: map/struct dests, Select/Omit, and
		// UpdatedAt (refreshed by Save/Update/Updates, not by UpdateColumn(s),
		// which set SkipHooks). It also adds `pk = value` conditions for the
		// model's primary key.
		if _, ok := db.Statement.Clauses["SET"]; !ok {
			set := callbacks.ConvertToAssignments(db.Statement)
			if db.Error != nil {
				return
			}
			if len(set) == 0 {
				return // nothing to update
			}
			// Like GORM: the SET list belongs to this call only, a chained
			// .UpdateColumn(...) computes its own.
			defer delete(db.Statement.Clauses, "SET")
			db.Statement.AddClause(set)
		}

		if target != nil {
			db.Statement.Clauses["UPDATE"] = clause.Clause{
				Name:       "UPDATE",
				Expression: clause.Expr{SQL: "?", Vars: []interface{}{target}},
			}
			mapPrimaryKeyIDCondition(db.Statement, target)
		}

		addSoftDeleteFilter(db.Statement)

		if target == nil && !hasUserConditions(db.Statement) {
			if !db.AllowGlobalUpdate {
				db.AddError(gorm.ErrMissingWhereClause)
				return
			}
		}

		db.Statement.BuildClauses = []string{"UPDATE", "SET"}
		if hasWhereConditions(db.Statement) {
			db.Statement.BuildClauses = append(db.Statement.BuildClauses, "WHERE")
		}
		db.Statement.Build(db.Statement.BuildClauses...)
		if !db.DryRun {
			foldColumnCase(db) // Where("Code = ?") on column `code` (column_case.go)
		}
	}

	if db.DryRun || db.Error != nil {
		return
	}
	executeSQL(db)
}

// mapPrimaryKeyIDCondition fixes the `id = value` condition that GORM's
// ConvertToAssignments adds for a primary key column named id (clause.Eq with
// a plain string column): the stored id is the record id, so a non-RecordID
// key value (`id = 1`, `id = "abc"`) is replaced by target. Conditions on
// other key columns stay as they are (those columns are stored as fields),
// and so do conditions written by the user.
func mapPrimaryKeyIDCondition(stmt *gorm.Statement, target *sdkModels.RecordID) {
	if stmt.Schema == nil || hasRecordIDPrimaryKey(stmt.Schema) {
		return
	}
	c, ok := stmt.Clauses["WHERE"]
	if !ok {
		return
	}
	where, ok := c.Expression.(clause.Where)
	if !ok {
		return
	}
	exprs := make([]clause.Expression, len(where.Exprs))
	for i, e := range where.Exprs {
		if eq, ok := e.(clause.Eq); ok && eq.Column == "id" {
			if f := stmt.Schema.LookUpField("id"); f != nil && f.PrimaryKey {
				eq.Value = target
				e = eq
			}
		}
		exprs[i] = e
	}
	where.Exprs = exprs
	c.Expression = where
	stmt.Clauses["WHERE"] = c
}

// softDeleteCondition is the "not soft-deleted" filter for the driver's own
// types.DeletedAt: a live record has deleted_at NULL or absent (NONE).
func softDeleteCondition(dbName string) clause.Expression {
	return clause.Expr{SQL: "(`" + dbName + "` IS NULL OR `" + dbName + "` IS NONE)"}
}

// softDeleteFieldOf returns the soft-delete field of a model that uses the
// driver's types.DeletedAt (gorm.DeletedAt brings its own clauses), or nil.
func softDeleteFieldOf(stmt *gorm.Statement) *schema.Field {
	if stmt.Schema == nil {
		return nil
	}
	f := stmt.Schema.LookUpField("DeletedAt")
	if f == nil || f.DBName == "" {
		return nil
	}
	if _, gormSoftDelete := stmt.Clauses["soft_delete_enabled"]; gormSoftDelete {
		return nil
	}
	return f
}

// addSoftDeleteFilter makes updates skip soft-deleted records, as GORM does
// for gorm.DeletedAt, unless the statement is Unscoped.
func addSoftDeleteFilter(stmt *gorm.Statement) {
	if stmt.Unscoped {
		return
	}
	if f := softDeleteFieldOf(stmt); f != nil {
		stmt.AddClause(clause.Where{Exprs: []clause.Expression{softDeleteCondition(f.DBName)}})
	}
}

// isSoftDeleteCondition reports whether e is the filter added by
// addSoftDeleteFilter.
func isSoftDeleteCondition(stmt *gorm.Statement, e clause.Expression) bool {
	f := softDeleteFieldOf(stmt)
	if f == nil {
		return false
	}
	x, ok := e.(clause.Expr)
	return ok && len(x.Vars) == 0 && x.SQL == softDeleteCondition(f.DBName).(clause.Expr).SQL
}

// hasUserConditions reports whether the WHERE clause has conditions other
// than the soft-delete filter — GORM's missing-WHERE guard
// (gorm.ErrMissingWhereClause) for updates and deletes.
func hasUserConditions(stmt *gorm.Statement) bool {
	c, ok := stmt.Clauses["WHERE"]
	if !ok {
		return false
	}
	where, _ := c.Expression.(clause.Where)
	n := 0
	for _, e := range where.Exprs {
		if !isSoftDeleteCondition(stmt, e) {
			n++
		}
	}
	if _, ok := stmt.Clauses["soft_delete_enabled"]; ok {
		n-- // gorm.DeletedAt's `deleted_at IS NULL`
	}
	return n > 0
}
