package surrealdb

import (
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
	var (
		res *[]surrealdb.QueryResult[interface{}]
		err error
	)
	if txConn, ok := txFromStatement(db); ok {
		res, err = surrealdb.Query[interface{}](db.Statement.Context, txConn.SDKTx(), sql, params)
	} else {
		res, err = surrealdb.Query[interface{}](db.Statement.Context, d.Conn, sql, params)
	}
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

func executeSQL(db *gorm.DB) {
	dialector := db.Dialector.(*Dialector)
	sql := db.Statement.SQL.String()

	// Emit the final SurrealQL to GORM's logger so db.Debug(), slow-query
	// logging, and error logging all work. `sql` is captured by reference, so
	// the closure reports the fully-rewritten statement regardless of which
	// return path fires.
	begin := time.Now()
	defer func() {
		db.Logger.Trace(db.Statement.Context, begin, func() (string, int64) {
			return sql, db.RowsAffected
		}, db.Error)
	}()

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

	// Replace SQL value lists `IN ($p1,$p2)` with SurrealQL arrays.
	sql = rewriteInLists(sql)

	// SQL aggregates → SurrealQL (count(*) → count(), sum → math::sum, …).
	isCount := isAggregateSelect(sql)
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
	params := make(map[string]interface{})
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
		params[fmt.Sprintf("p%d", i+1)] = TypesM.ToSDKValue(v)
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
	var results *[]surrealdb.QueryResult[interface{}]
	var err error
	if txConn, ok := db.Statement.ConnPool.(*surrealTx); ok {
		results, err = surrealdb.Query[interface{}](db.Statement.Context, txConn.SDKTx(), sql, params)
	} else {
		results, err = surrealdb.Query[interface{}](db.Statement.Context, dialector.Conn, sql, params)
	}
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

		if db.Statement.Dest != nil && count > 0 {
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
						if _, isMap := resVal.Index(0).Interface().(map[string]interface{}); isMap {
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

			bytes, err := json.Marshal(dataToUnmarshal)
			if err == nil {
				_ = json.Unmarshal(bytes, db.Statement.Dest)

				// Only when the destination is the model itself: a smaller
				// struct (Scan/Pluck into a DTO) has different field indexes.
				if db.Statement.Schema != nil && destVal.Kind() == reflect.Struct &&
					db.Statement.ReflectValue.IsValid() && db.Statement.ReflectValue.Type() == db.Statement.Schema.ModelType {
					var resultMap map[string]interface{}
					if err := json.Unmarshal(bytes, &resultMap); err == nil {
						for _, field := range db.Statement.Schema.Fields {
							if field.DBName == "" {
								continue
							}
							if val, ok := resultMap[field.DBName]; ok {
								if field.Serializer != nil {
									// Decode through the field's serializer, as gorm.Scan does.
									pv := field.NewValuePool.Get()
									if sc, ok := pv.(stdsql.Scanner); ok && sc.Scan(val) == nil {
										_ = field.Set(db.Statement.Context, db.Statement.ReflectValue, pv)
									}
									field.NewValuePool.Put(pv)
									continue
								}
								fieldVal := field.ReflectValueOf(db.Statement.Context, db.Statement.ReflectValue)
								if fieldVal.CanAddr() {
									valBytes, err := json.Marshal(val)
									if err == nil {
										_ = json.Unmarshal(valBytes, fieldVal.Addr().Interface())
									}
								}
							}
						}
					}
				}
			}
		}
	}
}
