package surrealdb

import (
	"context"
	stdsql "database/sql"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/surrealdb/surrealdb.go/v2"
	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// txFromStatement returns the interactive transaction bound to the current GORM
// statement, if one is open. It is nil-safe: a nil Statement yields (nil, false).
func txFromStatement(db *gorm.DB) (*surrealTx, bool) {
	if db == nil || db.Statement == nil {
		return nil, false
	}
	txConn, ok := db.Statement.ConnPool.(*surrealTx)
	return txConn, ok
}

// execTxQuery runs a SurrealQL statement against the interactive transaction
// bound to the current GORM statement, if one is open, otherwise against the
// shared connection. Centralizing this here ensures every write path (edges,
// bulk inserts, soft-deletes) participates in db.Transaction(...) and gets
// read-your-own-writes, instead of silently escaping to the shared connection.
func execTxQuery(db *gorm.DB, d *Dialector, sql string, params map[string]interface{}) (*[]surrealdb.QueryResult[interface{}], error) {
	res, err := runStatement(db, d, sql, params)
	return res, wrapError("query", sql, err)
}

var (
	timeType    = reflect.TypeOf(time.Time{})
	scannerType = reflect.TypeOf((*stdsql.Scanner)(nil)).Elem()
)

// isPluckElem reports whether a Pluck/Scan destination slice holds single
// values (string, number, bool, time.Time, pointers to those, or an
// sql.Scanner such as sql.NullTime) rather than rows.
func isPluckElem(t reflect.Type) bool {
	if reflect.PointerTo(t).Implements(scannerType) {
		return true
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	k := t.Kind()
	return k == reflect.String || k == reflect.Bool ||
		(k >= reflect.Int && k <= reflect.Float64) || t == timeType
}

// pluckValue converts one result value into an element of type t.
func pluckValue(t reflect.Type, v interface{}) (reflect.Value, bool) {
	vb, err := json.Marshal(v)
	if err != nil {
		return reflect.Value{}, false
	}
	elem := reflect.New(t)
	_, isJSON := elem.Interface().(json.Unmarshaler)
	if sc, ok := elem.Interface().(stdsql.Scanner); ok && !isJSON {
		// A custom scanner type decodes the driver value itself.
		if dv, ok := asDriverValue(v); ok && sc.Scan(dv) == nil {
			return elem.Elem(), true
		}
		elem = reflect.New(t)
	}
	if err := json.Unmarshal(vb, elem.Interface()); err == nil {
		return elem.Elem(), true
	}
	if sc, ok := elem.Interface().(stdsql.Scanner); ok {
		// Scanners get database/sql driver values only, as with any SQL driver.
		var tv time.Time
		if json.Unmarshal(vb, &tv) == nil {
			v = tv
		}
		if dv, ok := asDriverValue(v); ok && sc.Scan(dv) == nil {
			return elem.Elem(), true
		}
	}
	return reflect.Value{}, false
}

// asDriverValue narrows v to a database/sql driver.Value type
// (nil, int64, float64, bool, []byte, string, time.Time).
func asDriverValue(v interface{}) (interface{}, bool) {
	switch x := v.(type) {
	case nil, int64, float64, bool, []byte, string, time.Time:
		return x, true
	case int:
		return int64(x), true
	case int32:
		return int64(x), true
	case uint64:
		return uintDriverValue(x), true
	case uint32:
		return int64(x), true
	case float32:
		return float64(x), true
	}
	return nil, false
}

// unwrapInterfaceDest handles a destination that is a pointer to an
// interface{} holding the real destination: Statement.Dest is replaced by a
// pointer to the held value for decoding, and the returned func puts the
// decoded value back into the interface and restores Statement.Dest. nil when
// there is nothing to unwrap.
func unwrapInterfaceDest(db *gorm.DB) func() {
	orig := db.Statement.Dest
	p := reflect.ValueOf(orig)
	if p.Kind() != reflect.Pointer || p.IsNil() || p.Elem().Kind() != reflect.Interface || p.Elem().IsNil() {
		return nil
	}
	inner := p.Elem().Elem()
	if inner.Kind() == reflect.Pointer {
		db.Statement.Dest = inner.Interface()
		return func() { db.Statement.Dest = orig }
	}
	np := reflect.New(inner.Type())
	np.Elem().Set(inner)
	db.Statement.Dest = np.Interface()
	return func() {
		p.Elem().Set(np.Elem())
		db.Statement.Dest = orig
	}
}

// scanIntoField decodes a JSON-decoded result value into an addressable field
// that implements sql.Scanner without implementing json.Unmarshaler
// (sql.NullInt64, sql.NullString, custom scanner types): it gets a
// database/sql driver value, as with any SQL driver. It reports whether it
// handled the field.
func scanIntoField(fieldVal reflect.Value, val interface{}) bool {
	ptr := fieldVal.Addr().Interface()
	sc, ok := ptr.(stdsql.Scanner)
	if !ok {
		return false
	}
	if _, isJSON := ptr.(json.Unmarshaler); isJSON {
		return false
	}
	dv := val
	if f, ok := val.(float64); ok && f == float64(int64(f)) {
		dv = int64(f) // JSON numbers decode as float64
	}
	if s, ok := val.(string); ok {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			dv = t
		}
	}
	if v, ok := asDriverValue(dv); ok {
		return sc.Scan(v) == nil
	}
	return false
}

// isNilValue reports whether v is nil or a nil pointer.
func isNilValue(v interface{}) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}

// destSchema returns the GORM schema of a destination struct type: the
// statement's schema when it is the model, otherwise the type parsed on its
// own (a smaller struct in Scan/Find). nil when t is not a model struct.
func destSchema(db *gorm.DB, t reflect.Type) *schema.Schema {
	if sch := db.Statement.Schema; sch != nil && sch.ModelType == t {
		return sch
	}
	if t == timeType || reflect.PointerTo(t).Implements(scannerType) {
		return nil
	}
	parsed := &gorm.Statement{DB: db}
	if err := parsed.Parse(reflect.New(t).Interface()); err != nil {
		return nil
	}
	return parsed.Schema
}

// assignSchemaFields sets the fields of the struct rv from one result row m
// (JSON-decoded), by GORM column name. Serializer fields are decoded through
// their serializer, as gorm.Scan does; the others through encoding/json.
func assignSchemaFields(ctx context.Context, sch *schema.Schema, rv reflect.Value, m map[string]interface{}) {
	for _, field := range sch.Fields {
		if field.DBName == "" {
			continue
		}
		val, ok := m[field.DBName]
		if !ok {
			continue
		}
		if field.Serializer != nil {
			pv := field.NewValuePool.Get()
			if sc, ok := pv.(stdsql.Scanner); ok && sc.Scan(val) == nil {
				_ = field.Set(ctx, rv, pv)
			}
			field.NewValuePool.Put(pv)
			continue
		}
		fieldVal := field.ReflectValueOf(ctx, rv)
		if !fieldVal.CanAddr() {
			continue
		}
		if val == nil {
			// NULL / NONE: the zero value, as a SQL driver scans NULL.
			fieldVal.Set(reflect.Zero(fieldVal.Type()))
			continue
		}
		if scanIntoField(fieldVal, val) {
			continue
		}
		if valBytes, err := json.Marshal(val); err == nil {
			_ = json.Unmarshal(valBytes, fieldVal.Addr().Interface())
		}
	}
}

func executeSQL(db *gorm.DB) {
	dialector := db.Dialector.(*Dialector)
	if !translateSQLDialect(db) { // aliases, CASE, COALESCE (dialect_rewrite.go)
		return
	}
	noteStatement(db)
	// `id` compared with plain integer keys → record ids (autoincrement.go).
	mapKeyComparisons(db)
	sql := db.Statement.SQL.String()
	var params map[string]interface{}

	// GORM's processor logs Statement.SQL with Dialector.Explain(SQL, Vars)
	// once every callback has run (db.Debug(), slow-query and error logging).
	// Leave the final SurrealQL there instead of tracing it here, so each
	// statement is logged exactly once, in GORM's order (preloads before the
	// statement that triggered them). `sql` and `params` are captured by
	// reference: every return path reports the fully-rewritten statement.
	defer reportResult(db)
	defer func() { setLoggedSQL(db.Statement, sql, params) }()

	// Map table name to canonical form
	actualTable := db.Statement.Table
	if actualTable != "" {
		if canonical, ok := dialector.FindEdgeTable(actualTable); ok {
			sql = strings.ReplaceAll(sql, fmt.Sprintf("`%s`", actualTable), fmt.Sprintf("`%s`", canonical))
			sql = strings.ReplaceAll(sql, fmt.Sprintf("FROM %s", actualTable), fmt.Sprintf("FROM `%s`", canonical))
			actualTable = canonical
		}
	}

	// Replace <> with !=
	sql = strings.ReplaceAll(sql, "<>", "!=")

	// SQL EXISTS (subquery) → IN (SELECT VALUE …) / array::len (exists_rewrite.go).
	sql = rewriteExists(sql)

	// Replace SQL value lists `IN ($p1,$p2)` with SurrealQL arrays.
	sql = rewriteInLists(sql)

	// many2many association queries: JOIN join_table → IN (subquery).
	// Composite keys: row-value IN → array membership (assoc_rewrite.go).
	sql = rewriteTupleIn(sql, dialector, actualTable)
	sql = rewriteMultiKeyJoin(sql, dialector)
	sql = rewriteJoinTable(sql, dialector)
	sql = unwrapSubqueryKeys(sql, dialector, actualTable)
	sql = stringifySubqueryKeys(sql, db.Statement)
	// `id` of a composite-key table is one part of its array record id.
	sql = compositeIDRefs(sql, dialector, actualTable)
	sql = rewriteScalarSubqueries(sql, dialector) // x > (SELECT AVG(a) …): subquery_rewrite.go

	// SQL aggregates → SurrealQL (count(*) → count(), sum → math::sum, …).
	isCount := isAggregateSelect(sql)
	if statementKeyKind(db) == keyInteger {
		sql = rewriteIDAggregates(sql) // max(id) is the largest integer key
	}
	sql = rewriteAggregates(sql)

	// Rewrite count queries
	if isCount {
		// An aggregate without GROUP BY needs GROUP ALL, placed before
		// ORDER BY / LIMIT / START / FETCH.
		if !hasTopLevelGroup(sql) {
			sql = insertGroupAll(sql)
		}

		// Edge table association count rewrite
		if strings.Contains(sql, " JOIN ") {
			if dialector != nil {
				rewritten := false

				// Case 1: FROM table is the edge table
				parts := strings.Split(sql, " FROM `")
				if len(parts) == 2 {
					tablePart := strings.Split(parts[1], "`")[0]
					if canonical, ok := dialector.FindEdgeTable(tablePart); ok {
						var ownerField string
						for _, param := range []string{"in", "out"} {
							if strings.Contains(sql, ".`"+param+"` = $p") {
								ownerField = param
								break
							}
						}
						if ownerField != "" {
							idx := strings.Index(sql, ".`"+ownerField+"` = $p")
							if idx != -1 {
								pstart := idx + len(".`"+ownerField+"` = ")
								pend := pstart
								for pend < len(sql) && (sql[pend] == '$' || sql[pend] == 'p' || (sql[pend] >= '0' && sql[pend] <= '9')) {
									pend++
								}
								param := sql[pstart:pend]
								sql = fmt.Sprintf("SELECT count() FROM `%s` WHERE `%s` = %s GROUP ALL", canonical, ownerField, param)
								rewritten = true
							}
						}
					}
				}

				// Case 2: edge table is in JOIN clause → graph traversal
				if !rewritten {
					joinRe := regexp.MustCompile("JOIN `([^`]+)` ON")
					matches := joinRe.FindStringSubmatch(sql)
					if len(matches) >= 2 {
						joinTable := matches[1]
						if canonical, ok := dialector.FindEdgeTable(joinTable); ok {
							var ownerField, param string
							for _, field := range []string{"in", "out"} {
								paramRe := regexp.MustCompile(fmt.Sprintf("`%s`\\.`%s` = (\\$p\\d+)", regexp.QuoteMeta(canonical), field))
								pm := paramRe.FindStringSubmatch(sql)
								if len(pm) >= 2 {
									ownerField = field
									param = pm[1]
									break
								}
							}
							if ownerField != "" && param != "" {
								fromRe := regexp.MustCompile("FROM `([^`]+)`")
								fm := fromRe.FindStringSubmatch(sql)
								targetTable := ""
								if len(fm) >= 2 {
									targetTable = fm[1]
								}
								if targetTable != "" {
									var traversal string
									if ownerField == "in" {
										traversal = fmt.Sprintf("%s->%s->%s", param, canonical, targetTable)
									} else {
										traversal = fmt.Sprintf("%s<-%s<-%s", param, canonical, targetTable)
									}
									whereClause := ""
									whereIdx := strings.Index(strings.ToUpper(sql), " WHERE ")
									if whereIdx != -1 {
										end := len(sql)
										groupIdx := strings.Index(strings.ToUpper(sql[whereIdx:]), " GROUP ALL")
										if groupIdx != -1 {
											end = whereIdx + groupIdx
										}
										whereClause = sql[whereIdx:end]
									}
									sql = fmt.Sprintf("SELECT count() FROM %s%s GROUP ALL", traversal, whereClause)
								}
							}
						}
					}
				}
			}
		}
	}

	// Translate OFFSET to START
	sql = strings.ReplaceAll(sql, " OFFSET ", " START ")

	// Remove table prefixes
	sql = stripTablePrefix(sql, actualTable)

	// Translate DELETE FROM → DELETE (SurrealQL has no FROM in DELETE).
	if len(sql) > 12 && strings.HasPrefix(strings.ToUpper(strings.TrimSpace(sql)), "DELETE FROM ") {
		idx := strings.Index(strings.ToUpper(sql), "DELETE FROM ")
		if idx != -1 {
			sql = sql[:idx] + "DELETE " + strings.TrimSpace(sql[idx+12:])
		}
	}

	// `col` IS NULL also matches NONE (never-set field) — this is what makes
	// the soft-delete filter `deleted_at` IS NULL work, for every statement.
	sql = widenNullChecks(sql)

	// SQL prefix NOT → SurrealQL `!(…)`.
	sql = rewriteNot(sql)

	vars := db.Statement.Vars
	params = make(map[string]interface{})
	isUpdate := strings.HasPrefix(strings.ToUpper(strings.TrimSpace(sql)), "UPDATE ")
	for i, v := range vars {
		if rid, ok := v.(*TypesM.RecordID); ok && rid != nil {
			native := rid.RecordID
			params[fmt.Sprintf("p%d", i+1)] = &native
			continue
		}
		if rid, ok := v.(TypesM.RecordID); ok {
			native := rid.RecordID
			params[fmt.Sprintf("p%d", i+1)] = &native
			continue
		}
		if rid, ok := v.(*sdkModels.RecordID); ok {
			params[fmt.Sprintf("p%d", i+1)] = rid
			continue
		}
		sv := TypesM.ToSDKValue(v)
		if isUpdate && isNilValue(sv) {
			// SET col = NULL: in SurrealDB a nullable field is option<T>, which
			// takes NONE (unset) but rejects NULL.
			sv = &sdkModels.CustomNil{}
		}
		params[fmt.Sprintf("p%d", i+1)] = sv
	}

	// SQL LIKE → string::matches with a regex parameter (needs the params).
	sql = rewriteLike(sql, params)

	// Inline LIMIT and START params
	inlineRegex := regexp.MustCompile(`(LIMIT|START)\s+\$p(\d+)`)
	sql = inlineRegex.ReplaceAllStringFunc(sql, func(match string) string {
		parts := strings.Split(match, "$p")
		if len(parts) == 2 {
			paramKey := "p" + parts[1]
			if val, ok := params[paramKey]; ok {
				delete(params, paramKey)
				return fmt.Sprintf("%s %v", strings.TrimSpace(parts[0]), val)
			}
		}
		return match
	})

	// Execute
	//
	// If we're inside a GORM transaction, db.Statement.ConnPool is a *surrealTx.
	// Route the query through the SDK transaction so every statement (read or
	// write) participates in the same open transaction — giving read-your-own-writes.
	results, err := runStatement(db, dialector, sql, params)
	if err != nil {
		db.AddError(&Error{Op: "query", Query: sql, Err: err})
		return
	}

	if len(*results) > 0 {
		res := (*results)[0]

		if res.Status != "OK" {
			db.AddError(newStatusError("query", sql, res.Status, res.Result))
			return
		}

		var count int64 = 0
		if res.Result != nil {
			val := reflect.ValueOf(res.Result)
			if val.Kind() == reflect.Slice || val.Kind() == reflect.Array {
				count = int64(val.Len())
			} else {
				count = 1
			}
		}
		db.RowsAffected = count

		if count == 0 && db.Statement.RaiseErrorOnNotFound {
			db.AddError(gorm.ErrRecordNotFound)
			return
		}

		if count == 0 {
			resetEmptySliceDest(db, sql)
		}

		if db.Statement.Dest != nil && count > 0 {
			// Find(&v) with v an interface{} holding the real destination
			// (&User{} or []User{}): decode into that.
			if restore := unwrapInterfaceDest(db); restore != nil {
				defer restore()
			}
			// users:5 → 5 for tables (and destinations) keyed by a plain value.
			res.Result = dialector.unwrapRecordKeys(res.Result, destKeyKind(db))
			// Joins(...) queries (join_emulate.go) decode their combined rows.
			if joinDecode(db, dialector, res.Result) {
				return
			}
			// A map destination (Find(m), not Find(&m)) is filled in place.
			if _, isMap := db.Statement.Dest.(map[string]interface{}); isMap {
				scanResult(db, res.Result, sql, isUpdate)
				return
			}
			var dataToUnmarshal interface{} = res.Result

			destVal := reflect.ValueOf(db.Statement.Dest)
			if destVal.Kind() == reflect.Ptr {
				for destVal.Kind() == reflect.Ptr {
					destVal = destVal.Elem()
				}
			} else {
				return
			}

			if destVal.Kind() != reflect.Slice && destVal.Kind() != reflect.Array {
				resVal := reflect.ValueOf(res.Result)
				if resVal.Kind() == reflect.Slice || resVal.Kind() == reflect.Array {
					if resVal.Len() > 0 {
						dataToUnmarshal = resVal.Index(0).Interface()
					}
				}
			}

			// Pluck: dest is a slice of scalars (string, int, float…) but the
			// SurrealDB results are maps ([]map[string]interface{}).
			// Extract the first — and only — value from each map row.
			if destVal.Kind() == reflect.Slice || destVal.Kind() == reflect.Array {
				if isPluckElem(destVal.Type().Elem()) {
					resVal := reflect.ValueOf(res.Result)
					if resVal.IsValid() && (resVal.Kind() == reflect.Slice || resVal.Kind() == reflect.Array) && resVal.Len() > 0 {
						// One column: gorm.Scan below, as for SQL rows. Several
						// (a projection SurrealDB widened): the first one.
						if m0, isMap := resVal.Index(0).Interface().(map[string]interface{}); isMap && len(m0) > 1 {
							newSlice := reflect.MakeSlice(destVal.Type(), 0, resVal.Len())
							for i := 0; i < resVal.Len(); i++ {
								if m, ok := resVal.Index(i).Interface().(map[string]interface{}); ok {
									for _, v := range m { // first (only) key
										if elem, ok := pluckValue(destVal.Type().Elem(), v); ok {
											newSlice = reflect.Append(newSlice, elem)
										}
										break
									}
								}
							}
							if destVal.CanSet() {
								destVal.Set(newSlice)
							}
							return
						}
					}
				}
			}

			// Custom mapping for Count queries where Dest is an integer pointer.
			// SurrealDB returns numbers as float64, int64, uint64, or json.Number
			// depending on the driver and value magnitude.
			if destVal.CanSet() && (destVal.Kind() == reflect.Int64 || destVal.Kind() == reflect.Int) {
				if m, ok := dataToUnmarshal.(map[string]interface{}); ok {
					if c, ok := m["count"]; ok {
						if iv, err := TypesM.ToInt64(c); err == nil {
							destVal.SetInt(iv)
							return
						}
					}
				}
			}

			// Every destination a SQL driver's rows can go to is decoded by
			// gorm.Scan (result_scan.go); the rest through encoding/json.
			if scanResult(db, res.Result, sql, isUpdate) {
				return
			}

			bytes, err := json.Marshal(dataToUnmarshal)
			if err != nil {
				// Never return an empty destination without an error.
				db.AddError(&Error{Op: "decode", Query: sql, Err: err})
				return
			}
			{
				_ = json.Unmarshal(bytes, db.Statement.Dest)

				// encoding/json matches keys to Go field names, not to GORM
				// column names (`owner_id` → OwnerID, embedded structs,
				// serializers): set every field through the destination's
				// GORM schema, for a struct and for each element of a slice.
				switch destVal.Kind() {
				case reflect.Struct:
					if sch := destSchema(db, destVal.Type()); sch != nil {
						var resultMap map[string]interface{}
						if err := json.Unmarshal(bytes, &resultMap); err == nil {
							assignSchemaFields(db.Statement.Context, sch, destVal, resultMap)
							if fullRowSelectRe.MatchString(sql) {
								zeroMissingFields(db.Statement.Context, sch, destVal, resultMap)
							}
						}
					}
				case reflect.Slice, reflect.Array:
					et := destVal.Type().Elem()
					for et.Kind() == reflect.Pointer {
						et = et.Elem()
					}
					if et.Kind() != reflect.Struct {
						break
					}
					if sch := destSchema(db, et); sch != nil {
						var resultMaps []map[string]interface{}
						if err := json.Unmarshal(bytes, &resultMaps); err == nil {
							for i := 0; i < destVal.Len() && i < len(resultMaps); i++ {
								elem := destVal.Index(i)
								for elem.Kind() == reflect.Pointer {
									if elem.IsNil() {
										break
									}
									elem = elem.Elem()
								}
								if elem.Kind() == reflect.Struct {
									assignSchemaFields(db.Statement.Context, sch, elem, resultMaps[i])
								}
							}
						}
					}
				}
			}
		}
	}
}
