package types

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

// Pure unit tests — no database required.

func TestToSDKValueNestedMap(t *testing.T) {
	now := time.Now()
	d, _ := NewDecimal("1.50")
	in := map[string]interface{}{
		"at":    now,
		"price": d,
		"name":  "x",
		"inner": map[string]interface{}{"at": now},
		"list":  []interface{}{now, "y"},
	}
	out, ok := ToSDKValue(in).(map[string]interface{})
	require.True(t, ok)
	require.IsType(t, &models.CustomDateTime{}, out["at"])
	require.Equal(t, models.DecimalString("1.5"), out["price"])
	require.Equal(t, "x", out["name"])
	require.IsType(t, &models.CustomDateTime{}, out["inner"].(map[string]interface{})["at"])
	list := out["list"].([]interface{})
	require.IsType(t, &models.CustomDateTime{}, list[0])
	require.Equal(t, "y", list[1])
}

func TestToSDKValueDurationStaysNanoseconds(t *testing.T) {
	require.Equal(t, int64(time.Minute), ToSDKValue(time.Minute))
	d := time.Second
	require.Equal(t, int64(time.Second), ToSDKValue(&d))
	var nilD *time.Duration
	require.Nil(t, ToSDKValue(nilD))
}

func TestToSDKValueTypedSlice(t *testing.T) {
	out, ok := ToSDKValue([]time.Time{time.Now()}).([]interface{})
	require.True(t, ok)
	require.IsType(t, &models.CustomDateTime{}, out[0])

	// Plain slices keep their values (as []any).
	require.Equal(t, []interface{}{"a", "b"}, ToSDKValue([]string{"a", "b"}))
}

func TestToSDKValueLeavesSelfEncodingValuesAlone(t *testing.T) {
	// Bytes stay bytes.
	b := []byte("hi")
	require.Equal(t, b, ToSDKValue(b))

	// SDK models are slices/maps with their own CBOR tag: never flattened.
	line := models.GeometryLine{{Longitude: 1, Latitude: 2}}
	require.Equal(t, line, ToSDKValue(line))

	var nilMap map[string]interface{}
	require.Nil(t, ToSDKValue(nilMap))
	require.Nil(t, ToSDKValue(nil))
}

func TestToSDKValueFile(t *testing.T) {
	require.Equal(t, models.File{Bucket: "b", Key: "/k"}, ToSDKValue(NewFile("b", "k")))
	f := NewFile("b", "/k")
	require.Equal(t, models.File{Bucket: "b", Key: "/k"}, ToSDKValue(&f))
}

func TestFileScanSDKModel(t *testing.T) {
	var f File
	require.NoError(t, f.Scan(models.File{Bucket: "b", Key: "/k"}))
	require.Equal(t, NewFile("b", "/k"), f)

	// JSON form of models.File (what the read pipeline produces with SDK v2).
	var g File
	require.NoError(t, g.UnmarshalJSON([]byte(`{"Bucket":"b","Key":"/k"}`)))
	require.Equal(t, NewFile("b", "/k"), g)
}
