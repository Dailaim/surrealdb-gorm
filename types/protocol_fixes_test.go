package types

// Regression tests for the bugs SurrealDB's CBOR conformance vectors revealed
// (see protocol_vectors_test.go). No database needed.

import (
	"encoding/hex"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"github.com/surrealdb/surrealdb.go/v2/surrealcbor"
	"gorm.io/gorm"
)

func wireHex(t *testing.T, v any) string {
	t.Helper()
	b, err := surrealcbor.New().Marshal(ToSDKValue(v))
	require.NoError(t, err)
	return hex.EncodeToString(b)
}

func requireRefused(t *testing.T, v any) {
	t.Helper()
	out := ToSDKValue(v)
	_, isRefused := out.(refusedValue)
	require.True(t, isRefused, "%#v must be refused, got %#v", v, out)
	_, err := surrealcbor.New().Marshal(out)
	require.Error(t, err)
}

// UUIDs were written as text, so a uuid field refused them and they never
// matched native uuids; malformed text was written as is.
func TestUUIDIsWrittenAsNativeUUID(t *testing.T) {
	require.Equal(t, "d825500189e0a51c3d7abc8def0123456789ab", wireHex(t, NewUUID("0189e0a5-1c3d-7abc-8def-0123456789ab")))
	require.Nil(t, ToSDKValue(UUID{}))
	require.Equal(t, "uuid", UUID{}.GormDataType())
	requireRefused(t, NewUUID("not-a-uuid"))
	requireRefused(t, NewUUID("000102030405060708090a0b0c0d0e"))
}

// Durations were always [seconds, nanoseconds] (zero as 14([0, 0])) and a
// negative one was sent with negative parts, which SurrealDB refuses.
func TestDurationCanonicalWireForm(t *testing.T) {
	require.Equal(t, "ce80", wireHex(t, Duration{}))
	require.Equal(t, "ce81191518", wireHex(t, Duration{Duration: 90 * time.Minute}))
	require.Equal(t, "ce820001", wireHex(t, Duration{Duration: time.Nanosecond}))
	require.Equal(t, "ce821a0001518001", wireHex(t, Duration{Duration: 24*time.Hour + 1}))
	requireRefused(t, Duration{Duration: -time.Second})
	requireRefused(t, &Duration{Duration: -1})
}

// A zero duration ({"Duration":0} after the executor's JSON round trip) did
// not unmarshal, and nanoseconds were read through a float64.
func TestDurationUnmarshalJSON(t *testing.T) {
	var d Duration
	require.NoError(t, json.Unmarshal([]byte(`{"Duration":0}`), &d))
	require.Equal(t, time.Duration(0), d.Duration)

	big := time.Duration(math.MaxInt64 - 1)
	b, err := json.Marshal(models.CustomDuration{Duration: big})
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(b, &d))
	require.Equal(t, big, d.Duration)

	require.NoError(t, json.Unmarshal([]byte(`"1d2h"`), &d))
	require.Equal(t, 26*time.Hour, d.Duration)
	require.Error(t, json.Unmarshal([]byte(`"1x"`), &d))
}

// database/sql rows carry SDK values as JSON bytes (toDriverValue): Duration,
// Decimal, UUID and Regex scanned them wrong or not at all.
func TestScanJSONBytesFromSQLRows(t *testing.T) {
	var d Duration
	require.NoError(t, d.Scan([]byte(`{"Duration":1500000000}`)))
	require.Equal(t, 1500*time.Millisecond, d.Duration)
	require.NoError(t, d.Scan("1w"))
	require.Equal(t, 7*24*time.Hour, d.Duration)

	var dec Decimal
	require.NoError(t, dec.Scan([]byte(`"1.5"`)))
	require.Equal(t, "1.5", dec.String())

	var u UUID
	require.NoError(t, u.Scan([]byte(`"0189e0a5-1c3d-7abc-8def-0123456789ab"`)))
	require.Equal(t, "0189e0a5-1c3d-7abc-8def-0123456789ab", u.String)

	var r Regex
	require.NoError(t, r.Scan([]byte(`"a.*"`)))
	require.Equal(t, "a.*", r.Pattern)

	var f File
	require.NoError(t, f.Scan([]byte(`{"Bucket":"bucket","Key":"/k.txt"}`)))
	require.Equal(t, NewFile("bucket", "/k.txt"), f)
}

// Decimals the server cannot hold were sent: past 96 bits it refuses them,
// and past 28 fractional digits or a 96-bit mantissa it rounds them silently.
func TestDecimalOutsideSurrealRangeIsRefused(t *testing.T) {
	for _, s := range []string{
		"79228162514264337593543950336", "7922816251426433759354395033.6",
		"0.00000000000000000000000000001", "1e40",
	} {
		d, err := NewDecimal(s)
		require.NoError(t, err)
		requireRefused(t, d)
	}
	max, _ := NewDecimal("79228162514264337593543950335")
	require.Equal(t, models.DecimalString("79228162514264337593543950335"), ToSDKValue(max))
}

// Decimal zero was NULL through driver.Valuer.
func TestDecimalZeroValue(t *testing.T) {
	v, err := Decimal{}.Value()
	require.NoError(t, err)
	require.Equal(t, "0", v)
}

// Datetimes outside chrono's range were sent; SurrealDB refuses them.
func TestDateTimeOutsideSurrealRangeIsRefused(t *testing.T) {
	requireRefused(t, NewDateTime(time.Unix(8210266876800, 0)))
	requireRefused(t, time.Date(270000, 1, 1, 0, 0, 0, 0, time.UTC))
	requireRefused(t, DeletedAt{DeletedAt: gormDeletedAt(time.Unix(-8334601228801, 0))})
	require.Equal(t, "cc821b000007779a0a6b7f1a3b9ac9ff", wireHex(t, NewDateTime(time.Unix(8210266876799, 999999999))))
}

// DateTime's JSON and Value text dropped everything past milliseconds and
// printed a non-UTC time's wall clock with a "Z" (another instant).
func TestDateTimeTextKeepsInstant(t *testing.T) {
	ns := time.Date(2024, 2, 29, 12, 34, 56, 123456789, time.UTC)
	b, err := json.Marshal(NewDateTime(ns))
	require.NoError(t, err)
	require.Equal(t, `"2024-02-29T12:34:56.123456789Z"`, string(b))
	var back DateTime
	require.NoError(t, json.Unmarshal(b, &back))
	require.True(t, back.Equal(ns))

	local := ns.Truncate(time.Millisecond).In(time.FixedZone("UTC+2", 2*3600))
	v, err := NewDateTime(local).Value()
	require.NoError(t, err)
	require.Equal(t, "2024-02-29T12:34:56.123Z", v)
}

// DeletedAt.Scan failed on the SDK's datetime and NONE values.
func TestDeletedAtScanSDKValues(t *testing.T) {
	at := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	var d DeletedAt
	require.NoError(t, d.Scan(models.CustomDateTime{Time: at}))
	require.True(t, d.Valid)
	require.True(t, d.Time.Equal(at))
	require.NoError(t, d.Scan(models.CustomNil{}))
	require.False(t, d.Valid)
}

// Regex.Scan failed on cbor.2's regex (tag 193, models.Regex).
func TestRegexScanSDKRegex(t *testing.T) {
	var r Regex
	require.NoError(t, r.Scan(models.Regex{Pattern: `^\d+$`}))
	require.Equal(t, Regex{Pattern: `^\d+$`}, r)
}

// Record id keys were sent as given: a types.UUID key became an object
// ({"String": ...}, another record), and NONE, bool, float and decimal keys
// reached the server.
func TestRecordIDKeysOnTheWire(t *testing.T) {
	require.Equal(t, "c88266706572736f6ed825500189e0a51c3d7abc8def0123456789ab",
		wireHex(t, NewRecordID("person", NewUUID("0189e0a5-1c3d-7abc-8def-0123456789ab"))))
	require.Equal(t, "c88266706572736f6e8201d8255000000000000000000000000000000000",
		wireHex(t, NewRecordID("person", []any{1, NewUUID("00000000-0000-0000-0000-000000000000")})))
	require.Equal(t, "c88266706572736f6e01", wireHex(t, NewRecordID("person", uint8(1))))
	for _, key := range []any{nil, true, 1.5, Decimal{}, uint64(math.MaxUint64)} {
		requireRefused(t, NewRecordID("person", key))
	}
}

// Geometry collections read from the SDK's JSON kept their lines as raw JSON.
func TestGeometryCollectionUnmarshalSDKJSON(t *testing.T) {
	sdk := models.GeometryCollection{
		models.GeometryPoint{Longitude: 1, Latitude: 2},
		models.GeometryLine{{Longitude: 0, Latitude: 0}, {Longitude: 1, Latitude: 1}},
	}
	b, err := json.Marshal(sdk)
	require.NoError(t, err)
	var g GeometryCollection
	require.NoError(t, json.Unmarshal(b, &g))
	require.Equal(t, NewGeometryCollection([]any{
		NewGeometryPoint(1, 2),
		NewGeometryLineString([][]float64{{0, 0}, {1, 1}}),
	}), g)
}

// An empty polygon was sent as 90([]) and malformed positions became (0, 0)
// or NULL; the zero value of a geometry is still NULL.
func TestGeometryMalformedIsRefused(t *testing.T) {
	requireRefused(t, NewGeometryPolygon([][][]float64{}))
	requireRefused(t, GeometryPoint{Type: "Point", Coordinates: []float64{1}})
	requireRefused(t, NewGeometryLineString([][]float64{{0, 0}, {1}}))
	requireRefused(t, NewGeometryCollection([]any{NewGeometryPolygon(nil)}))
	require.Nil(t, ToSDKValue(GeometryPoint{}))
	require.Nil(t, ToSDKValue(GeometryPolygon{}))
}

// Maps with non-string keys were passed through; SurrealDB objects have
// string keys only. Interface-keyed maps with string keys are converted.
func TestToSDKValueMapKeys(t *testing.T) {
	requireRefused(t, map[int]any{1: 2})
	requireRefused(t, map[any]any{"a": 1, 2: 3})
	require.Equal(t, map[string]any{"a": int64(1)}, ToSDKValue(map[any]any{"a": int64(1)}))
}

func gormDeletedAt(at time.Time) gorm.DeletedAt { return gorm.DeletedAt{Time: at, Valid: true} }
