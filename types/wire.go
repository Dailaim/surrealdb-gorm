package types

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strings"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

// Helpers that keep ToSDKValue's output on SurrealDB's wire as its strict
// decoder (and the protocol's conformance vectors) defines it.

// refusedValue stands in for a value SurrealDB cannot hold. ToSDKValue has no
// error result, so the error surfaces when the SDK encodes the query, instead
// of the driver silently sending a different value (a negative duration, a
// datetime chrono cannot hold, a decimal the server would round, ...).
type refusedValue struct{ err error }

func (r refusedValue) MarshalCBOR() ([]byte, error) { return nil, r.err }

// Error lets tests and callers inspect why a value was refused.
func (r refusedValue) Error() string { return r.err.Error() }

func refuse(format string, a ...any) refusedValue {
	return refusedValue{err: fmt.Errorf("surrealdb: "+format, a...)}
}

// The datetimes SurrealDB holds: chrono's range, -262143-01-01T00:00:00Z to
// +262142-12-31T23:59:59.999999999Z.
const (
	minDatetimeSeconds = -8334601228800
	maxDatetimeSeconds = 8210266876799
)

// datetimeValue converts a time for the wire: CBOR tag 12 [seconds, nanoseconds].
func datetimeValue(t time.Time) any {
	if s := t.Unix(); s < minDatetimeSeconds || s > maxDatetimeSeconds {
		return refuse("datetime %s is outside the range SurrealDB holds (years -262143 to 262142)", t.UTC().Format(time.RFC3339Nano))
	}
	return &models.CustomDateTime{Time: t}
}

// durationWire is a SurrealDB duration in its canonical CBOR form, tag 14
// with [], [seconds] or [seconds, nanoseconds] as the server writes it.
type durationWire time.Duration

func (d durationWire) MarshalCBOR() ([]byte, error) {
	if d < 0 {
		return nil, fmt.Errorf("surrealdb: negative duration %v: SurrealDB durations are unsigned", time.Duration(d))
	}
	s := uint64(d / durationWire(time.Second))
	ns := uint64(d % durationWire(time.Second))
	var content []uint64
	switch {
	case ns != 0:
		content = []uint64{s, ns}
	case s != 0:
		content = []uint64{s}
	default:
		content = []uint64{}
	}
	return cbor.Marshal(cbor.Tag{Number: models.TagCustomDuration, Content: content})
}

func durationValue(d time.Duration) any {
	if d < 0 {
		return refuse("negative duration %v: SurrealDB durations are unsigned", d)
	}
	return durationWire(d)
}

// decimalText returns the text of a decimal SurrealDB holds exactly (a 96-bit
// mantissa and at most 28 fractional digits), or why it does not fit: the
// server would refuse it, or round it silently.
func decimalText(d Decimal) (string, error) {
	s := d.String()
	digits := strings.TrimPrefix(s, "-")
	intPart, frac, _ := strings.Cut(digits, ".")
	if len(frac) > 28 {
		return "", fmt.Errorf("surrealdb: decimal %s has more than 28 fractional digits", s)
	}
	mantissa, ok := new(big.Int).SetString(intPart+frac, 10)
	if !ok || mantissa.Cmp(maxDecimalMantissa) > 0 {
		return "", fmt.Errorf("surrealdb: decimal %s does not fit SurrealDB's 96-bit decimal", s)
	}
	return s, nil
}

var maxDecimalMantissa = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 96), big.NewInt(1))

func decimalValue(d Decimal) any {
	s, err := decimalText(d)
	if err != nil {
		return refusedValue{err: err}
	}
	// DecimalString is encoded by the SDK as CBOR tag 10 (decimal). A plain
	// string would be stored as a string and rejected by `decimal` fields.
	return models.DecimalString(s)
}

// uuidValue converts a UUID's text to CBOR tag 37 (16 bytes). An empty UUID
// is NULL, as UUID.Value reports.
func uuidValue(u UUID) any {
	if u.String == "" {
		return nil
	}
	parsed, err := parseUUID(u.String)
	if err != nil {
		return refusedValue{err: err}
	}
	return parsed
}

// parseUUID parses the hyphenated (or plain 32-digit) hex form of a UUID.
func parseUUID(s string) (models.UUID, error) {
	var u models.UUID
	hexText := s
	if len(s) == 36 && s[8] == '-' && s[13] == '-' && s[18] == '-' && s[23] == '-' {
		hexText = s[:8] + s[9:13] + s[14:18] + s[19:23] + s[24:]
	}
	if len(hexText) != 32 {
		return u, fmt.Errorf("surrealdb: invalid uuid %q", s)
	}
	for i := 0; i < 16; i++ {
		hi, ok1 := fromHex(hexText[2*i])
		lo, ok2 := fromHex(hexText[2*i+1])
		if !ok1 || !ok2 {
			return u, fmt.Errorf("surrealdb: invalid uuid %q", s)
		}
		u.UUID[i] = hi<<4 | lo
	}
	return u, nil
}

func fromHex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// recordIDValue converts a record id for the wire, converting the driver
// types in its key (a types.UUID becomes a native uuid) and refusing keys
// SurrealDB record ids cannot have (NONE, bool, float, decimal, ...), which
// the server refuses or, worse, reads as another record.
func recordIDValue(r models.RecordID) any {
	key, err := recordKeyValue(r.ID, true)
	if err != nil {
		return refuse("record id on table %q: %v", r.Table, err)
	}
	return &models.RecordID{Table: r.Table, ID: key}
}

func recordKeyValue(k any, top bool) (any, error) {
	switch x := k.(type) {
	case string, models.UUID, *models.UUID:
		return x, nil
	case UUID:
		u, err := parseUUID(x.String)
		if err != nil {
			return nil, err
		}
		return u, nil
	case *UUID:
		if x == nil {
			break
		}
		return recordKeyValue(*x, top)
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			v, err := recordNestedValue(e)
			if err != nil {
				return nil, err
			}
			out[i] = v
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for key, e := range x {
			v, err := recordNestedValue(e)
			if err != nil {
				return nil, err
			}
			out[key] = v
		}
		return out, nil
	}
	if k == nil {
		return nil, fmt.Errorf("the key is NONE")
	}
	rv := reflect.ValueOf(k)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return rv.Int(), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		if rv.Uint() > math.MaxInt64 {
			return nil, fmt.Errorf("integer key %d is outside SurrealDB's 64-bit signed integers", rv.Uint())
		}
		return int64(rv.Uint()), nil //nolint:gosec // range-checked above
	case reflect.String:
		return rv.String(), nil
	case reflect.Slice, reflect.Array:
		if rv.Type().Elem().Kind() != reflect.Uint8 {
			return recordKeyValue(toSDKComposite(k), top)
		}
	case reflect.Map:
		if rv.Type().Key().Kind() == reflect.String {
			return recordKeyValue(toSDKComposite(k), top)
		}
	}
	// Ranges and the SDK's other record key models encode themselves.
	if top && strings.HasPrefix(rv.Type().PkgPath(), "github.com/surrealdb/surrealdb.go") {
		if _, isDecimal := k.(models.DecimalString); !isDecimal {
			return k, nil
		}
	}
	return nil, fmt.Errorf("a %T key is not a SurrealDB record id key (string, integer, uuid, array or object)", k)
}

// recordNestedValue converts a value inside an array or object record key:
// any SurrealDB value, converted like any other parameter.
func recordNestedValue(v any) (any, error) {
	out := ToSDKValue(v)
	if r, ok := out.(refusedValue); ok {
		return nil, r.err
	}
	return out, nil
}

// geometry helpers: a position must be [x, y].

func pointValue(c []float64) (models.GeometryPoint, error) {
	if len(c) != 2 {
		return models.GeometryPoint{}, fmt.Errorf("surrealdb: geometry position %v must have 2 coordinates", c)
	}
	return models.GeometryPoint{Longitude: c[0], Latitude: c[1]}, nil
}

func lineValue(coords [][]float64) (models.GeometryLine, error) {
	line := make(models.GeometryLine, len(coords))
	for i, c := range coords {
		p, err := pointValue(c)
		if err != nil {
			return nil, err
		}
		line[i] = p
	}
	return line, nil
}

func polygonValue(rings [][][]float64) (models.GeometryPolygon, error) {
	if len(rings) == 0 {
		return nil, fmt.Errorf("surrealdb: a polygon needs at least one ring")
	}
	poly := make(models.GeometryPolygon, len(rings))
	for i, ring := range rings {
		line, err := lineValue(ring)
		if err != nil {
			return nil, err
		}
		poly[i] = line
	}
	return poly, nil
}
