package surrealdb

import (
	"context"
	"testing"
	"time"

	"github.com/surrealdb/surrealdb.go/v2"
	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

func TestToDriverValueSDKTypes(t *testing.T) {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	if got, ok := toDriverValue(sdkModels.CustomDateTime{Time: now}).(time.Time); !ok || !got.Equal(now) {
		t.Fatalf("CustomDateTime: want time.Time %v, got %#v", now, got)
	}
	if got, ok := toDriverValue(&sdkModels.CustomDateTime{Time: now}).(time.Time); !ok || !got.Equal(now) {
		t.Fatalf("*CustomDateTime: want time.Time %v, got %#v", now, got)
	}

	rid := sdkModels.NewRecordID("accounts", "abc")
	got := toDriverValue(rid)
	if got != "accounts:abc" {
		t.Fatalf("RecordID: want accounts:abc, got %#v", got)
	}
	var back TypesM.RecordID
	if err := back.Scan(got); err != nil || back.String() != "accounts:abc" {
		t.Fatalf("RecordID round trip: %v %v", back, err)
	}
	if v := toDriverValue((*sdkModels.RecordID)(nil)); v != nil {
		t.Fatalf("nil *RecordID: want nil, got %#v", v)
	}
}

func TestToDriverValueLargeUnsigned(t *testing.T) {
	// A u64 above MaxInt64 must not wrap around to a negative int64.
	if got := toDriverValue(uint64(18446744073709551615)); got != "18446744073709551615" {
		t.Fatalf("max uint64: want its decimal text, got %#v", got)
	}
	if got := toDriverValue(uint64(42)); got != int64(42) {
		t.Fatalf("small uint64: want int64 42, got %#v", got)
	}
	if got, ok := asDriverValue(uint64(1 << 63)); !ok || got != "9223372036854775808" {
		t.Fatalf("asDriverValue 2^63: want its decimal text, got %#v", got)
	}
}

func TestWithSDKTx(t *testing.T) {
	tx := &surrealdb.Transaction{}
	ctx := withSDKTx(context.Background(), tx)
	if got, _ := ctx.Value(sdkTxCtxKey{}).(*surrealdb.Transaction); got != tx {
		t.Fatalf("withSDKTx: transaction not carried by context")
	}
	if got, _ := context.Background().Value(sdkTxCtxKey{}).(*surrealdb.Transaction); got != nil {
		t.Fatalf("plain context must not carry a transaction")
	}
}
