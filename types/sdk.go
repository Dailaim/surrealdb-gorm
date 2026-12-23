package types

import (
	"database/sql/driver"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

// ToSDKValue converts driver-specific custom types into their SurrealDB SDK
// counterparts so that CBOR serialization works correctly. Maps and slices are
// converted element by element (see toSDKComposite).
// Pointers are returned because the SDK's MarshalCBOR methods have pointer receivers.
//
// The result is what SurrealDB's strict CBOR decoder accepts, as the
// cross-SDK conformance vectors of surrealdb-protocol define it. A value
// SurrealDB cannot hold (a negative Duration, a DateTime outside years
// -262143 to 262142, a Decimal beyond its 96-bit decimal, a malformed UUID or
// geometry, a record id key that is not a key type, a map with non-string
// keys) is converted to a value whose encoding fails, so the query returns an
// error instead of silently writing something else.
func ToSDKValue(v interface{}) interface{} {
	switch val := v.(type) {
	case time.Time:
		return datetimeValue(val)
	case *time.Time:
		if val == nil {
			return nil
		}
		return datetimeValue(*val)
	case DeletedAt:
		if val.Valid {
			return datetimeValue(val.Time)
		}
		return &models.CustomNil{}
	case *DeletedAt:
		if val == nil || !val.Valid {
			return &models.CustomNil{}
		}
		return datetimeValue(val.Time)
	case Duration:
		return durationValue(val.Duration)
	case *Duration:
		if val == nil {
			return nil
		}
		return durationValue(val.Duration)
	case GeometryPoint:
		return pointSDK(val)
	case *GeometryPoint:
		if val == nil {
			return nil
		}
		return pointSDK(*val)
	case GeometryLineString:
		return geometrySDK(val.Type, len(val.Coordinates), func() (any, error) {
			line, err := lineValue(val.Coordinates)
			return &line, err
		})
	case *GeometryLineString:
		if val == nil {
			return nil
		}
		return ToSDKValue(*val)
	case GeometryPolygon:
		return geometrySDK(val.Type, len(val.Coordinates), func() (any, error) {
			poly, err := polygonValue(val.Coordinates)
			return &poly, err
		})
	case *GeometryPolygon:
		if val == nil {
			return nil
		}
		return ToSDKValue(*val)
	case GeometryMultiPoint:
		return geometrySDK(val.Type, len(val.Coordinates), func() (any, error) {
			line, err := lineValue(val.Coordinates)
			mp := models.GeometryMultiPoint(line)
			return &mp, err
		})
	case *GeometryMultiPoint:
		if val == nil {
			return nil
		}
		return ToSDKValue(*val)
	case GeometryMultiLineString:
		return geometrySDK(val.Type, len(val.Coordinates), func() (any, error) {
			ml := make(models.GeometryMultiLine, len(val.Coordinates))
			for i, lineCoords := range val.Coordinates {
				line, err := lineValue(lineCoords)
				if err != nil {
					return nil, err
				}
				ml[i] = line
			}
			return &ml, nil
		})
	case *GeometryMultiLineString:
		if val == nil {
			return nil
		}
		return ToSDKValue(*val)
	case GeometryMultiPolygon:
		return geometrySDK(val.Type, len(val.Coordinates), func() (any, error) {
			mp := make(models.GeometryMultiPolygon, len(val.Coordinates))
			for i, polyCoords := range val.Coordinates {
				poly, err := polygonValue(polyCoords)
				if err != nil {
					return nil, err
				}
				mp[i] = poly
			}
			return &mp, nil
		})
	case *GeometryMultiPolygon:
		if val == nil {
			return nil
		}
		return ToSDKValue(*val)
	case GeometryCollection:
		return geometrySDK(val.Type, len(val.Geometries), func() (any, error) {
			coll := make(models.GeometryCollection, len(val.Geometries))
			for i, g := range val.Geometries {
				coll[i] = ToSDKValue(g)
				if r, ok := coll[i].(refusedValue); ok {
					return nil, r.err
				}
			}
			return &coll, nil
		})
	case *GeometryCollection:
		if val == nil {
			return nil
		}
		return ToSDKValue(*val)
	case RecordID:
		return recordIDValue(val.RecordID)
	case *RecordID:
		if val == nil {
			return nil
		}
		return recordIDValue(val.RecordID)
	case UUID:
		return uuidValue(val)
	case *UUID:
		if val == nil {
			return nil
		}
		return uuidValue(*val)
	case Decimal:
		return decimalValue(val)
	case *Decimal:
		if val == nil {
			return nil
		}
		return decimalValue(*val)
	case DateTime:
		return datetimeValue(val.Time)
	case *DateTime:
		if val == nil {
			return nil
		}
		return datetimeValue(val.Time)
	case Regex:
		return val.String()
	case *Regex:
		if val == nil {
			return nil
		}
		return val.String()
	case File:
		// The SDK's own models.File is encoded as CBOR tag 55 [bucket, key].
		return models.File{Bucket: val.Bucket, Key: normalizeFileKey(val.Key)}
	case *File:
		if val == nil {
			return nil
		}
		return models.File{Bucket: val.Bucket, Key: normalizeFileKey(val.Key)}
	case time.Duration:
		// SDK v2 would send a SurrealDB duration, but the migrator types
		// time.Duration fields as `int` (nanoseconds), as SDK v1 sent them.
		// Keep that so existing schemas and data stay valid; use types.Duration
		// for a native duration field.
		return int64(val)
	case *time.Duration:
		if val == nil {
			return nil
		}
		return int64(*val)
	case []byte, string, bool, nil:
		return v
	}
	if dv, ok, err := ResolveValuer(v); ok {
		if err != nil {
			// A Valuer that fails fails the statement, as with database/sql.
			return refusedValue{err: fmt.Errorf("surrealdb: %T.Value: %w", v, err)}
		}
		if _, again := dv.(driver.Valuer); again {
			return toSDKComposite(dv)
		}
		return ToSDKValue(dv)
	}
	return toSDKComposite(v)
}

// pointSDK converts a point; one without coordinates (the zero value) is NULL.
func pointSDK(p GeometryPoint) any {
	if len(p.Coordinates) == 0 && p.Type == "" {
		return nil
	}
	pt, err := pointValue(p.Coordinates)
	if err != nil {
		return refusedValue{err: err}
	}
	return &pt
}

// geometrySDK converts a geometry with build; the zero value (no type and no
// coordinates) is NULL, as for points.
func geometrySDK(typ string, n int, build func() (any, error)) any {
	if typ == "" && n == 0 {
		return nil
	}
	g, err := build()
	if err != nil {
		return refusedValue{err: err}
	}
	return g
}

var (
	cborMarshalerType = reflect.TypeOf((*cbor.Marshaler)(nil)).Elem()
	valuerType        = reflect.TypeOf((*driver.Valuer)(nil)).Elem()
	driverTypesPkg    = reflect.TypeOf(RecordID{}).PkgPath()
)

// ResolveValuer returns the driver.Value of v when v implements driver.Valuer
// (sql.NullString, gorm.DeletedAt, GORM serializer fields, custom Valuers...),
// with ok reporting whether v was resolved. Types that encode themselves for
// SurrealDB are left alone (ok == false): this package's types, the SDK's
// models and anything implementing cbor.Marshaler. A nil pointer resolves to nil.
func ResolveValuer(v interface{}) (value interface{}, ok bool, err error) {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return nil, false, nil
	}
	t := rv.Type()
	if !t.Implements(valuerType) {
		return nil, false, nil
	}
	if t.Implements(cborMarshalerType) || reflect.PointerTo(t).Implements(cborMarshalerType) {
		return nil, false, nil
	}
	base := t
	for base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	if base.PkgPath() == driverTypesPkg || strings.HasPrefix(base.PkgPath(), "github.com/surrealdb/surrealdb.go") {
		return nil, false, nil
	}
	if rv.Kind() == reflect.Pointer && rv.IsNil() {
		return nil, true, nil
	}
	dv, err := v.(driver.Valuer).Value()
	return dv, true, err
}

// toSDKComposite applies ToSDKValue to every element of a map or slice, so
// driver types nested in parameters (a map passed to MERGE, the data map of
// Relate, a slice bound to IN) are converted too, not only top-level values.
//
// Values that encode themselves are left untouched: types implementing
// cbor.Marshaler and the SDK's own models (e.g. models.GeometryLine is a slice,
// and turning it into []any would drop its CBOR tag).
func toSDKComposite(v interface{}) interface{} {
	rv := reflect.ValueOf(v)
	if !rv.IsValid() {
		return v
	}
	t := rv.Type()
	if t.Implements(cborMarshalerType) || reflect.PointerTo(t).Implements(cborMarshalerType) {
		return v
	}
	if strings.HasPrefix(t.PkgPath(), "github.com/surrealdb/surrealdb.go") {
		return v
	}

	switch t.Kind() {
	case reflect.Map:
		if rv.IsNil() {
			return v
		}
		// SurrealDB objects have string keys only; an interface-keyed map
		// (as YAML decoders produce) is fine when every key is a string.
		out := make(map[string]interface{}, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			k := iter.Key()
			for k.Kind() == reflect.Interface && !k.IsNil() {
				k = k.Elem()
			}
			if k.Kind() != reflect.String {
				return refuse("map key %v (%s) is not a string: SurrealDB object keys are strings", iter.Key().Interface(), k.Type())
			}
			out[k.String()] = ToSDKValue(iter.Value().Interface())
		}
		return out
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return v // bytes
		}
		if t.Kind() == reflect.Slice && rv.IsNil() {
			return v
		}
		out := make([]interface{}, rv.Len())
		for i := range out {
			out[i] = ToSDKValue(rv.Index(i).Interface())
		}
		return out
	}
	return v
}
