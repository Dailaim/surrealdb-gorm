package types

import (
	"database/sql/driver"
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
func ToSDKValue(v interface{}) interface{} {
	switch val := v.(type) {
	case time.Time:
		return &models.CustomDateTime{Time: val}
	case *time.Time:
		if val == nil {
			return nil
		}
		return &models.CustomDateTime{Time: *val}
	case DeletedAt:
		if val.Valid {
			return &models.CustomDateTime{Time: val.Time}
		}
		return &models.CustomNil{}
	case *DeletedAt:
		if val == nil || !val.Valid {
			return &models.CustomNil{}
		}
		return &models.CustomDateTime{Time: val.Time}
	case Duration:
		return &models.CustomDuration{Duration: val.Duration}
	case *Duration:
		if val == nil {
			return nil
		}
		return &models.CustomDuration{Duration: val.Duration}
	case GeometryPoint:
		if len(val.Coordinates) == 2 {
			return &models.GeometryPoint{Longitude: val.Coordinates[0], Latitude: val.Coordinates[1]}
		}
		return nil
	case *GeometryPoint:
		if val == nil || len(val.Coordinates) != 2 {
			return nil
		}
		return &models.GeometryPoint{Longitude: val.Coordinates[0], Latitude: val.Coordinates[1]}
	case GeometryLineString:
		line := make(models.GeometryLine, len(val.Coordinates))
		for i, c := range val.Coordinates {
			if len(c) == 2 {
				line[i] = models.GeometryPoint{Longitude: c[0], Latitude: c[1]}
			}
		}
		return &line
	case *GeometryLineString:
		if val == nil {
			return nil
		}
		line := make(models.GeometryLine, len(val.Coordinates))
		for i, c := range val.Coordinates {
			if len(c) == 2 {
				line[i] = models.GeometryPoint{Longitude: c[0], Latitude: c[1]}
			}
		}
		return &line
	case GeometryPolygon:
		poly := make(models.GeometryPolygon, len(val.Coordinates))
		for i, ring := range val.Coordinates {
			line := make(models.GeometryLine, len(ring))
			for j, c := range ring {
				if len(c) == 2 {
					line[j] = models.GeometryPoint{Longitude: c[0], Latitude: c[1]}
				}
			}
			poly[i] = line
		}
		return &poly
	case *GeometryPolygon:
		if val == nil {
			return nil
		}
		poly := make(models.GeometryPolygon, len(val.Coordinates))
		for i, ring := range val.Coordinates {
			line := make(models.GeometryLine, len(ring))
			for j, c := range ring {
				if len(c) == 2 {
					line[j] = models.GeometryPoint{Longitude: c[0], Latitude: c[1]}
				}
			}
			poly[i] = line
		}
		return &poly
	case GeometryMultiPoint:
		mp := make(models.GeometryMultiPoint, len(val.Coordinates))
		for i, c := range val.Coordinates {
			if len(c) == 2 {
				mp[i] = models.GeometryPoint{Longitude: c[0], Latitude: c[1]}
			}
		}
		return &mp
	case *GeometryMultiPoint:
		if val == nil {
			return nil
		}
		mp := make(models.GeometryMultiPoint, len(val.Coordinates))
		for i, c := range val.Coordinates {
			if len(c) == 2 {
				mp[i] = models.GeometryPoint{Longitude: c[0], Latitude: c[1]}
			}
		}
		return &mp
	case GeometryMultiLineString:
		ml := make(models.GeometryMultiLine, len(val.Coordinates))
		for i, lineCoords := range val.Coordinates {
			line := make(models.GeometryLine, len(lineCoords))
			for j, c := range lineCoords {
				if len(c) == 2 {
					line[j] = models.GeometryPoint{Longitude: c[0], Latitude: c[1]}
				}
			}
			ml[i] = line
		}
		return &ml
	case *GeometryMultiLineString:
		if val == nil {
			return nil
		}
		ml := make(models.GeometryMultiLine, len(val.Coordinates))
		for i, lineCoords := range val.Coordinates {
			line := make(models.GeometryLine, len(lineCoords))
			for j, c := range lineCoords {
				if len(c) == 2 {
					line[j] = models.GeometryPoint{Longitude: c[0], Latitude: c[1]}
				}
			}
			ml[i] = line
		}
		return &ml
	case GeometryMultiPolygon:
		mp := make(models.GeometryMultiPolygon, len(val.Coordinates))
		for i, polyCoords := range val.Coordinates {
			poly := make(models.GeometryPolygon, len(polyCoords))
			for j, ring := range polyCoords {
				line := make(models.GeometryLine, len(ring))
				for k, c := range ring {
					if len(c) == 2 {
						line[k] = models.GeometryPoint{Longitude: c[0], Latitude: c[1]}
					}
				}
				poly[j] = line
			}
			mp[i] = poly
		}
		return &mp
	case *GeometryMultiPolygon:
		if val == nil {
			return nil
		}
		mp := make(models.GeometryMultiPolygon, len(val.Coordinates))
		for i, polyCoords := range val.Coordinates {
			poly := make(models.GeometryPolygon, len(polyCoords))
			for j, ring := range polyCoords {
				line := make(models.GeometryLine, len(ring))
				for k, c := range ring {
					if len(c) == 2 {
						line[k] = models.GeometryPoint{Longitude: c[0], Latitude: c[1]}
					}
				}
				poly[j] = line
			}
			mp[i] = poly
		}
		return &mp
	case GeometryCollection:
		coll := make(models.GeometryCollection, len(val.Geometries))
		for i, g := range val.Geometries {
			coll[i] = ToSDKValue(g)
		}
		return &coll
	case *GeometryCollection:
		if val == nil {
			return nil
		}
		coll := make(models.GeometryCollection, len(val.Geometries))
		for i, g := range val.Geometries {
			coll[i] = ToSDKValue(g)
		}
		return &coll
	case RecordID:
		return &val.RecordID
	case *RecordID:
		if val == nil {
			return nil
		}
		return &val.RecordID
	case UUID:
		return val.String
	case *UUID:
		if val == nil {
			return nil
		}
		return val.String
	case Decimal:
		// DecimalString is encoded by the SDK as CBOR tag 10 (decimal). A plain
		// string would be stored as a string and rejected by `decimal` fields.
		return models.DecimalString(val.String())
	case *Decimal:
		if val == nil {
			return nil
		}
		return models.DecimalString(val.String())
	case DateTime:
		return &models.CustomDateTime{Time: val.Time}
	case *DateTime:
		if val == nil {
			return nil
		}
		return &models.CustomDateTime{Time: val.Time}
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
			return nil
		}
		if _, again := dv.(driver.Valuer); again {
			return toSDKComposite(dv)
		}
		return ToSDKValue(dv)
	}
	return toSDKComposite(v)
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
		if t.Key().Kind() != reflect.String || rv.IsNil() {
			return v
		}
		out := make(map[string]interface{}, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			out[iter.Key().String()] = ToSDKValue(iter.Value().Interface())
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
