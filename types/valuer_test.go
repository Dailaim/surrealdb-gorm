package types_test

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/surrealdb/surrealdb.go/v2/pkg/models"

	. "github.com/dailaim/surrealdb-gorm/v2/types"
)

// Pure unit tests — no database required.

type selfValuer struct{ n int }

// Value returns a value of its own type, which must not loop forever.
func (s selfValuer) Value() (driver.Value, error) { return s, nil }

type failingValuer struct{}

func (failingValuer) Value() (driver.Value, error) { return nil, errors.New("boom") }

func TestToSDKValueResolvesValuers(t *testing.T) {
	at := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)

	require.Equal(t, "x", ToSDKValue(sql.NullString{String: "x", Valid: true}))
	require.Nil(t, ToSDKValue(sql.NullString{}))
	require.Equal(t, int64(18), ToSDKValue(sql.NullInt64{Int64: 18, Valid: true}))
	require.Equal(t, &models.CustomDateTime{Time: at}, ToSDKValue(sql.NullTime{Time: at, Valid: true}))
	require.Nil(t, ToSDKValue((*sql.NullInt64)(nil)))

	// Nested in a map, as for Relate data or MERGE parameters.
	out := ToSDKValue(map[string]interface{}{"n": sql.NullInt64{Int64: 1, Valid: true}})
	require.Equal(t, map[string]interface{}{"n": int64(1)}, out)

	// A Valuer returning itself is passed through instead of recursing.
	require.Equal(t, selfValuer{n: 1}, ToSDKValue(selfValuer{n: 1}))
	// A failing Valuer yields a value that refuses to encode (so the statement
	// fails, as with database/sql); ResolveValuer reports the error.
	refused, isErr := ToSDKValue(failingValuer{}).(error)
	require.True(t, isErr)
	require.Error(t, refused)
	_, ok, err := ResolveValuer(failingValuer{})
	require.True(t, ok)
	require.Error(t, err)
}

func TestResolveValuerKeepsDriverTypes(t *testing.T) {
	// This package's types implement driver.Valuer but are encoded natively.
	rid := NewRecordID("users", "a")
	for _, v := range []interface{}{*rid, rid, Duration{Duration: time.Second}, Link[struct{}]{}} {
		_, ok, err := ResolveValuer(v)
		require.NoError(t, err)
		require.False(t, ok, "%T must not be resolved", v)
	}
	require.Equal(t, &rid.RecordID, ToSDKValue(*rid))

	_, ok, _ := ResolveValuer("plain")
	require.False(t, ok)
}
