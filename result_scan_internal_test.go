package surrealdb

import (
	stdsql "database/sql"
	"testing"
	"time"

	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

func TestAssignResult(t *testing.T) {
	far := time.Date(12000, 1, 1, 0, 0, 0, 0, time.UTC)

	var tm time.Time
	if err := assignResult(&tm, sdkModels.CustomDateTime{Time: far}); err != nil || !tm.Equal(far) {
		t.Fatalf("time beyond 9999: %v %v", tm, err)
	}

	var u uint
	if err := assignResult(&u, uint64(7)); err != nil || u != 7 {
		t.Fatalf("uint: %v %v", u, err)
	}

	p := new(string)
	pp := &p
	if err := assignResult(pp, nil); err != nil || *pp != nil {
		t.Fatalf("NULL into *string should be nil, got %v %v", *pp, err)
	}

	var ns stdsql.NullString
	if err := assignResult(&ns, "x"); err != nil || !ns.Valid || ns.String != "x" {
		t.Fatalf("NullString: %+v %v", ns, err)
	}

	// The driver's types scan the SDK value itself: a uuid key stays a uuid.
	uid := sdkModels.UUID{}
	uid.UUID[0] = 1
	var rid TypesM.RecordID
	if err := assignResult(&rid, sdkModels.RecordID{Table: "p", ID: uid}); err != nil {
		t.Fatal(err)
	}
	if _, ok := rid.ID.(sdkModels.UUID); !ok {
		t.Fatalf("uuid key became %T", rid.ID)
	}

	var iv interface{}
	if err := assignResult(&iv, uint32(5)); err != nil || iv != int64(5) {
		t.Fatalf("interface number: %#v %v", iv, err)
	}
}

func TestNewResultRowsColumns(t *testing.T) {
	r := newResultRows([]interface{}{
		map[string]interface{}{"b": 1},
		map[string]interface{}{"a": 2},
	}, []string{"c", "a"})
	cols, _ := r.Columns()
	want := []string{"a", "b", "c"}
	if len(cols) != len(want) {
		t.Fatalf("columns %v", cols)
	}
	for i := range want {
		if cols[i] != want[i] {
			t.Fatalf("columns %v, want %v", cols, want)
		}
	}
	if r := newResultRows([]interface{}{int64(1)}, nil); len(r.columns) != 1 || r.columns[0] != "value" {
		t.Fatalf("scalar rows: %v", r.columns)
	}
}
