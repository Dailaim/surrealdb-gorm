package surrealdb

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"

	"github.com/surrealdb/surrealdb.go/v2"
	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormSchema "gorm.io/gorm/schema"
)

// ============================================================================
// Batch / Bulk Insert helpers
// ============================================================================

// CreateMany performs a native SurrealDB batch INSERT for a slice of records.
// It avoids N individual CREATE queries by using the SDK's Insert with an array.
// The models argument must be a pointer to a slice: &[]User{...}.
func CreateMany(db *gorm.DB, models interface{}) error {
	if db.Error != nil {
		return db.Error
	}

	val := reflect.ValueOf(models)
	for val.Kind() == reflect.Ptr {
		val = val.Elem()
	}
	if val.Kind() != reflect.Slice && val.Kind() != reflect.Array {
		return fmt.Errorf("CreateMany expects a slice, got %T", models)
	}
	if val.Len() == 0 {
		return nil
	}

	dialector, ok := db.Dialector.(*Dialector)
	if !ok || dialector.Conn == nil {
		return fmt.Errorf("surrealdb connection not initialized")
	}

	elemType := val.Type().Elem()
	for elemType.Kind() == reflect.Ptr {
		elemType = elemType.Elem()
	}

	// Parse schema for the element type to get correct DB column names.
	s, err := gormSchema.Parse(reflect.New(elemType).Interface(), &sync.Map{}, db.NamingStrategy)
	if err != nil {
		return fmt.Errorf("CreateMany: schema parse error: %w", err)
	}

	// Derive table name (respect custom TableName() if defined).
	tableName := s.Table
	if tn, ok := reflect.New(elemType).Interface().(interface{ TableName() string }); ok {
		tableName = tn.TableName()
	}

	ctx := context.Background()
	if db.Statement != nil && db.Statement.Context != nil {
		ctx = db.Statement.Context
	}

	// Build slice of SDK-safe maps using DBName (not struct field name).
	objects := make([]map[string]interface{}, 0, val.Len())
	for i := 0; i < val.Len(); i++ {
		elemVal := val.Index(i)
		for elemVal.Kind() == reflect.Ptr {
			elemVal = elemVal.Elem()
		}
		if !elemVal.IsValid() {
			return fmt.Errorf("CreateMany: element #%d is invalid: %w", i, gorm.ErrInvalidData)
		}
		obj := make(map[string]interface{})
		for _, field := range s.Fields {
			if field.DBName == "" || !field.Creatable {
				continue
			}
			fVal, _ := field.ValueOf(ctx, elemVal)
			if skipZeroCreateValue(field, field.PrimaryKey, fVal) {
				continue
			}
			sdkVal, ok, err := createValue(fVal)
			if err != nil {
				return fmt.Errorf("CreateMany: value of %s: %w", field.DBName, err)
			}
			if ok {
				obj[field.DBName] = sdkVal
			}
		}
		objects = append(objects, obj)
	}

	// Integer auto-increment key (gorm.Model): ids from the table's sequence,
	// allocated in the same statement (autoincrement.go).
	if autoInc := autoIncrementField(s); autoInc != nil {
		need := make([]bool, len(objects))
		for i, obj := range objects {
			var k interface{}
			if v, ok := obj[autoInc.DBName]; ok && v != nil {
				k = recordKeyValue(v)
			}
			delete(obj, "id")
			if k == nil {
				need[i] = true
				delete(obj, autoInc.DBName)
				continue
			}
			obj["id"] = &sdkModels.RecordID{Table: tableName, ID: k}
		}
		records, ids, err := insertWithSequence(db, dialector, tableName, autoInc.DBName, objects, need, clause.OnConflict{}, false, s)
		if err != nil {
			return err
		}
		records = asRecordList(dialector.unwrapRecordKeys(records, keyInteger))
		if b, merr := json.Marshal(records); merr == nil {
			_ = json.Unmarshal(b, models)
		}
		for i := 0; i < val.Len(); i++ {
			if need[i] && autoInc.Readable {
				if err := autoInc.Set(ctx, val.Index(i), ids[i]); err != nil {
					return err
				}
			}
		}
		return nil
	}

	table := sdkModels.Table(tableName)
	// Participate in an open interactive transaction when CreateMany is called
	// inside db.Transaction(...); otherwise use the shared connection.
	var result *[]interface{}
	if txConn, ok := txFromStatement(db); ok {
		result, err = surrealdb.Insert[interface{}](ctx, txConn.SDKTx(), table, objects)
	} else {
		result, err = surrealdb.Insert[interface{}](ctx, dialector.Conn, table, objects)
	}
	if err != nil {
		return wrapError("insert", "", err)
	}

	// Write back IDs (and any server-assigned fields) to the original slice.
	if result != nil {
		if b, merr := json.Marshal(*result); merr == nil {
			_ = json.Unmarshal(b, models)
		}
	}
	return nil
}
