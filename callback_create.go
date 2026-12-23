package surrealdb

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/surrealdb/surrealdb.go/v2"
	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"

	localModels "github.com/dailaim/surrealdb-gorm/v2/models"
	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

func createCallback(db *gorm.DB) {
	if db.Error != nil {
		return
	}
	if db.DryRun {
		buildDryRunCreate(db)
		return
	}

	dialector := db.Dialector.(*Dialector)
	if dialector.Conn == nil {
		db.AddError(errors.New("surrealdb connection not initialized"))
		return
	}

	// GORM's processor logs Statement.SQL once the create callbacks are done
	// (db.Debug(), slow-query and error logging), as for every statement.
	// Creates mostly go through SDK calls (create/insert/relate RPCs), so leave
	// the equivalent SurrealQL there, with its values inlined (createLog).
	defer reportResult(db)
	db.Statement.Settings.Delete(createLogKey)
	defer func() {
		text := fmt.Sprintf("CREATE %s", quoteIdent(db.Statement.Table))
		if v, ok := db.Statement.Settings.LoadAndDelete(createLogKey); ok {
			text = v.(string)
		}
		setLoggedSQL(db.Statement, text, nil)
	}()

	if db.Statement.Schema != nil {
		if !db.Statement.Unscoped {
			for _, c := range db.Statement.Schema.CreateClauses {
				db.Statement.AddClause(c)
			}
		}
	}

	reflectValue := db.Statement.ReflectValue

	// Detect Edge models (embed models.Edge[T,U]) and route through InsertRelation
	destVal := reflectValue
	if destVal.Kind() == reflect.Pointer {
		destVal = destVal.Elem()
	}

	// Path A: struct explicitly implements EdgeRelation (e.g. manual db.Create(&Wishlist{...}))
	if destVal.IsValid() && destVal.Kind() == reflect.Struct && destVal.CanAddr() {
		if edge, ok := destVal.Addr().Interface().(localModels.EdgeRelation); ok {
			inID := edge.EdgeIn()
			outID := edge.EdgeOut()
			if inID == nil || outID == nil {
				db.AddError(errors.New("edge model must have both In and Out IDs set"))
				return
			}

			extraData := make(map[string]interface{})
			hasTimestamps := false
			if db.Statement.Schema != nil {
				hasTimestamps = db.Statement.Schema.LookUpField("CreatedAt") != nil
				skipFields := map[string]bool{"id": true, "in": true, "out": true,
					"created_at": true, "updated_at": true, "deleted_at": true}
				for _, field := range db.Statement.Schema.Fields {
					if field.DBName == "" || skipFields[field.DBName] {
						continue
					}
					if field.StructField.Anonymous {
						continue
					}
					val, isZero := field.ValueOf(db.Statement.Context, reflectValue)
					if !isZero {
						extraData[field.DBName] = val
					}
				}
			}

			// If timestamps are present, use native RELATE with time::now() instead
			// of InsertRelation which ignores extra fields like created_at.
			if hasTimestamps {
				params := make(map[string]interface{})
				setParts := []string{"created_at = time::now()", "updated_at = time::now()"}
				i := 0
				for k, v := range extraData {
					paramKey := fmt.Sprintf("p%d", i)
					params[paramKey] = TypesM.ToSDKValue(v)
					setParts = append(setParts, fmt.Sprintf("%s = $%s", k, paramKey))
					i++
				}
				sql := fmt.Sprintf("RELATE %s -> %s -> %s SET %s",
					inID.String(), db.Statement.Table, outID.String(),
					strings.Join(setParts, ", "))
				setCreateLog(db.Statement, inlineParams(sql, params, false))
				var results *[]surrealdb.QueryResult[interface{}]
				var err error
				if txConn, ok := db.Statement.ConnPool.(*surrealTx); ok {
					results, err = surrealdb.Query[interface{}](db.Statement.Context, txConn.SDKTx(), sql, params)
				} else {
					results, err = surrealdb.Query[interface{}](db.Statement.Context, dialector.Conn, sql, params)
				}
				if err != nil {
					db.AddError(err)
					return
				}
				if len(*results) > 0 && (*results)[0].Status != "OK" {
					db.AddError(fmt.Errorf("relate error: %v", (*results)[0]))
					return
				}
				// Write the created edge (id, in, out, timestamps) back into dest
				// so callers see the populated ID after db.Create(&edge).
				if len(*results) > 0 && (*results)[0].Result != nil {
					val := reflect.ValueOf((*results)[0].Result)
					for val.Kind() == reflect.Pointer || val.Kind() == reflect.Interface {
						if val.IsNil() {
							break
						}
						val = val.Elem()
					}
					var single interface{}
					if val.IsValid() && (val.Kind() == reflect.Slice || val.Kind() == reflect.Array) {
						if val.Len() > 0 {
							single = val.Index(0).Interface()
						}
					} else if val.IsValid() {
						single = val.Interface()
					}
					if single != nil {
						if b, err := json.Marshal(single); err == nil {
							_ = json.Unmarshal(b, db.Statement.Dest)
						}
					}
				}
				db.RowsAffected = 1
				return
			}

			rel := &surrealdb.Relationship{
				In:       inID.RecordID,
				Out:      outID.RecordID,
				Relation: sdkModels.Table(db.Statement.Table),
				Data:     extraData,
			}
			setCreateLog(db.Statement, relationLog(rel))
			var result *interface{}
			var err error
			if txConn, ok := db.Statement.ConnPool.(*surrealTx); ok {
				result, err = surrealdb.InsertRelation[interface{}](db.Statement.Context, txConn.SDKTx(), rel)
			} else {
				result, err = surrealdb.InsertRelation[interface{}](db.Statement.Context, dialector.Conn, rel)
			}
			if err != nil {
				db.AddError(err)
				return
			}
			if result != nil {
				val := reflect.ValueOf(result)
				if val.Kind() == reflect.Pointer {
					val = val.Elem()
				}
				if val.Kind() == reflect.Interface {
					val = val.Elem()
				}
				var single interface{}
				if val.Kind() == reflect.Slice && val.Len() > 0 {
					single = val.Index(0).Interface()
				} else if val.IsValid() {
					single = val.Interface()
				}
				if single != nil {
					b, err := json.Marshal(single)
					if err == nil {
						_ = json.Unmarshal(b, db.Statement.Dest)
					}
				}
			}
			return
		}
	}

	// Path B: GORM auto-generated join table struct (Association.Append for many2many edges).
	if registeredName, isEdge := dialector.FindEdgeTable(db.Statement.Table); isEdge && db.Statement.Schema != nil && destVal.Kind() == reflect.Struct {
		var fkVals []*sdkModels.RecordID
		for _, field := range db.Statement.Schema.Fields {
			if field.DBName == "" || field.DBName == "id" {
				continue
			}
			val, isZero := field.ValueOf(db.Statement.Context, reflectValue)
			if isZero {
				continue
			}
			if rid := extractRecordID(val); rid != nil {
				fkVals = append(fkVals, rid)
				if len(fkVals) == 2 {
					break
				}
			}
		}
		if len(fkVals) == 2 {
			// Collect extra (non-FK, non-timestamp) fields from the struct.
			skipDBNames := map[string]bool{
				"id": true, "in": true, "out": true,
				"created_at": true, "updated_at": true, "deleted_at": true,
			}
			extraData := make(map[string]interface{})
			for _, field := range db.Statement.Schema.Fields {
				if field.DBName == "" || skipDBNames[field.DBName] {
					continue
				}
				v, isZero := field.ValueOf(db.Statement.Context, reflectValue)
				if isZero {
					continue
				}
				if extractRecordID(v) != nil {
					continue // skip FK references
				}
				extraData[field.DBName] = TypesM.ToSDKValue(v)
			}

			hasTimestamps := db.Statement.Schema.LookUpField("CreatedAt") != nil

			params := make(map[string]interface{})
			var setParts []string
			if hasTimestamps {
				setParts = append(setParts, "created_at = time::now()", "updated_at = time::now()")
			}
			i := 0
			for k, v := range extraData {
				paramKey := fmt.Sprintf("p%d", i)
				params[paramKey] = v
				setParts = append(setParts, fmt.Sprintf("%s = $%s", k, paramKey))
				i++
			}

			if len(setParts) > 0 {
				sql := fmt.Sprintf("RELATE %s -> %s -> %s SET %s",
					fkVals[0].String(), registeredName, fkVals[1].String(),
					strings.Join(setParts, ", "))
				setCreateLog(db.Statement, inlineParams(sql, params, false))
				var results *[]surrealdb.QueryResult[interface{}]
				var err error
				if txConn, ok := db.Statement.ConnPool.(*surrealTx); ok {
					results, err = surrealdb.Query[interface{}](db.Statement.Context, txConn.SDKTx(), sql, params)
				} else {
					results, err = surrealdb.Query[interface{}](db.Statement.Context, dialector.Conn, sql, params)
				}
				if err != nil {
					db.AddError(err)
					return
				}
				if len(*results) > 0 && (*results)[0].Status != "OK" {
					db.AddError(fmt.Errorf("relate error: %v", (*results)[0]))
					return
				}
			} else {
				rel := &surrealdb.Relationship{
					In:       *fkVals[0],
					Out:      *fkVals[1],
					Relation: sdkModels.Table(registeredName),
				}
				setCreateLog(db.Statement, relationLog(rel))
				var err error
				if txConn, ok := db.Statement.ConnPool.(*surrealTx); ok {
					_, err = surrealdb.InsertRelation[interface{}](db.Statement.Context, txConn.SDKTx(), rel)
				} else {
					_, err = surrealdb.InsertRelation[interface{}](db.Statement.Context, dialector.Conn, rel)
				}
				if err != nil {
					db.AddError(err)
					return
				}
			}
			db.RowsAffected = 1
			return
		}
	}

	createRecords(db, dialector)
}

// createRecords is the generic (non-edge) create path. It lets GORM's own
// callbacks.ConvertToCreateValues decide the columns and values, so Create
// follows GORM semantics: Select/Omit, NowFunc for autoCreateTime and
// autoUpdateTime, `default:` tag values, zero values written, maps and slices
// of maps as values, ErrEmptySlice / ErrInvalidData. A row whose primary key
// is set is stored at the record id it maps to (record_key.go). The rows are
// then sent with CREATE (one record), INSERT (several records) or, for keyed
// slices and ON CONFLICT, the SurrealQL INSERT built by insertSQL (upsert.go).
func createRecords(db *gorm.DB, d *Dialector) {
	stmt := db.Statement
	isMap := false
	switch stmt.Dest.(type) {
	case map[string]interface{}, *map[string]interface{}, []map[string]interface{}, *[]map[string]interface{}:
		isMap = true
	}
	if !isMap && stmt.Schema == nil {
		db.AddError(gorm.ErrInvalidValue)
		return
	}

	values := callbacks.ConvertToCreateValues(stmt)
	if db.Error != nil {
		return
	}

	var pkField *schema.Field
	if stmt.Schema != nil {
		pkField = stmt.Schema.PrioritizedPrimaryField
		if pkField == nil {
			pkField = stmt.Schema.LookUpField("id")
		}
	}

	rows := make([]map[string]interface{}, 0, len(values.Values))
	for _, vals := range values.Values {
		row := make(map[string]interface{}, len(values.Columns))
		for j, col := range values.Columns {
			if j >= len(vals) {
				break
			}
			v := vals[j]
			if _, isExpr := v.(clause.Expression); isExpr {
				continue // e.g. DEFAULT for a defaulted column: leave it to the schema
			}
			var field *schema.Field
			if stmt.Schema != nil {
				field = stmt.Schema.LookUpField(col.Name)
			}
			if !isMap && field != nil && skipZeroCreateValue(field, field == pkField, v) {
				continue
			}
			sv, ok, err := createValue(v)
			if err != nil {
				db.AddError(fmt.Errorf("surrealdb create: value of %s: %w", col.Name, err))
				return
			}
			if ok {
				if field != nil && field.IndirectFieldType.Kind() == reflect.String {
					// An integer for a string field (a polymorphic owner id
					// set from a map / clause.Set): store the field's type.
					if s, isInt := integerAsString(sv); isInt {
						sv = s
					}
				}
				row[col.Name] = sv
			}
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		// A map with no (selected) keys still creates one empty record.
		rows = append(rows, map[string]interface{}{})
	}
	if isMap && stmt.Schema != nil {
		// A map leaves out every column it does not name; fill in the model's
		// `default:` tag values for those, as a struct create does.
		selectColumns, restricted := stmt.SelectAndOmitColumns(true, false)
		for _, field := range stmt.Schema.Fields {
			if field.DBName == "" || field.DefaultValueInterface == nil {
				continue
			}
			if v, ok := selectColumns[field.DBName]; !((ok && v) || (!ok && !restricted)) {
				continue
			}
			sv, ok, err := createValue(field.DefaultValueInterface)
			if err != nil || !ok {
				continue
			}
			for _, row := range rows {
				if _, set := row[field.DBName]; !set {
					row[field.DBName] = sv
				}
			}
		}
	}

	pkName := "id"
	if pkField != nil && pkField.DBName != "" {
		pkName = pkField.DBName
	}

	multi := stmt.ReflectValue.Kind() == reflect.Slice || stmt.ReflectValue.Kind() == reflect.Array

	// The struct value behind each row (none for maps).
	var elems []reflect.Value
	if !isMap {
		if multi {
			for i := 0; i < stmt.ReflectValue.Len() && i < len(rows); i++ {
				elems = append(elems, stmt.ReflectValue.Index(i))
			}
		} else {
			elems = []reflect.Value{stmt.ReflectValue}
		}
	}

	// Record ids known up front (record_key.go): a RecordID primary key is
	// the record id itself, any other non-zero primary key maps to table:key
	// (its column is still written as a field). Rows without one get a
	// server-generated id.
	recordIDPK := stmt.Schema == nil || hasRecordIDPrimaryKey(stmt.Schema)
	// An integer auto-increment primary key (gorm.Model): rows without an id
	// get one from the table's sequence (autoincrement.go).
	autoInc := autoIncrementField(stmt.Schema)
	// seqKey is the column that gets the sequence's integer: the model's
	// auto-increment key, or `id` for a map created into a table known to be
	// integer-keyed (Table("users").Create(map)), as an SQL table would.
	seqKey := ""
	if autoInc != nil {
		seqKey = autoInc.DBName
	} else if isMap && stmt.Schema == nil && d.tableKeyKind(stmt.Table) == keyInteger {
		seqKey = "id"
	}
	ids := make([]*sdkModels.RecordID, len(rows))
	need := make([]bool, len(rows))
	keyed, allocate := false, false
	for i, row := range rows {
		var id *sdkModels.RecordID
		if i < len(elems) {
			id = primaryKeyRecordID(stmt.Context, stmt.Schema, stmt.Table, elems[i])
		}
		if id == nil {
			id = recordIDOf(row[pkName])
		}
		if id == nil && isMap && !recordIDPK && len(stmt.Schema.PrimaryFields) == 1 {
			// A map value names a plain primary key (integer, string): the
			// record goes to table:key, as for a struct.
			pk := stmt.Schema.PrimaryFields[0]
			if v, ok := row[pk.DBName]; ok && v != nil && !reflect.ValueOf(v).IsZero() {
				if k := recordKeyValue(v); k != nil {
					id = &sdkModels.RecordID{Table: stmt.Table, ID: k}
				}
			}
		}
		if id == nil {
			if seqKey != "" {
				need[i], allocate = true, true
				delete(row, seqKey)
				delete(row, "id")
			}
			continue
		}
		ids[i], keyed = id, true
		if recordIDPK {
			delete(row, pkName)
		}
		delete(row, "id")
	}

	onConflict, hasConflict := createOnConflict(stmt)

	var records []interface{}
	switch {
	case allocate:
		for i, id := range ids {
			if id != nil {
				rows[i]["id"] = id
			}
		}
		recs, newIDs, err := insertWithSequence(db, d, stmt.Table, seqKey, rows, need, onConflict, hasConflict, stmt.Schema)
		if err != nil {
			db.AddError(err)
			return
		}
		records = recs
		db.RowsAffected = int64(len(records))
		mapDests := createMapDests(stmt.Dest)
		for i := range rows {
			if !need[i] {
				continue
			}
			ids[i] = &sdkModels.RecordID{Table: stmt.Table, ID: newIDs[i]}
			if autoInc == nil || !autoInc.Readable {
				continue // `gorm:"->:false"`: the id is not read back
			}
			if i < len(elems) {
				if err := autoInc.Set(stmt.Context, elems[i], newIDs[i]); err != nil {
					db.AddError(err)
					return
				}
				if len(stmt.Schema.PrimaryFields) > 1 { // table:[id, …]
					if rid := primaryKeyRecordID(stmt.Context, stmt.Schema, stmt.Table, elems[i]); rid != nil {
						ids[i] = rid
					}
				}
			} else if i < len(mapDests) {
				mapDests[i][autoInc.DBName] = newIDs[i]
			}
		}
	case hasConflict || (multi && keyed):
		for i, id := range ids {
			if id != nil {
				rows[i]["id"] = id
			}
		}
		params := map[string]interface{}{"data": rows}
		query, err := insertSQL(stmt.Schema, stmt.Table, onConflict, hasConflict, params)
		if err != nil {
			db.AddError(err)
			return
		}
		setCreateLog(stmt, inlineParams(query, params, false))
		res, err := execTxQuery(db, d, query, params)
		if err != nil {
			db.AddError(err)
			return
		}
		if res != nil && len(*res) > 0 {
			r := (*res)[0]
			if r.Status != "OK" {
				db.AddError(newStatusError("insert", query, r.Status, r.Result))
				return
			}
			records = asRecordList(r.Result)
		}
		db.RowsAffected = int64(len(records))
	case multi:
		var created *[]interface{}
		var err error
		table := sdkModels.Table(stmt.Table)
		setCreateLog(stmt, "INSERT INTO "+quoteIdent(stmt.Table)+" "+surrealLiteral(rows))
		if txConn, ok := txFromStatement(db); ok {
			created, err = surrealdb.Insert[interface{}](stmt.Context, txConn.SDKTx(), table, rows)
		} else {
			created, err = surrealdb.Insert[interface{}](stmt.Context, d.Conn, table, rows)
		}
		if err != nil {
			db.AddError(wrapError("insert", "", err))
			return
		}
		if created != nil {
			records = *created
		}
		db.RowsAffected = int64(len(rows))
	default:
		row := rows[0]
		var created *interface{}
		var err error
		target := quoteIdent(stmt.Table)
		if rid := ids[0]; rid != nil {
			target = surrealLiteral(rid)
		}
		setCreateLog(stmt, "CREATE "+target+" CONTENT "+surrealLiteral(row))
		if rid := ids[0]; rid != nil {
			// A known record id: CREATE that exact record (fails if it exists,
			// like an INSERT with a duplicate primary key).
			if txConn, ok := txFromStatement(db); ok {
				created, err = surrealdb.Create[interface{}](stmt.Context, txConn.SDKTx(), *rid, row)
			} else {
				created, err = surrealdb.Create[interface{}](stmt.Context, d.Conn, *rid, row)
			}
		} else {
			table := sdkModels.Table(stmt.Table)
			if txConn, ok := txFromStatement(db); ok {
				created, err = surrealdb.Create[interface{}](stmt.Context, txConn.SDKTx(), table, row)
			} else {
				created, err = surrealdb.Create[interface{}](stmt.Context, d.Conn, table, row)
			}
		}
		if err != nil {
			db.AddError(wrapError("create", "", err))
			return
		}
		if created != nil {
			records = asRecordList(*created)
		}
		db.RowsAffected = 1
	}

	// Write server-assigned values (id, schema defaults, computed fields, values
	// kept on conflict) back into the struct(s). Map values are left untouched.
	// Records are matched by record id, or by position when every row came
	// back (INSERT IGNORE returns only the rows it inserted).
	if isMap || stmt.Schema == nil {
		return
	}
	conflictUpdate := hasConflict && !onConflict.DoNothing
	byID := make(map[string]interface{}, len(records))
	for _, r := range records {
		if m, ok := r.(map[string]interface{}); ok {
			if rid := extractRecordID(m["id"]); rid != nil {
				byID[rid.String()] = r
			}
		}
	}
	aligned := len(records) == len(rows)
	for i, e := range elems {
		var rec interface{}
		if ids[i] != nil {
			rec = byID[ids[i].String()]
		}
		if rec == nil && aligned {
			rec = records[i]
		}
		if rec != nil {
			// A mapped primary key is already in the value; the stored `id`
			// is the record id, not the key.
			writeBackRecord(stmt, e, rec, ids[i] != nil && !recordIDPK, conflictUpdate)
		}
	}
}

// skipZeroCreateValue reports whether a field value is left out of a create.
// GORM writes zero values, and so does the driver for scalar fields (0, "",
// false, and the zero types.Duration and types.Decimal, stored as 0s and 0dec).
// A zero primary key and zero values of non-scalar fields (structs such as
// time.Time or types.RecordID, nil pointers, slices and maps) are left unset
// (NONE) instead, so `option<...>` and record fields stay valid. A zero value
// of a field with a `default:` tag is left out too, so the default applies.
func skipZeroCreateValue(field *schema.Field, isPK bool, v interface{}) bool {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return true
	}
	if !rv.IsZero() {
		return false
	}
	if isPK || field.FieldType.Kind() == reflect.Pointer {
		return true
	}
	if isScalarStructType(field.FieldType) {
		return field.HasDefaultValue
	}
	switch field.FieldType.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return false
	}
	return true
}

var (
	durationType = reflect.TypeOf(TypesM.Duration{})
	decimalType  = reflect.TypeOf(TypesM.Decimal{})
)

// isScalarStructType reports whether t is a driver type that is a struct in Go
// but a scalar in SurrealDB, whose zero value is a real value (0s, 0dec)
// rather than "unset".
func isScalarStructType(t reflect.Type) bool {
	return t == durationType || t == decimalType
}

// createValue converts one value for the SDK. ok is false when the value must
// be left out of the record (nil, NONE or a driver.Valuer returning nil).
func createValue(v interface{}) (out interface{}, ok bool, err error) {
	if dv, isValuer, verr := TypesM.ResolveValuer(v); isValuer {
		if verr != nil {
			return nil, false, verr
		}
		v = dv
	}
	out = TypesM.ToSDKValue(v)
	if out == nil {
		return nil, false, nil
	}
	if _, isNone := out.(*sdkModels.CustomNil); isNone {
		return nil, false, nil
	}
	rv := reflect.ValueOf(out)
	switch rv.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface:
		if rv.IsNil() {
			return nil, false, nil
		}
	}
	return out, true, nil
}

// recordIDOf returns the record id held by a converted primary-key value, if
// it is one (types.RecordID and the SDK RecordID both end up as SDK ids).
func recordIDOf(v interface{}) *sdkModels.RecordID {
	switch id := v.(type) {
	case *sdkModels.RecordID:
		if id != nil && id.Table != "" {
			return id
		}
	case sdkModels.RecordID:
		if id.Table != "" {
			return &id
		}
	}
	return nil
}

// asRecordList normalizes an SDK result (one record or a list) to a list.
func asRecordList(v interface{}) []interface{} {
	val := reflect.ValueOf(v)
	for val.IsValid() && (val.Kind() == reflect.Pointer || val.Kind() == reflect.Interface) {
		if val.IsNil() {
			return nil
		}
		val = val.Elem()
	}
	if !val.IsValid() {
		return nil
	}
	if val.Kind() == reflect.Slice || val.Kind() == reflect.Array {
		out := make([]interface{}, val.Len())
		for i := range out {
			out[i] = val.Index(i).Interface()
		}
		return out
	}
	return []interface{}{val.Interface()}
}

// writeBackRecord copies the fields of a created record into the struct rv,
// field by field through the schema, so embedded structs (with or without a
// prefix, by value or by pointer) are handled. Serializer fields keep their Go
// value: what is stored is their serialized form. With skipKey, the primary
// key fields and the `id` field are left as they are; with onlyZero, only
// fields that are still zero in rv are set (an upsert that updated an
// existing record keeps the values the caller sent, as with GORM on SQL).
func writeBackRecord(stmt *gorm.Statement, rv reflect.Value, record interface{}, skipKey, onlyZero bool) {
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct || !rv.CanAddr() || record == nil {
		return
	}
	m, ok := record.(map[string]interface{})
	if !ok {
		b, err := json.Marshal(record)
		if err != nil {
			return
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return
		}
	}
	for _, field := range stmt.Schema.Fields {
		if field.DBName == "" || field.Serializer != nil || !field.Readable {
			continue
		}
		if skipKey && (field.PrimaryKey || field.DBName == "id") {
			continue
		}
		raw, ok := m[field.DBName]
		if !ok || isNilValue(raw) {
			continue
		}
		fv := field.ReflectValueOf(stmt.Context, rv)
		if !fv.CanAddr() {
			continue
		}
		if onlyZero && !fv.IsZero() {
			continue // the caller's value stays (GORM returns only db-generated values)
		}
		// Decoded like a query result (sql.Scanner fields get the stored
		// driver value), into a fresh value: a Scanner may append.
		nv := reflect.New(fv.Type())
		if assignResult(nv.Interface(), raw) == nil {
			fv.Set(nv.Elem())
		}
	}
}
