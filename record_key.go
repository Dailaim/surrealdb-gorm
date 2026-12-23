package surrealdb

import (
	"context"
	"database/sql/driver"
	"math"
	"reflect"
	"strconv"
	"strings"

	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// Primary key → record id mapping.
//
// Every SurrealDB record lives at a record id `table:key`. The driver maps a
// model's GORM primary key onto that id so that Save, Update, Delete and
// OnConflict upserts address one record directly (`UPDATE $id`, `DELETE $id`,
// `INSERT ... ON DUPLICATE KEY UPDATE`) instead of scanning by a field:
//
//   - RecordID primary key (models.BaseModel, `ID *types.RecordID`): the value
//     is the record id itself.
//   - any other single primary key: table:<value>. Strings stay strings
//     (`languages:⟨en⟩`), every signed or unsigned integer becomes an int64
//     key (`animals:42`), driver.Valuer types are mapped through Value().
//   - composite primary key: an array id in schema order (`pairs:['a', 1]`).
//
// Non-`id` primary key columns are still written as ordinary fields too, so
// `Where("code = ?", ...)` keeps working. A zero primary key value has no
// record id: an integer auto-increment key (gorm.Model) gets the next value of
// the table's sequence (autoincrement.go), any other key a server-generated id.

var (
	typesRecordIDType = reflect.TypeOf(TypesM.RecordID{})
	sdkRecordIDType   = reflect.TypeOf(sdkModels.RecordID{})
)

// isRecordIDField reports whether a schema field holds a SurrealDB record id
// (types.RecordID or the SDK's models.RecordID, by value or pointer).
func isRecordIDField(f *schema.Field) bool {
	t := f.FieldType
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t == typesRecordIDType || t == sdkRecordIDType
}

// hasRecordIDPrimaryKey reports whether sch's primary key is a single RecordID
// field, i.e. whether the primary key value already is the record id.
func hasRecordIDPrimaryKey(sch *schema.Schema) bool {
	return sch != nil && len(sch.PrimaryFields) == 1 && isRecordIDField(sch.PrimaryFields[0])
}

// primaryKeyRecordID returns the record id that stores the struct value rv
// (see the mapping above), or nil when sch has no primary key or any primary
// key value is zero.
func primaryKeyRecordID(ctx context.Context, sch *schema.Schema, table string, rv reflect.Value) *sdkModels.RecordID {
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if sch == nil || len(sch.PrimaryFields) == 0 || !rv.IsValid() || rv.Kind() != reflect.Struct {
		return nil
	}
	if hasRecordIDPrimaryKey(sch) {
		v, isZero := sch.PrimaryFields[0].ValueOf(ctx, rv)
		if isZero {
			return nil
		}
		return extractRecordID(v)
	}
	keys := make([]any, 0, len(sch.PrimaryFields))
	for _, f := range sch.PrimaryFields {
		v, isZero := f.ValueOf(ctx, rv)
		if isZero {
			return nil
		}
		k := recordKeyValue(v)
		if k == nil {
			return nil
		}
		keys = append(keys, k)
	}
	if table == "" {
		table = sch.Table
	}
	if len(keys) == 1 {
		return &sdkModels.RecordID{Table: table, ID: keys[0]}
	}
	return &sdkModels.RecordID{Table: table, ID: keys}
}

// compositeRecordKey returns the SurrealQL array key of a composite primary
// key for insertWithSequence: the allocated sequence value (`$sg_free[…]`) in
// the position of the auto-increment column autoCol, the row's own column
// (`$r.col`) elsewhere, in schema order. It is "" for a single primary key.
func compositeRecordKey(sch *schema.Schema, autoCol string) string {
	if sch == nil || len(sch.PrimaryFields) < 2 {
		return ""
	}
	parts := make([]string, len(sch.PrimaryFields))
	for i, f := range sch.PrimaryFields {
		if f.DBName == autoCol {
			parts[i] = "$sg_free[$sg_slot[$i]]"
		} else {
			parts[i] = "$r." + quoteIdent(f.DBName)
		}
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// recordKeyValue converts a primary key value into a record id key: strings
// stay strings, integers become int64, driver.Valuer types go through Value().
func recordKeyValue(v any) any {
	if valuer, ok := v.(driver.Valuer); ok {
		dv, err := valuer.Value()
		if err != nil || dv == nil {
			return nil
		}
		v = dv
	}
	if b, ok := v.([]byte); ok {
		return string(b)
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.String:
		return rv.String()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int()
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		if u := rv.Uint(); u <= math.MaxInt64 {
			return int64(u)
		}
		return strconv.FormatUint(rv.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		f := rv.Float()
		if f == math.Trunc(f) && math.Abs(f) < 1<<53 {
			return int64(f)
		}
		return strconv.FormatFloat(f, 'g', -1, 64)
	case reflect.Bool:
		return strconv.FormatBool(rv.Bool())
	}
	return TypesM.ToSDKValue(rv.Interface())
}

// statementRecordTargets returns the record ids addressed by the statement's
// value: one per struct (or slice element) whose primary key is set. ok is
// false when any element has no primary key value, because then the value
// cannot be addressed by record id alone.
func statementRecordTargets(db *gorm.DB, rv reflect.Value) (ids []*sdkModels.RecordID, ok bool) {
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	stmt := db.Statement
	switch rv.Kind() {
	case reflect.Struct:
		if id := recordTargetOf(stmt, rv); id != nil {
			return []*sdkModels.RecordID{id}, true
		}
		return nil, false
	case reflect.Slice, reflect.Array:
		if rv.Len() == 0 {
			return nil, false
		}
		for i := 0; i < rv.Len(); i++ {
			id := recordTargetOf(stmt, rv.Index(i))
			if id == nil {
				return nil, false
			}
			ids = append(ids, id)
		}
		return ids, true
	}
	return nil, false
}

// recordTargetOf maps one struct value to its record id, falling back to
// types.Identifiable for models whose id field is not the GORM primary key.
func recordTargetOf(stmt *gorm.Statement, rv reflect.Value) *sdkModels.RecordID {
	if id := primaryKeyRecordID(stmt.Context, stmt.Schema, stmt.Table, rv); id != nil {
		return id
	}
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	if rv.CanAddr() {
		if ident, ok := rv.Addr().Interface().(TypesM.Identifiable); ok {
			if id := ident.GetID(); id != nil {
				native := id.RecordID
				return &native
			}
		}
	}
	return nil
}
