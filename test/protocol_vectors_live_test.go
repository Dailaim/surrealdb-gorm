package surrealdb_test

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	driver "github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/internal/cborvectors"
	"github.com/dailaim/surrealdb-gorm/v2/models"
	"github.com/dailaim/surrealdb-gorm/v2/types"
	"github.com/stretchr/testify/require"
	surrealdb "github.com/surrealdb/surrealdb.go/v2"
)

// One table per driver type, each with a single typed field `v`.
type (
	vecDateTime struct {
		models.BaseModel
		V types.DateTime
	}
	vecTime struct {
		models.BaseModel
		V time.Time
	}
	vecDuration struct {
		models.BaseModel
		V types.Duration
	}
	vecDecimal struct {
		models.BaseModel
		V types.Decimal
	}
	vecUUID struct {
		models.BaseModel
		V types.UUID
	}
	vecRecordID struct {
		models.BaseModel
		V types.RecordID
	}
	vecBytes struct {
		models.BaseModel
		V types.Bytes
	}
	vecFile struct {
		models.BaseModel
		V types.File
	}
	vecPoint struct {
		models.BaseModel
		V types.GeometryPoint
	}
	vecLineString struct {
		models.BaseModel
		V types.GeometryLineString
	}
	vecPolygon struct {
		models.BaseModel
		V types.GeometryPolygon
	}
	vecMultiPoint struct {
		models.BaseModel
		V types.GeometryMultiPoint
	}
	vecMultiLineString struct {
		models.BaseModel
		V types.GeometryMultiLineString
	}
	vecMultiPolygon struct {
		models.BaseModel
		V types.GeometryMultiPolygon
	}
	vecGeometryCollection struct {
		models.BaseModel
		V types.GeometryCollection
	}
)

// vectorModels maps a cborvectors case name to its model.
var vectorModels = map[string]any{
	"DateTime": &vecDateTime{}, "time.Time": &vecTime{}, "Duration": &vecDuration{},
	"Decimal": &vecDecimal{}, "UUID": &vecUUID{}, "RecordID": &vecRecordID{}, "Bytes": &vecBytes{},
	"File": &vecFile{}, "GeometryPoint": &vecPoint{}, "GeometryLineString": &vecLineString{},
	"GeometryPolygon": &vecPolygon{}, "GeometryMultiPoint": &vecMultiPoint{},
	"GeometryMultiLineString": &vecMultiLineString{}, "GeometryMultiPolygon": &vecMultiPolygon{},
	"GeometryCollection": &vecGeometryCollection{},
}

// liveVectorGaps: vectors a GORM round trip cannot carry, with why (see the
// knownGaps of types/protocol_vectors_test.go).
var liveVectorGaps = map[string]string{
	"datetime-year-one":                     "0001-01-01T00:00:00Z is Go's zero time, written as NONE (unset)",
	"date-infinity-widens-to-datetime":      "encoding/json cannot write years past 9999 for the executor's JSON round trip",
	"timestamp-infinity-widens-to-datetime": "encoding/json cannot write years past 9999 for the executor's JSON round trip",
	"record-id-uuid-key":                    "the executor's JSON round trip cannot tell a uuid key from a string key",
	"duration-zero":                         "Create leaves zero-valued struct fields unset (skipZeroCreateValue), so types.Duration{} is stored as NONE, not 0s",
}

// TestProtocolVectorsLive writes every canonical CBOR conformance vector
// value that has a driver type through GORM (Create), checks on the server
// that the stored field equals the vector's SurrealQL, and reads it back with
// First (the executor's JSON path) and Pluck.
func TestProtocolVectorsLive(t *testing.T) {
	db := setupDB(t)
	ctx := context.Background()
	conn := driver.DialectorOf(db).Conn
	ver, err := conn.Version(ctx)
	require.NoError(t, err)
	v4 := strings.HasPrefix(strings.TrimPrefix(ver.Version, "surrealdb-"), "4.")
	files := os.Getenv("SURREALDB_FILES_TEST") != ""

	migrated := map[string]bool{}
	for _, v := range cborvectors.Load(t, "cbor.yaml") {
		if v.Kind != "canonical" || !v.HoldsFor("cbor") {
			continue
		}
		cases, _ := cborvectors.Cases(v.Value)
		for _, c := range cases {
			proto, ok := vectorModels[c.Name]
			if !ok || c.Write == nil {
				continue
			}
			t.Run(v.Name+"/"+c.Name, func(t *testing.T) {
				if v.Since == "4.0" && !v4 {
					t.Skip("the vector's SurrealQL needs SurrealDB 4.0")
				}
				if c.Name == "File" && !files {
					t.Skip("set SURREALDB_FILES_TEST=1 (files need v4, or v3 with --allow-experimental files)")
				}
				if why, ok := liveVectorGaps[v.Name]; ok {
					t.Skipf("known gap: %s", why)
				}
				typ := reflect.TypeOf(proto).Elem()
				table := db.NamingStrategy.TableName(typ.Name())
				if !migrated[table] {
					db.Exec("REMOVE TABLE IF EXISTS " + table)
					require.NoError(t, db.AutoMigrate(proto))
					t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS " + table) })
					migrated[table] = true
				}

				row := reflect.New(typ)
				row.Elem().FieldByName("V").Set(reflect.ValueOf(c.Write))
				require.NoError(t, db.Create(row.Interface()).Error)
				id := row.Elem().FieldByName("BaseModel").Interface().(models.BaseModel).ID
				require.NotNil(t, id)

				// The server holds exactly the vector's value. (The "widens"
				// vectors are SurrealDB 4's date, time and timestamp kinds, which
				// plain cbor carries as a datetime or duration: the driver stores
				// that, not the kind of their SurrealQL.)
				if !strings.Contains(v.Name, "widens") {
					params := map[string]any{"id": types.ToSDKValue(id)}
					res, err := surrealdb.Query[bool](ctx, conn,
						fmt.Sprintf("SELECT VALUE v = (%s) FROM ONLY $id", v.Surql), params)
					require.NoError(t, err)
					if !(*res)[0].Result {
						stored, _ := surrealdb.Query[any](ctx, conn, "SELECT VALUE v FROM ONLY $id", params)
						t.Fatalf("stored %#v, the vector is %s", (*stored)[0].Result, v.Surql)
					}
				}

				// Read back through First (executor JSON path).
				got := reflect.New(typ)
				require.NoError(t, db.First(got.Interface(), "id = ?", id).Error)
				require.NoError(t, c.Check(got.Elem().FieldByName("V").Addr().Interface()), "First")

				// And through Pluck (pluckValue).
				plucked := reflect.New(reflect.SliceOf(reflect.TypeOf(c.Write)))
				require.NoError(t, db.Model(reflect.New(typ).Interface()).Where("id = ?", id).Pluck("v", plucked.Interface()).Error)
				require.Equal(t, 1, plucked.Elem().Len(), "Pluck")
				p := reflect.New(reflect.TypeOf(c.Write))
				p.Elem().Set(plucked.Elem().Index(0))
				require.NoError(t, c.Check(p.Interface()), "Pluck")
			})
		}
	}
}
