package surrealdb

import (
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	sdk "github.com/surrealdb/surrealdb.go/v2"
	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"github.com/surrealdb/surrealdb.go/v2/surrealcbor"
	"gorm.io/gorm"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// Unit tests for query.go (no database): decoding keeps SDK types and NONE,
// per-statement errors are classified, ResultAs decodes into Go types.

func encodeSDK(t *testing.T, v any) []byte {
	t.Helper()
	b, err := surrealcbor.NewV2().Marshal(v)
	if err != nil {
		t.Fatalf("encode %#v: %v", v, err)
	}
	return b
}

func TestDecodeQueryValueKeepsNone(t *testing.T) {
	none := &sdkModels.CustomNil{}
	cases := []struct {
		name string
		in   any
		want any
	}{
		{"none", none, sdkModels.None},
		{"null", nil, nil},
		{"array with none and null", []any{1, none, nil}, []any{int64(1), sdkModels.None, nil}},
		{"object with none", map[string]any{"a": none, "b": nil, "c": "x"},
			map[string]any{"a": sdkModels.None, "b": nil, "c": "x"}},
		{"nested", map[string]any{"l": []any{map[string]any{"n": none}}},
			map[string]any{"l": []any{map[string]any{"n": sdkModels.None}}}},
		{"one-element array stays an array", []any{3}, []any{int64(3)}},
		{"record id", sdkModels.RecordID{Table: "person", ID: "1"}, sdkModels.RecordID{Table: "person", ID: "1"}},
		{"record id int key", sdkModels.RecordID{Table: "person", ID: int64(1)}, sdkModels.RecordID{Table: "person", ID: int64(1)}},
		{"negative int", int64(-5), int64(-5)},
		{"small float", 1.5, 1.5},
		{"float", 0.1, 0.1},
		{"u64 (cbor.2)", uint64(math.MaxUint64), uint64(math.MaxUint64)},
		{"u8 (cbor.2)", uint8(5), uint8(5)},
		{"f32 (cbor.2)", float32(1.5), float32(1.5)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := decodeQueryValue(encodeSDK(t, c.in))
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Errorf("got %#v, want %#v", got, c.want)
			}
		})
	}
	if v, err := decodeQueryValue(nil); err != nil || v != nil {
		t.Errorf("empty raw: got %#v, %v", v, err)
	}
}

func TestQueryResultsErr(t *testing.T) {
	ok := StatementResult{Status: "OK", Result: uint64(1)}
	if err := (QueryResults{ok, ok}).Err(); err != nil {
		t.Fatalf("all OK: Err() = %v", err)
	}
	if err := (QueryResults{}).Err(); err != nil {
		t.Fatalf("empty: Err() = %v", err)
	}
	stmtErr := func(msg string) StatementResult {
		qe := &sdk.QueryError{Message: msg}
		return StatementResult{Status: "ERR", Err: &Error{Op: "query", Query: "q", Status: "ERR", Detail: msg, Err: qe}}
	}
	res := QueryResults{
		ok,
		stmtErr("An error occurred: boom"),
		stmtErr("Database record `person:dup` already exists"),
	}
	err := res.Err()
	if err == nil {
		t.Fatal("Err() = nil, want the failed statements")
	}
	for _, want := range []error{ErrThrown, ErrRecordExists} {
		if !errors.Is(err, want) {
			t.Errorf("errors.Is(Err(), %v) = false; err = %v", want, err)
		}
	}
	if !strings.Contains(err.Error(), "results[1]") || !strings.Contains(err.Error(), "results[2]") {
		t.Errorf("Err() does not name the failed statements: %v", err)
	}
	if !errors.Is(res[1].Err, ErrThrown) || errors.Is(res[1].Err, ErrRecordExists) {
		t.Errorf("res[1].Err misclassified: %v", res[1].Err)
	}
	var qe *sdk.QueryError
	if !errors.As(res[2].Err, &qe) {
		t.Errorf("errors.As(*sdk.QueryError) failed for %v", res[2].Err)
	}
}

func TestResultAs(t *testing.T) {
	when := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	raw := encodeSDK(t, map[string]any{
		"id":    &sdkModels.RecordID{Table: "person", ID: "ana"},
		"name":  "Ana",
		"age":   30,
		"born":  TypesM.ToSDKValue(when),
		"tags":  []any{"a", "b"},
		"maybe": &sdkModels.CustomNil{},
	})
	r := StatementResult{Status: "OK", raw: raw}
	type person struct {
		ID    *TypesM.RecordID `json:"id"`
		Name  string           `json:"name"`
		Age   int              `json:"age"`
		Born  time.Time        `json:"born"`
		Tags  []string         `json:"tags"`
		Maybe *string          `json:"maybe"`
	}
	p, err := ResultAs[person](r)
	if err != nil {
		t.Fatalf("ResultAs: %v", err)
	}
	if p.ID == nil || p.ID.String() != "person:ana" || p.Name != "Ana" || p.Age != 30 ||
		!p.Born.Equal(when) || !reflect.DeepEqual(p.Tags, []string{"a", "b"}) || p.Maybe != nil {
		t.Errorf("ResultAs = %+v", p)
	}

	// A hand-built result (no raw bytes) is encoded first.
	nums, err := ResultAs[[]int](StatementResult{Status: "OK", Result: []any{uint64(1), uint64(2)}})
	if err != nil || !reflect.DeepEqual(nums, []int{1, 2}) {
		t.Errorf("ResultAs[[]int] = %v, %v", nums, err)
	}
	// A failed statement returns its error.
	want := &Error{Op: "query", Detail: "boom"}
	if _, err := ResultAs[int](StatementResult{Status: "ERR", Err: want}); err != want {
		t.Errorf("ResultAs on a failed statement = %v, want %v", err, want)
	}
	// NULL / NONE: the zero value.
	if s, err := ResultAs[string](StatementResult{Status: "OK"}); err != nil || s != "" {
		t.Errorf("ResultAs of nil = %q, %v", s, err)
	}
}

func TestParseServerTime(t *testing.T) {
	for in, want := range map[string]time.Duration{
		"1.5ms":  1500 * time.Microsecond,
		"35.6µs": 35600 * time.Nanosecond,
		"12ns":   12,
		"":       0,
		"junk":   0,
	} {
		if got := parseServerTime(in); got != want {
			t.Errorf("parseServerTime(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestQueryNeedsSurrealDB(t *testing.T) {
	if _, err := Query(nil, "RETURN 1", nil); err == nil {
		t.Error("Query(nil) did not fail")
	}
	if _, err := QueryAs[int](&gorm.DB{Config: &gorm.Config{}}, "RETURN 1", nil); err == nil {
		t.Error("QueryAs on a non-SurrealDB *gorm.DB did not fail")
	}
}

func TestQueryTxUnwrapsPreparedStmt(t *testing.T) {
	tx := &surrealTx{}
	for _, pool := range []gorm.ConnPool{
		tx,
		&gorm.PreparedStmtTX{Tx: tx},
		&gorm.PreparedStmtDB{ConnPool: tx},
	} {
		db := &gorm.DB{Statement: &gorm.Statement{ConnPool: pool}}
		if got, ok := queryTx(db); !ok || got != tx {
			t.Errorf("queryTx(%T) = %v, %v", pool, got, ok)
		}
	}
	if _, ok := queryTx(&gorm.DB{Statement: &gorm.Statement{}}); ok {
		t.Error("queryTx without a transaction reported one")
	}
	if _, ok := queryTx(nil); ok {
		t.Error("queryTx(nil) reported a transaction")
	}
}
