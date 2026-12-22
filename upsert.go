package surrealdb

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"time"

	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// createByRecordID handles the creates whose record id is known up front, and
// every create with an OnConflict clause, with one SurrealQL INSERT:
//
//	INSERT [IGNORE] INTO `table` $rows [ON DUPLICATE KEY UPDATE col = $input.col, ...]
//
// Each row carries its record id (see record_key.go), so a duplicate primary
// key is a duplicate record id: a plain Create fails with "already exists",
// OnConflict{DoNothing} becomes INSERT IGNORE, and UpdateAll / DoUpdates
// become ON DUPLICATE KEY UPDATE (`excluded.col` → `$input.col`). Save on a
// value whose record does not exist yet ends here too (GORM retries a Save
// that updated nothing as Create + OnConflict{UpdateAll}), so Save upserts.
//
// It returns false, leaving the statement untouched, when it does not apply:
// no schema, no OnConflict clause and no row with a primary key value.
func createByRecordID(db *gorm.DB) bool {
	stmt := db.Statement
	sch := stmt.Schema
	if sch == nil {
		return false
	}
	rv := reflect.Indirect(stmt.ReflectValue)
	var elems []reflect.Value
	switch rv.Kind() {
	case reflect.Struct:
		elems = []reflect.Value{rv}
	case reflect.Slice, reflect.Array:
		for i := 0; i < rv.Len(); i++ {
			e := rv.Index(i)
			for e.Kind() == reflect.Pointer || e.Kind() == reflect.Interface {
				if e.IsNil() {
					break
				}
				e = e.Elem()
			}
			if e.Kind() == reflect.Struct && e.CanAddr() {
				elems = append(elems, e)
			}
		}
	default:
		return false
	}
	if len(elems) == 0 {
		return false
	}

	onConflict, hasConflict := conflictClause(stmt)
	ids := make([]*sdkModels.RecordID, len(elems))
	keyed := false
	for i, e := range elems {
		ids[i] = primaryKeyRecordID(stmt.Context, sch, stmt.Table, e)
		keyed = keyed || ids[i] != nil
	}
	if !hasConflict && !keyed {
		return false
	}

	// Timestamps, as GORM's create does: fill zero CreatedAt/UpdatedAt, and
	// always refresh UpdatedAt for Save on a slice (gorm:update_track_time).
	now := db.NowFunc()
	_, trackTime := db.Get("gorm:update_track_time")
	rows := make([]map[string]interface{}, len(elems))
	for i, e := range elems {
		for _, f := range sch.Fields {
			if f.DBName == "" {
				continue
			}
			if f.AutoCreateTime > 0 {
				if _, isZero := f.ValueOf(stmt.Context, e); isZero {
					_ = f.Set(stmt.Context, e, autoTimeValue(now, f.AutoCreateTime))
				}
			}
			if f.AutoUpdateTime > 0 {
				if _, isZero := f.ValueOf(stmt.Context, e); isZero || trackTime {
					_ = f.Set(stmt.Context, e, autoTimeValue(now, f.AutoUpdateTime))
				}
			}
		}
		row := make(map[string]interface{})
		for _, f := range sch.Fields {
			if f.DBName == "" || !f.Creatable {
				continue
			}
			if v, isZero := f.ValueOf(stmt.Context, e); !isZero {
				row[f.DBName] = TypesM.ToSDKValue(v)
			}
		}
		if ids[i] != nil {
			row["id"] = ids[i]
		}
		rows[i] = row
	}

	params := map[string]interface{}{"rows": rows}
	var sql strings.Builder
	sql.WriteString("INSERT ")
	if hasConflict && !conflictUpdates(onConflict) {
		sql.WriteString("IGNORE ")
	}
	sql.WriteString("INTO ")
	sql.WriteString(quoteIdent(stmt.Table))
	sql.WriteString(" $rows")
	if hasConflict && conflictUpdates(onConflict) {
		set, err := conflictAssignments(sch, onConflict, params)
		if err != nil {
			db.AddError(err)
			return true
		}
		if len(set) > 0 {
			sql.WriteString(" ON DUPLICATE KEY UPDATE ")
			sql.WriteString(strings.Join(set, ", "))
		} else {
			// Nothing to update: behave like DoNothing.
			s := strings.Replace(sql.String(), "INSERT INTO", "INSERT IGNORE INTO", 1)
			sql.Reset()
			sql.WriteString(s)
		}
	}

	begin := time.Now()
	query := sql.String()
	defer func() {
		db.Logger.Trace(stmt.Context, begin, func() (string, int64) { return query, db.RowsAffected }, db.Error)
	}()

	results, err := execTxQuery(db, db.Dialector.(*Dialector), query, params)
	if err != nil {
		db.AddError(err)
		return true
	}
	if len(*results) == 0 {
		return true
	}
	res := (*results)[0]
	if res.Status != "OK" {
		db.AddError(newStatusError("insert", query, res.Status, res.Result))
		return true
	}
	created, _ := res.Result.([]interface{})
	db.RowsAffected = int64(len(created))
	writeBackRows(stmt, elems, ids, created)
	return true
}

// conflictClause returns the statement's OnConflict clause, if any.
func conflictClause(stmt *gorm.Statement) (clause.OnConflict, bool) {
	c, ok := stmt.Clauses["ON CONFLICT"]
	if !ok {
		return clause.OnConflict{}, false
	}
	oc, ok := c.Expression.(clause.OnConflict)
	return oc, ok
}

// conflictUpdates reports whether a conflict updates the existing record
// (UpdateAll or DoUpdates) rather than leaving it alone.
func conflictUpdates(oc clause.OnConflict) bool {
	return !oc.DoNothing && (oc.UpdateAll || len(oc.DoUpdates) > 0)
}

// conflictAssignments renders the ON DUPLICATE KEY UPDATE list. UpdateAll
// updates every updatable, non-primary-key column except creation times with
// the incoming value; DoUpdates is taken as is, with `excluded.col` (as built
// by clause.AssignmentColumns) mapped to `$input.col`.
func conflictAssignments(sch *schema.Schema, oc clause.OnConflict, params map[string]interface{}) ([]string, error) {
	var set []string
	if oc.UpdateAll {
		for _, f := range sch.Fields {
			if f.DBName == "" || f.DBName == "id" || f.PrimaryKey || !f.Updatable || f.AutoCreateTime > 0 {
				continue
			}
			set = append(set, fmt.Sprintf("%s = $input.%s", quoteIdent(f.DBName), quoteIdent(f.DBName)))
		}
		return set, nil
	}
	for i, a := range oc.DoUpdates {
		col := quoteIdent(a.Column.Name)
		switch v := a.Value.(type) {
		case clause.Column:
			if v.Table == "excluded" {
				set = append(set, fmt.Sprintf("%s = $input.%s", col, quoteIdent(v.Name)))
			} else {
				set = append(set, fmt.Sprintf("%s = %s", col, quoteIdent(v.Name)))
			}
		case clause.Expr:
			if len(v.Vars) > 0 {
				return nil, fmt.Errorf("surrealdb: OnConflict DoUpdates expression with arguments is not supported: %s", v.SQL)
			}
			set = append(set, fmt.Sprintf("%s = %s", col, v.SQL))
		default:
			key := fmt.Sprintf("u%d", i+1)
			params[key] = TypesM.ToSDKValue(v)
			set = append(set, fmt.Sprintf("%s = $%s", col, key))
		}
	}
	return set, nil
}

// writeBackRows copies the stored records (server-assigned id, defaults,
// values kept on conflict) back into the created values. Rows are matched by
// record id, or by position when the ids were generated by the server.
func writeBackRows(stmt *gorm.Statement, elems []reflect.Value, ids []*sdkModels.RecordID, created []interface{}) {
	byID := make(map[string]map[string]interface{}, len(created))
	var rows []map[string]interface{}
	for _, r := range created {
		m, ok := r.(map[string]interface{})
		if !ok {
			return
		}
		rows = append(rows, m)
		if rid := extractRecordID(m["id"]); rid != nil {
			byID[rid.String()] = m
		}
	}
	mappedKey := !hasRecordIDPrimaryKey(stmt.Schema)
	for i, e := range elems {
		var row map[string]interface{}
		if ids[i] != nil {
			row = byID[ids[i].String()]
		}
		if row == nil && len(rows) == len(elems) {
			row = rows[i]
		}
		if row == nil {
			continue
		}
		for _, f := range stmt.Schema.Fields {
			if f.DBName == "" {
				continue
			}
			if mappedKey && (f.PrimaryKey || f.DBName == "id") {
				continue // the key is already in the value; `id` is the record id
			}
			v, ok := row[f.DBName]
			if !ok {
				continue
			}
			fv := f.ReflectValueOf(stmt.Context, e)
			if !fv.CanAddr() {
				continue
			}
			if b, err := json.Marshal(v); err == nil {
				_ = json.Unmarshal(b, fv.Addr().Interface())
			}
		}
	}
}

// autoTimeValue is the value GORM stores in an autoCreateTime/autoUpdateTime
// field of the given kind.
func autoTimeValue(now time.Time, t schema.TimeType) interface{} {
	switch t {
	case schema.UnixNanosecond:
		return now.UnixNano()
	case schema.UnixMillisecond:
		return now.UnixMilli()
	case schema.UnixSecond:
		return now.Unix()
	}
	return now
}

// quoteIdent backtick-quotes a SurrealQL identifier.
func quoteIdent(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "\\`") + "`"
}
