// Package types holds the Go types for SurrealDB values that have no direct
// Go/SQL equivalent, so they round-trip through GORM and the CBOR protocol:
//
//   - RecordID: a record id (table + id). Build it with NewRecordID,
//     ParseRecordID or MustRecordID; never format "table:id" by hand.
//   - Link[T] and SliceLink[T]: record<T> and array<record<T>> references.
//     Link.ID is the id; Link.Data is filled when the link is fetched
//     (db.Preload).
//   - DateTime, Duration, Decimal, UUID, Bytes, Regex: native datetime,
//     duration, decimal, uuid, bytes and regex values. A plain time.Duration
//     is stored as int nanoseconds; use Duration for a duration field.
//   - GeometryPoint, GeometryLineString, GeometryPolygon, GeometryMultiPoint,
//     GeometryMultiLineString, GeometryMultiPolygon, GeometryCollection: GeoJSON
//     geometries, each with a NewGeometryX constructor.
//   - File: a pointer to a file in a bucket (f"bucket:/key").
//
// ToInt64, ToFloat64 and ToUint64 coerce numbers read into map[string]any,
// whose Go type depends on how SurrealDB encoded them.
package types
