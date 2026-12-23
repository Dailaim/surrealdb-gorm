package surrealdb

import (
	"sync"
	"testing"
	"time"

	"gorm.io/gorm/schema"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

type zeroScalarModel struct {
	ID     uint
	Dur    TypesM.Duration
	Dec    TypesM.Decimal
	PDur   *TypesM.Duration
	DefDur TypesM.Duration `gorm:"default:1h"`
	At     time.Time
	N      int
}

// Zero types.Duration / types.Decimal values are written like a zero int; nil
// pointers, zero time.Time and zero values of `default:` fields are not.
func TestSkipZeroCreateValueScalarStructs(t *testing.T) {
	sch, err := schema.Parse(&zeroScalarModel{}, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	zd := TypesM.Duration{}
	cases := []struct {
		field string
		v     interface{}
		skip  bool
	}{
		{"Dur", TypesM.Duration{}, false},
		{"Dec", TypesM.Decimal{}, false},
		{"N", 0, false},
		{"PDur", (*TypesM.Duration)(nil), true},
		{"PDur", &zd, false},
		{"DefDur", TypesM.Duration{}, true},
		{"DefDur", TypesM.Duration{Duration: time.Second}, false},
		{"At", time.Time{}, true},
	}
	for _, c := range cases {
		f := sch.LookUpField(c.field)
		if got := skipZeroCreateValue(f, false, c.v); got != c.skip {
			t.Errorf("%s %#v: skip = %v, want %v", c.field, c.v, got, c.skip)
		}
	}
}
