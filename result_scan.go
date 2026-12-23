package surrealdb

import (
	stdsql "database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"time"

	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// ============================================================================
// Result decoding
//
// A SurrealDB result set is decoded the way GORM decodes rows from any SQL
// driver: through gorm.Scan, fed by resultRows (a gorm.Rows over the decoded
// SDK values). gorm.Scan picks the destination of every column (struct field
// by column name, serializer, map entry typed by the model field, single value,
// sql.Scanner) and honours field permissions (`->:false`, `-`), so this file
// only has to put one SDK value into one Go destination: assignResult.
// ============================================================================

// resultRows is a gorm.Rows over a decoded SurrealDB result.
type resultRows struct {
	columns []string
	rows    []interface{}
	idx     int
	cur     interface{}
}

// newResultRows builds the rows of result (a list of documents, a single
// document or scalars). The columns are the union of the documents' keys,
// plus extra: the columns a SQL `SELECT *` would return even when SurrealDB
// omits them because they are NONE.
func newResultRows(result interface{}, extra []string) *resultRows {
	r := &resultRows{}
	switch v := result.(type) {
	case nil:
	case []interface{}:
		r.rows = v
	case []map[string]interface{}:
		r.rows = make([]interface{}, len(v))
		for i := range v {
			r.rows[i] = v[i]
		}
	default:
		r.rows = []interface{}{v}
	}
	seen := map[string]bool{}
	docs := false
	for _, row := range r.rows {
		m, ok := row.(map[string]interface{})
		if !ok {
			continue
		}
		docs = true
		for k := range m {
			if !seen[k] {
				seen[k] = true
				r.columns = append(r.columns, k)
			}
		}
	}
	if len(r.rows) > 0 && !docs {
		r.columns = []string{"value"}
		return r
	}
	sort.Strings(r.columns)
	for _, k := range extra {
		if !seen[k] {
			seen[k] = true
			r.columns = append(r.columns, k)
		}
	}
	return r
}

func (r *resultRows) Columns() ([]string, error) {
	return append([]string(nil), r.columns...), nil
}

// ColumnTypes returns no types: gorm.Scan then scans untyped columns into
// interface{} values (see assignResult for what they hold).
func (r *resultRows) ColumnTypes() ([]*stdsql.ColumnType, error) { return nil, nil }

func (r *resultRows) Next() bool {
	if r.idx >= len(r.rows) {
		r.cur = nil
		return false
	}
	r.cur = r.rows[r.idx]
	r.idx++
	return true
}

func (r *resultRows) Err() error   { return nil }
func (r *resultRows) Close() error { return nil }

// Scan assigns the current row's columns to dest, in column order. nil
// destinations (columns gorm.Scan has no use for) are skipped.
func (r *resultRows) Scan(dest ...interface{}) error {
	if r.idx == 0 || r.idx > len(r.rows) {
		return io.EOF
	}
	m, isDoc := r.cur.(map[string]interface{})
	var errs []error
	for i, d := range dest {
		if d == nil || i >= len(r.columns) {
			continue
		}
		var v interface{}
		if isDoc {
			v = m[r.columns[i]]
		} else {
			v = r.cur
		}
		if err := assignResult(d, v); err != nil {
			if isDoc && r.columns[i] == "id" && isSDKRecordID(v) {
				// A record whose key does not fit the model's plain key
				// (users:⟨random⟩ in an integer-keyed table, e.g. written by
				// raw SurrealQL) reads with a zero key instead of failing
				// the whole query; its other fields are still read.
				continue
			}
			errs = append(errs, fmt.Errorf("surrealdb: column %q: %w", r.columns[i], err))
		}
	}
	return errors.Join(errs...)
}

func isSDKRecordID(v interface{}) bool {
	switch v.(type) {
	case sdkModels.RecordID, *sdkModels.RecordID:
		return true
	}
	return false
}

// naturalValue converts SDK-specific values into the Go values an untyped
// destination (interface{}, a map entry) should hold: datetimes become
// time.Time, record ids an SDK models.RecordID, integers int64 (a u64 above
// MaxInt64 its decimal text), recursively for nested documents and arrays.
// Everything else is returned as decoded.
func naturalValue(v interface{}) interface{} {
	switch x := v.(type) {
	case sdkModels.CustomDateTime:
		return x.Time
	case *sdkModels.CustomDateTime:
		if x == nil {
			return nil
		}
		return x.Time
	case *sdkModels.RecordID:
		if x == nil {
			return nil
		}
		return *x
	case *sdkModels.CustomNil, sdkModels.CustomNil:
		return nil
	case int, int8, int16, int32, uint, uint8, uint16, uint32, uint64, float32:
		// Numbers as database/sql hands them over: int64 (or float64).
		return toDriverValue(x)
	case map[string]interface{}:
		out := make(map[string]interface{}, len(x))
		for k, e := range x {
			out[k] = naturalValue(e)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(x))
		for i, e := range x {
			out[i] = naturalValue(e)
		}
		return out
	}
	return v
}

var (
	jsonUnmarshalerType = reflect.TypeOf((*json.Unmarshaler)(nil)).Elem()
	interfaceType       = reflect.TypeOf((*interface{})(nil)).Elem()
	driverTypesPkgPath  = reflect.TypeOf(TypesM.RecordID{}).PkgPath()
)

// assignResult stores the decoded SDK value v into dest, a non-nil pointer.
// It is the single conversion used for every destination:
//
//   - NULL / NONE (nil) sets the zero value (a nil pointer), and is handed to
//     an sql.Scanner as nil, as database/sql does;
//   - an sql.Scanner (custom types, sql.Null*, GORM serializers) gets a
//     database/sql driver value (see toDriverValue: time.Time for datetimes,
//     JSON bytes for objects and arrays);
//   - *interface{} gets naturalValue(v);
//   - other destinations take the value directly when its type converts
//     losslessly (numbers, strings, bools, time.Time), otherwise through
//     encoding/json (nested objects, arrays, the driver's own types, which all
//     implement json.Unmarshaler).
func assignResult(dest interface{}, v interface{}) error {
	dv := reflect.ValueOf(dest)
	if dv.Kind() != reflect.Pointer || dv.IsNil() {
		return fmt.Errorf("destination %T is not a non-nil pointer", dest)
	}
	if _, isNil := v.(*sdkModels.CustomNil); isNil {
		v = nil
	} else if _, isNil := v.(sdkModels.CustomNil); isNil {
		v = nil
	}
	target := dv.Elem()
	t := target.Type()

	if t == interfaceType {
		if v == nil {
			target.Set(reflect.Zero(t))
		} else {
			target.Set(reflect.ValueOf(naturalValue(v)))
		}
		return nil
	}

	isJSON := dv.Type().Implements(jsonUnmarshalerType)
	if sc, ok := dest.(stdsql.Scanner); ok {
		if v == nil && isJSON {
			target.Set(reflect.Zero(t))
			return nil
		}
		// The driver's own types (package types) scan the SDK value itself,
		// losslessly (a uuid record key stays a uuid, a datetime beyond year
		// 9999 stays exact); every other Scanner gets a database/sql driver
		// value, as from any SQL driver.
		sv := v
		if t.PkgPath() != driverTypesPkgPath {
			sv = toDriverValue(v)
		}
		err := sc.Scan(sv)
		if err == nil || !isJSON {
			return err
		}
		// Also a json.Unmarshaler: let encoding/json try (below).
		target.Set(reflect.Zero(t))
	}

	if v == nil {
		target.Set(reflect.Zero(t))
		return nil
	}

	if t.Kind() == reflect.Pointer {
		// **T (GORM's scan destination for a field of type *T or T): allocate.
		elem := reflect.New(t.Elem())
		if err := assignResult(elem.Interface(), v); err != nil {
			return err
		}
		target.Set(elem)
		return nil
	}

	if t == timeType || (t.Kind() != reflect.Interface && !isJSON) {
		if setDirect(target, v) {
			return nil
		}
	}

	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, dest); err != nil {
		if s, ok := v.(string); ok && t.Kind() != reflect.String {
			// A string column read into a non-string field (e.g. a number
			// stored as text): let encoding/json parse its content.
			if json.Unmarshal([]byte(s), dest) == nil {
				return nil
			}
		}
		return err
	}
	return nil
}

// setDirect assigns a scalar value to target when the conversion is exact.
func setDirect(target reflect.Value, v interface{}) bool {
	nv := toDriverValue(v)
	if _, composite := nv.([]byte); composite {
		if _, raw := v.([]byte); !raw {
			return false // an object/array encoded as JSON: not a scalar
		}
	}
	t := target.Type()
	if s, ok := nv.(string); ok && (t == timeType || (t.Kind() == reflect.Struct && t.ConvertibleTo(timeType))) {
		if tm, err := time.Parse(time.RFC3339Nano, s); err == nil {
			target.Set(reflect.ValueOf(tm).Convert(t))
			return true
		}
		return false
	}
	rv := reflect.ValueOf(nv)
	if !rv.IsValid() {
		return false
	}
	switch {
	case rv.Type().AssignableTo(t):
		target.Set(rv)
		return true
	case isNumberKind(rv.Kind()) && isNumberKind(t.Kind()):
		return setNumber(target, rv)
	case rv.Kind() == reflect.String && t.Kind() == reflect.String,
		rv.Kind() == reflect.Bool && t.Kind() == reflect.Bool,
		rv.Type() == timeType && t.Kind() == reflect.Struct && timeType.ConvertibleTo(t):
		target.Set(rv.Convert(t))
		return true
	case rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() == reflect.Uint8 && t.Kind() == reflect.String:
		target.SetString(string(rv.Bytes()))
		return true
	case rv.Kind() == reflect.Slice && rv.Type().Elem().Kind() == reflect.Uint8 &&
		t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8:
		target.SetBytes(append([]byte(nil), rv.Bytes()...))
		return true
	}
	return false
}

func isNumberKind(k reflect.Kind) bool {
	return (k >= reflect.Int && k <= reflect.Uint64) || k == reflect.Float32 || k == reflect.Float64
}

// setNumber converts a number to target's numeric type when it fits exactly.
func setNumber(target reflect.Value, rv reflect.Value) bool {
	switch target.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		var i int64
		switch {
		case rv.CanInt():
			i = rv.Int()
		case rv.CanUint():
			u := rv.Uint()
			if u > 1<<63-1 {
				return false
			}
			i = int64(u)
		default:
			f := rv.Float()
			if f != float64(int64(f)) {
				return false
			}
			i = int64(f)
		}
		if target.OverflowInt(i) {
			return false
		}
		target.SetInt(i)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		var u uint64
		switch {
		case rv.CanInt():
			if rv.Int() < 0 {
				return false
			}
			u = uint64(rv.Int())
		case rv.CanUint():
			u = rv.Uint()
		default:
			f := rv.Float()
			if f < 0 || f != float64(uint64(f)) {
				return false
			}
			u = uint64(f)
		}
		if target.OverflowUint(u) {
			return false
		}
		target.SetUint(u)
	case reflect.Float32, reflect.Float64:
		var f float64
		switch {
		case rv.CanInt():
			f = float64(rv.Int())
		case rv.CanUint():
			f = float64(rv.Uint())
		default:
			f = rv.Float()
		}
		target.SetFloat(f)
	default:
		return false
	}
	return true
}

// gormScannable reports whether gorm.Scan can decode into dest (the shapes a
// SQL driver's rows go to); other destinations keep the JSON decoding.
func gormScannable(db *gorm.DB, dest interface{}) bool {
	switch dest.(type) {
	case map[string]interface{}, *map[string]interface{}, *[]map[string]interface{}:
		return true
	}
	rv := reflect.ValueOf(dest)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return false
	}
	t := rv.Type().Elem()
	if t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if isPluckElem(t) {
		return true
	}
	if t.Kind() != reflect.Struct {
		return false
	}
	if t == timeType || reflect.PointerTo(t).Implements(scannerType) {
		return true
	}
	return db.Statement.Schema != nil && destSchema(db, t) != nil
}

// selectAllColumns returns the columns a SQL `SELECT *` (or an UPDATE, which
// returns whole records) would list for the statement's model: its readable,
// migrated fields. SurrealDB omits NONE fields from records, so without them a
// previously set field would not be reset to its zero value.
func selectAllColumns(db *gorm.DB, sql string) []string {
	sch := db.Statement.Schema
	if sch == nil {
		return nil
	}
	upper := strings.ToUpper(strings.TrimSpace(sql))
	if !strings.HasPrefix(upper, "SELECT * ") && !(strings.HasPrefix(upper, "UPDATE ") && !strings.Contains(upper, " RETURN ")) {
		return nil
	}
	cols := make([]string, 0, len(sch.DBNames))
	for _, f := range sch.Fields {
		if f.DBName != "" && f.Readable && !f.IgnoreMigration && f.DataType != "" {
			cols = append(cols, f.DBName)
		}
	}
	return cols
}

// scanResult decodes a statement's result into db.Statement.Dest through
// gorm.Scan. It reports false when the destination is not one gorm.Scan
// handles.
func scanResult(db *gorm.DB, result interface{}, sql string, isUpdate bool) bool {
	dest := db.Statement.Dest
	if !gormScannable(db, dest) {
		return false
	}
	if isUpdate {
		// An UPDATE writes the stored records back into the model being
		// updated, never into an update map.
		switch dest.(type) {
		case map[string]interface{}, *map[string]interface{}, *[]map[string]interface{}:
			return true
		}
	}
	// gorm.Scan decodes into Statement.ReflectValue: point it at Dest, the way
	// gorm.Statement derives it (Dest may differ from the model, e.g. Scan).
	origRV := db.Statement.ReflectValue
	rv := reflect.ValueOf(dest)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() && rv.CanAddr() {
			rv.Set(reflect.New(rv.Type().Elem()))
		}
		rv = rv.Elem()
	}
	db.Statement.ReflectValue = rv
	defer func() { db.Statement.ReflectValue = origRV }()

	var mode gorm.ScanMode
	if isUpdate {
		mode = gorm.ScanUpdate
	}
	rows := newResultRows(result, selectAllColumns(db, sql))
	affected := db.RowsAffected
	gorm.Scan(rows, db, mode)
	db.RowsAffected = affected
	assignRelationColumns(db, rows.rows)
	return true
}

// assignRelationColumns sets the fields that are not columns — relationships
// and other non-column struct fields — from the result documents: FETCH and
// graph-traversal projections (`->edge->table AS products`) return the related
// records nested under the field's column-style name. gorm.Scan only maps
// columns, so these are decoded here, through encoding/json.
func assignRelationColumns(db *gorm.DB, rows []interface{}) {
	rv := db.Statement.ReflectValue
	et := rv.Type()
	isList := et.Kind() == reflect.Slice || et.Kind() == reflect.Array
	if isList {
		et = et.Elem()
	}
	for et.Kind() == reflect.Pointer {
		et = et.Elem()
	}
	if et.Kind() != reflect.Struct || len(rows) == 0 {
		return
	}
	sch := destSchema(db, et)
	if sch == nil {
		return
	}
	type relField struct {
		field *schema.Field
		keys  []string
	}
	var fields []relField
	for _, f := range sch.Fields {
		if f.DBName != "" || f.Name == "" || !f.Readable || f.StructField.Anonymous {
			continue
		}
		fields = append(fields, relField{f, []string{db.NamingStrategy.ColumnName("", f.Name), f.Name, strings.ToLower(f.Name)}})
	}
	if len(fields) == 0 {
		return
	}
	ctx := db.Statement.Context
	for i, row := range rows {
		m, ok := row.(map[string]interface{})
		if !ok {
			continue
		}
		var elem reflect.Value
		if isList {
			if i >= rv.Len() {
				break
			}
			elem = rv.Index(i)
		} else {
			if i > 0 {
				break
			}
			elem = rv
		}
		for elem.Kind() == reflect.Pointer && !elem.IsNil() {
			elem = elem.Elem()
		}
		if elem.Kind() != reflect.Struct || !elem.CanAddr() {
			continue
		}
		for _, rf := range fields {
			for _, k := range rf.keys {
				v, ok := m[k]
				if !ok || v == nil {
					continue
				}
				fv := rf.field.ReflectValueOf(ctx, elem)
				if fv.CanAddr() {
					b, err := json.Marshal(v)
					if err != nil {
						db.AddError(fmt.Errorf("surrealdb: decode %s: %w", rf.field.Name, err))
						break
					}
					// An unfetched link (a bare record id) does not decode
					// into the related struct; the field is left as is.
					_ = json.Unmarshal(b, fv.Addr().Interface())
				}
				break
			}
		}
	}
}

var _ gorm.Rows = (*resultRows)(nil)
