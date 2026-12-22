package surrealdb

import (
	"testing"
	"time"

	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

type explainAge int8

func (explainAge) String() string { return "age" }

func TestExplainSQL(t *testing.T) {
	ts := time.Date(2024, 5, 6, 7, 8, 9, 123000000, time.FixedZone("x", 3600))
	rid := *TypesM.NewRecordID("users", "alice")
	str := "p"
	var nilStr *string

	tests := []struct {
		name string
		sql  string
		vars []interface{}
		want string
	}{
		{"string escaping", "SELECT * FROM t WHERE a = $p1", []interface{}{`it's a \ test`}, `SELECT * FROM t WHERE a = 'it\'s a \\ test'`},
		{"numbers and bools", "$p1 $p2 $p3 $p4", []interface{}{42, uint64(7), 1.5, true}, "42 7 1.5 true"},
		{"named kinds ignore Stringer", "$p1", []interface{}{explainAge(8)}, "8"},
		{"nil and nil pointer", "$p1 $p2", []interface{}{nil, nilStr}, "NULL NULL"},
		{"pointer", "$p1", []interface{}{&str}, "'p'"},
		{"time", "$p1", []interface{}{ts}, "d'2024-05-06T06:08:09.123Z'"},
		{"record id", "$p1 $p2", []interface{}{rid, &rid}, "users:alice users:alice"},
		{"sdk record id", "$p1", []interface{}{sdkModels.NewRecordID("t", 1)}, "t:1"},
		{"soft delete unset", "$p1 $p2", []interface{}{gorm.DeletedAt{}, TypesM.DeletedAt{}}, "NULL NONE"},
		{"duration", "$p1", []interface{}{TypesM.Duration{Duration: 90*time.Minute + 250*time.Millisecond}}, "1h30m250ms"},
		{"slice and map", "$p1 $p2", []interface{}{[]string{"a", "b"}, map[string]interface{}{"k": 1}}, "['a', 'b'] {'k': 1}"},
		{"bytes", "$p1", []interface{}{[]byte("hi")}, "<bytes>'hi'"},
		{"two-digit placeholders", "$p1,$p10,$p2", []interface{}{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}, "1,10,2"},
		{"missing var left as is", "$p1 $p2", []interface{}{1}, "1 $p2"},
		{"other params untouched", "$parent $p1", []interface{}{1}, "$parent 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := explainSQL(tt.sql, tt.vars...); got != tt.want {
				t.Errorf("explainSQL(%q) = %q, want %q", tt.sql, got, tt.want)
			}
		})
	}
}
