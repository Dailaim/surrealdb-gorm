package cborvectors

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"strings"
	"time"

	"github.com/dailaim/surrealdb-gorm/v2/types"
	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
)

// Case is one way a vector's value maps onto a driver type.
type Case struct {
	// Name of the driver type, e.g. "DateTime" or "uint64".
	Name string
	// Write is the driver value whose ToSDKValue must encode to the server's
	// bytes. Nil when the case is read-only (WriteGap says why).
	Write any
	// WriteGap explains why the value cannot be written through this type.
	WriteGap string
	// New returns a pointer to a zero driver value to read the vector into;
	// nil for write-only cases.
	New func() any
	// Check verifies the pointer New returned after a read.
	Check func(got any) error
}

// Cases returns the driver cases for the value of a canonical or decode
// vector. When there are none, why says which SurrealDB kind has no driver type.
func Cases(value any) (cases []Case, why string) {
	key, val, _ := typedKeyOf(value)
	switch key {
	case "$datetime":
		return datetimeCases(val)
	case "$none":
		return []Case{{
			Name:  "DeletedAt",
			Write: types.DeletedAt{},
			New:   func() any { return &types.DeletedAt{} },
			Check: func(got any) error {
				if d := got.(*types.DeletedAt); d.Valid {
					return fmt.Errorf("want NONE (Valid=false), got %v", d.Time)
				}
				return nil
			},
		}}, ""
	case "$duration":
		return durationCases(val)
	case "$decimal":
		return decimalCases(fmt.Sprint(val))
	case "$uuid":
		want := fmt.Sprint(val)
		return []Case{{
			Name:  "UUID",
			Write: types.NewUUID(want),
			New:   func() any { return &types.UUID{} },
			Check: func(got any) error {
				if g := got.(*types.UUID).String; g != want {
					return fmt.Errorf("want uuid %s, got %q", want, g)
				}
				return nil
			},
		}}, ""
	case "$record":
		return recordCases(val)
	case "$geometry":
		return geometryCases(val)
	case "$file":
		f, _ := val.(map[string]any)
		want := types.File{Bucket: fmt.Sprint(f["bucket"]), Key: fmt.Sprint(f["key"])}
		return []Case{{
			Name:  "File",
			Write: want,
			New:   func() any { return &types.File{} },
			Check: func(got any) error {
				if g := *got.(*types.File); g != want {
					return fmt.Errorf("want file %v, got %v", want, g)
				}
				return nil
			},
		}}, ""
	case "$bytes":
		want, _ := hex.DecodeString(fmt.Sprint(val))
		return []Case{{
			Name:  "Bytes",
			Write: types.Bytes(want),
			New:   func() any { return &types.Bytes{} },
			Check: func(got any) error {
				if g := *got.(*types.Bytes); !bytes.Equal(g, want) {
					return fmt.Errorf("want bytes %x, got %x", want, []byte(g))
				}
				return nil
			},
		}}, ""
	case "$regex":
		want := fmt.Sprint(val)
		return []Case{{
			Name:     "Regex",
			WriteGap: "types.Regex is stored as its /pattern/flags text (GormDataType string), so it works on plain cbor and SurrealDB 3; it is never sent as cbor.2's tag 193",
			New:      func() any { return &types.Regex{} },
			Check: func(got any) error {
				if g := got.(*types.Regex); g.Pattern != want || g.Flags != "" {
					return fmt.Errorf("want regex %q, got %+v", want, *g)
				}
				return nil
			},
		}}, ""
	}

	// Everything else: plain values (and composites holding driver types)
	// written through ToSDKValue. There is no driver type to read them into.
	w, err := Value(value)
	if err != nil {
		return nil, err.Error()
	}
	return []Case{{Name: "Value", Write: w}}, ""
}

func typedKeyOf(v any) (string, any, bool) {
	m, ok := v.(map[string]any)
	if !ok {
		return "", nil, false
	}
	return TypedKey(m)
}

func datetimeCases(val any) ([]Case, string) {
	want, err := Datetime(fmt.Sprint(val))
	if err != nil {
		return nil, err.Error()
	}
	check := func(g time.Time) error {
		if !g.Equal(want) {
			return fmt.Errorf("want datetime %s, got %s", fmtTime(want), fmtTime(g))
		}
		return nil
	}
	return []Case{
		{
			Name:  "DateTime",
			Write: types.NewDateTime(want),
			New:   func() any { return &types.DateTime{} },
			Check: func(got any) error { return check(got.(*types.DateTime).Time) },
		},
		{
			Name:  "time.Time",
			Write: want,
			New:   func() any { return &time.Time{} },
			Check: func(got any) error { return check(*got.(*time.Time)) },
		},
		{
			Name:  "DeletedAt",
			Write: types.DeletedAt{DeletedAt: gorm.DeletedAt{Time: want, Valid: true}},
			New:   func() any { return &types.DeletedAt{} },
			Check: func(got any) error {
				d := got.(*types.DeletedAt)
				if !d.Valid {
					return fmt.Errorf("want datetime %s, got NONE/NULL", fmtTime(want))
				}
				return check(d.Time)
			},
		},
	}, ""
}

func fmtTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.999999999Z07:00") + fmt.Sprintf(" (unix %d.%09d)", t.Unix(), t.Nanosecond())
}

func durationCases(val any) ([]Case, string) {
	want, err := Duration(val)
	if err != nil {
		return []Case{{
			Name:     "Duration",
			WriteGap: "types.Duration wraps time.Duration, whose int64 nanoseconds cannot hold it: " + err.Error(),
			New:      func() any { return &types.Duration{} },
			Check: func(got any) error {
				return fmt.Errorf("a %v duration cannot be read into types.Duration, got %v", val, got.(*types.Duration).Duration)
			},
		}}, ""
	}
	return []Case{{
		Name:  "Duration",
		Write: types.Duration{Duration: want},
		New:   func() any { return &types.Duration{} },
		Check: func(got any) error {
			if g := got.(*types.Duration).Duration; g != want {
				return fmt.Errorf("want duration %v (%d ns), got %v (%d ns)", want, int64(want), g, int64(g))
			}
			return nil
		},
	}}, ""
}

func decimalCases(want string) ([]Case, string) {
	d, err := types.NewDecimal(want)
	if err != nil {
		return nil, err.Error()
	}
	cases := []Case{{
		Name:  "Decimal",
		Write: d,
		New:   func() any { return &types.Decimal{} },
		Check: func(got any) error {
			if g := got.(*types.Decimal).String(); g != want {
				return fmt.Errorf("want decimal %s, got %s", want, g)
			}
			return nil
		},
	}}
	// A uint64 past int64 is a decimal on the plain cbor wire.
	if n, ok := new(big.Int).SetString(want, 10); ok && n.IsUint64() && !n.IsInt64() {
		cases = append(cases, Case{Name: "uint64", Write: n.Uint64()})
	}
	return cases, ""
}

// RecordKey converts a typed JSON record id key into the Go value
// types.NewRecordID takes: int64, string, models.UUID, []any or map[string]any.
func RecordKey(v any) (any, error) {
	switch x := v.(type) {
	case int:
		return int64(x), nil
	case string:
		return x, nil
	case []any:
		out := make([]any, len(x))
		for i := range x {
			k, err := RecordKey(x[i])
			if err != nil {
				return nil, err
			}
			out[i] = k
		}
		return out, nil
	case map[string]any:
		key, val, typed := TypedKey(x)
		if !typed {
			out := make(map[string]any, len(x))
			for k, e := range x {
				kv, err := RecordKey(e)
				if err != nil {
					return nil, err
				}
				out[k] = kv
			}
			return out, nil
		}
		switch key {
		case "$uuid":
			return ParseUUID(fmt.Sprint(val))
		case "$int":
			n, err := Int(val)
			if err != nil || !n.IsInt64() {
				return nil, fmt.Errorf("bad record key %v", val)
			}
			return n.Int64(), nil
		case "$float":
			return Float(val)
		case "$string":
			return fmt.Sprint(val), nil
		}
		return nil, fmt.Errorf("record id key %s has no driver representation", key)
	}
	return nil, fmt.Errorf("bad record id key %#v", v)
}

// ParseUUID parses a hyphenated UUID into the SDK's models.UUID.
func ParseUUID(s string) (models.UUID, error) {
	var u models.UUID
	b, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(b) != 16 {
		return u, fmt.Errorf("bad uuid %q", s)
	}
	copy(u.UUID[:], b)
	return u, nil
}

func recordCases(val any) ([]Case, string) {
	r, _ := val.(map[string]any)
	table := fmt.Sprint(r["table"])
	key, err := RecordKey(r["key"])
	if err != nil {
		return nil, err.Error() + " (record id ranges are SDK models.RecordRangeID, not types.RecordID)"
	}
	want := types.NewRecordID(table, key)
	return []Case{{
		Name:  "RecordID",
		Write: *want,
		New:   func() any { return &types.RecordID{} },
		Check: func(got any) error {
			g := got.(*types.RecordID)
			if g.Table != table || g.String() != want.String() {
				return fmt.Errorf("want record id %s, got %s (key %T %#v)", want, g.String(), g.ID, g.ID)
			}
			return checkKeyTypes(g.ID)
		},
	}}, ""
}

// checkKeyTypes rejects record id keys that are not SurrealDB key types: a
// key read back must be written back as the same record.
func checkKeyTypes(k any) error {
	switch x := k.(type) {
	case string, int64, uint64, models.UUID:
		return nil
	case int:
		return nil
	case []any:
		for _, e := range x {
			if err := checkValueTypes(e); err != nil {
				return err
			}
		}
		return nil
	case map[string]any:
		for _, e := range x {
			if err := checkValueTypes(e); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("record id key has type %T (%#v), which does not round-trip", k, k)
}

func checkValueTypes(v any) error {
	switch v.(type) {
	case float64, float32:
		return nil
	}
	return checkKeyTypes(v)
}

func geometryCases(val any) ([]Case, string) {
	want, err := Geometry(val)
	if err != nil {
		return nil, err.Error()
	}
	name := reflect.TypeOf(want).Name()
	return []Case{{
		Name:  name,
		Write: want,
		New:   func() any { return reflect.New(reflect.TypeOf(want)).Interface() },
		Check: func(got any) error {
			g := reflect.ValueOf(got).Elem().Interface()
			if !sameGeometry(want, g) {
				return fmt.Errorf("want %s %+v, got %+v", name, want, g)
			}
			return nil
		},
	}}, ""
}

// Geometry converts a typed GeoJSON geometry into the driver geometry type.
func Geometry(val any) (any, error) {
	g, ok := val.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("bad geometry %#v", val)
	}
	c := g["coordinates"]
	switch g["type"] {
	case "Point":
		p, err := position(c)
		if err != nil {
			return nil, err
		}
		return types.NewGeometryPoint(p[0], p[1]), nil
	case "LineString":
		p, err := positions(c)
		return types.NewGeometryLineString(p), err
	case "MultiPoint":
		p, err := positions(c)
		return types.NewGeometryMultiPoint(p), err
	case "Polygon":
		r, err := rings(c)
		return types.NewGeometryPolygon(r), err
	case "MultiLineString":
		r, err := rings(c)
		return types.NewGeometryMultiLineString(r), err
	case "MultiPolygon":
		items, _ := c.([]any)
		polys := make([][][][]float64, 0, len(items))
		for _, p := range items {
			r, err := rings(p)
			if err != nil {
				return nil, err
			}
			polys = append(polys, r)
		}
		return types.NewGeometryMultiPolygon(polys), nil
	case "GeometryCollection":
		items, _ := g["geometries"].([]any)
		geoms := make([]any, 0, len(items))
		for _, sub := range items {
			v, err := Geometry(sub)
			if err != nil {
				return nil, err
			}
			geoms = append(geoms, v)
		}
		return types.NewGeometryCollection(geoms), nil
	}
	return nil, fmt.Errorf("unknown geometry type %v", g["type"])
}

func sameGeometry(want, got any) bool {
	wc, ok := want.(types.GeometryCollection)
	if !ok {
		return sameFloats(reflect.ValueOf(want), reflect.ValueOf(got))
	}
	gc, ok := got.(types.GeometryCollection)
	if !ok || gc.Type != wc.Type || len(gc.Geometries) != len(wc.Geometries) {
		return false
	}
	for i := range wc.Geometries {
		if !sameGeometry(wc.Geometries[i], gc.Geometries[i]) {
			return false
		}
	}
	return true
}

// sameFloats is reflect.DeepEqual with SameFloat for float64s.
func sameFloats(a, b reflect.Value) bool {
	if a.IsValid() != b.IsValid() {
		return false
	}
	if !a.IsValid() {
		return true
	}
	if a.Type() != b.Type() {
		return false
	}
	switch a.Kind() {
	case reflect.Float64:
		return SameFloat(a.Float(), b.Float())
	case reflect.Slice:
		if a.Len() != b.Len() {
			return false
		}
		for i := 0; i < a.Len(); i++ {
			if !sameFloats(a.Index(i), b.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Struct:
		for i := 0; i < a.NumField(); i++ {
			if !sameFloats(a.Field(i), b.Field(i)) {
				return false
			}
		}
		return true
	case reflect.Interface:
		return sameFloats(a.Elem(), b.Elem())
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

// Value converts a typed JSON value into the Go value an application would
// hand the driver, using the driver types where there is one (types.Decimal,
// types.UUID, types.Bytes, ...). Kinds with no driver type are an error.
func Value(v any) (any, error) {
	switch x := v.(type) {
	case nil, bool, string:
		return x, nil
	case int:
		return int64(x), nil
	case []any:
		out := make([]any, len(x))
		for i := range x {
			e, err := Value(x[i])
			if err != nil {
				return nil, err
			}
			out[i] = e
		}
		return out, nil
	case map[string]any:
		key, val, typed := TypedKey(x)
		if !typed {
			return valueObject(x)
		}
		switch key {
		case "$object":
			m, _ := val.(map[string]any)
			return valueObject(m)
		case "$array":
			return Value(val)
		case "$string":
			return fmt.Sprint(val), nil
		case "$int":
			n, err := Int(val)
			if err != nil {
				return nil, err
			}
			if n.IsInt64() {
				return n.Int64(), nil
			}
			return nil, fmt.Errorf("integer %s is outside int64; SurrealDB ints are i64", n)
		case "$float":
			f, err := Float(val)
			if err != nil {
				return nil, err
			}
			if math.IsNaN(f) {
				return math.NaN(), nil
			}
			return f, nil
		case "$none":
			return types.DeletedAt{}, nil
		case "$decimal":
			return types.NewDecimal(fmt.Sprint(val))
		case "$bytes":
			b, err := hex.DecodeString(fmt.Sprint(val))
			return types.Bytes(b), err
		case "$uuid":
			return types.NewUUID(fmt.Sprint(val)), nil
		case "$datetime":
			return Datetime(fmt.Sprint(val))
		case "$duration":
			d, err := Duration(val)
			return types.Duration{Duration: d}, err
		case "$record":
			r, _ := val.(map[string]any)
			k, err := RecordKey(r["key"])
			if err != nil {
				return nil, err
			}
			return types.NewRecordID(fmt.Sprint(r["table"]), k), nil
		case "$geometry":
			return Geometry(val)
		case "$file":
			f, _ := val.(map[string]any)
			return types.NewFile(fmt.Sprint(f["bucket"]), fmt.Sprint(f["key"])), nil
		}
		return nil, fmt.Errorf("%s has no driver type", key)
	}
	return nil, fmt.Errorf("unexpected YAML value %#v", v)
}

func valueObject(m map[string]any) (any, error) {
	out := make(map[string]any, len(m))
	for k, e := range m {
		v, err := Value(e)
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}
