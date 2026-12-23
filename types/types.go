package types

import (
	"bytes"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

// Duration wraps time.Duration to marshal as SurrealDB duration string (e.g. "1h30m")
type Duration struct {
	time.Duration
}

func (d Duration) MarshalJSON() ([]byte, error) {
	return json.Marshal(d.String())
}

func (d *Duration) UnmarshalJSON(b []byte) error {
	// 1. Try as plain string (e.g. "1h30m", or SurrealQL's "1d2h")
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		parsed, err := parseDurationText(s)
		if err != nil {
			return err
		}
		d.Duration = parsed
		return nil
	}

	// 2. Try as plain number (nanoseconds). Integers are read exactly: a
	// float64 loses nanoseconds past 2^53 ns (about 104 days).
	var n json.Number
	if err := json.Unmarshal(b, &n); err == nil {
		return d.setNanos(n)
	}

	// 3. Try as SDK CustomDuration object: {"Duration":5400000000000}. A zero
	// duration is {"Duration":0}.
	var obj struct {
		Duration *json.Number `json:"Duration"`
	}
	if err := json.Unmarshal(b, &obj); err == nil && obj.Duration != nil {
		return d.setNanos(*obj.Duration)
	}

	return errors.New("invalid duration format")
}

func (d *Duration) setNanos(n json.Number) error {
	if i, err := n.Int64(); err == nil {
		d.Duration = time.Duration(i)
		return nil
	}
	f, err := n.Float64()
	if err != nil || f > math.MaxInt64 || f < math.MinInt64 {
		return fmt.Errorf("invalid duration %s", n)
	}
	d.Duration = time.Duration(f)
	return nil
}

// parseDurationText parses Go's duration text ("1h30m0s") and SurrealQL's,
// which adds the units d, w and y ("1d2h", "1w").
func parseDurationText(s string) (time.Duration, error) {
	if parsed, err := time.ParseDuration(s); err == nil {
		return parsed, nil
	}
	units := []struct {
		name string
		size time.Duration
	}{
		{"ns", time.Nanosecond}, {"us", time.Microsecond}, {"µs", time.Microsecond},
		{"ms", time.Millisecond}, {"s", time.Second}, {"m", time.Minute}, {"h", time.Hour},
		{"d", 24 * time.Hour}, {"w", 7 * 24 * time.Hour}, {"y", 365 * 24 * time.Hour},
	}
	rest := s
	var total time.Duration
	for rest != "" {
		i := 0
		for i < len(rest) && rest[i] >= '0' && rest[i] <= '9' {
			i++
		}
		if i == 0 {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		n, err := strconv.ParseInt(rest[:i], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q: %w", s, err)
		}
		rest = rest[i:]
		matched := false
		// The two-letter units come first, so "ms" is not read as "m".
		for _, unit := range units {
			if strings.HasPrefix(rest, unit.name) {
				if n > int64(math.MaxInt64/unit.size) || total > math.MaxInt64-time.Duration(n)*unit.size {
					return 0, fmt.Errorf("duration %q overflows", s)
				}
				total += time.Duration(n) * unit.size
				rest = rest[len(unit.name):]
				matched = true
				break
			}
		}
		if !matched {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
	}
	if s == "" {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	return total, nil
}

// Value implements driver.Valuer
func (d Duration) Value() (driver.Value, error) {
	return d.String(), nil
}

// Scan implements sql.Scanner
func (d *Duration) Scan(value interface{}) error {
	if value == nil {
		return nil
	}
	switch v := value.(type) {
	case string:
		parsed, err := parseDurationText(v)
		if err != nil {
			return err
		}
		d.Duration = parsed
		return nil
	case []byte:
		// database/sql rows carry SDK values as JSON (see the root package's
		// toDriverValue): {"Duration":n}, a number or a string.
		return d.UnmarshalJSON(v)
	case int64:
		d.Duration = time.Duration(v)
		return nil
	case float64:
		d.Duration = time.Duration(v)
		return nil
	case time.Duration:
		d.Duration = v
		return nil
	case models.CustomDuration:
		d.Duration = v.Duration
		return nil
	case *models.CustomDuration:
		d.Duration = v.Duration
		return nil
	case models.CustomDurationString:
		parsed, err := parseDurationText(string(v))
		if err != nil {
			return err
		}
		d.Duration = parsed
		return nil
	default:
		return fmt.Errorf("invalid duration db value: %T", value)
	}
}

func (Duration) GormDataType() string {
	return "duration"
}

// Geometry types (manual GeoJSON)
// All geometry types implement json.Marshaler/Unmarshaler, sql.Scanner and driver.Valuer.
// The marshal/unmarshal implementations use a type alias to avoid infinite recursion.

// GeometryPoint is a GeoJSON Point (SurrealDB geometry<point>).
type GeometryPoint struct {
	Type        string    `json:"type"`
	Coordinates []float64 `json:"coordinates"`
}

// NewGeometryPoint builds a GeometryPoint from lon, lat.
func NewGeometryPoint(lon, lat float64) GeometryPoint {
	return GeometryPoint{Type: "Point", Coordinates: []float64{lon, lat}}
}

func (GeometryPoint) GormDataType() string { return "geometry(point)" }
func (g GeometryPoint) MarshalJSON() ([]byte, error) {
	type Alias GeometryPoint
	return json.Marshal(Alias(g))
}
func (g *GeometryPoint) UnmarshalJSON(d []byte) error {
	type Alias GeometryPoint
	if err := json.Unmarshal(d, (*Alias)(g)); err == nil && g.Type != "" {
		return nil
	}
	// Fallback to SurrealDB tuple format: [-0.118092, 51.509865]
	var arr []float64
	if err := json.Unmarshal(d, &arr); err == nil && len(arr) == 2 {
		*g = NewGeometryPoint(arr[0], arr[1])
		return nil
	}
	// Fallback to SDK format: {"Longitude":-0.118092,"Latitude":51.509865}
	var sdk struct {
		Longitude float64 `json:"Longitude"`
		Latitude  float64 `json:"Latitude"`
	}
	if err := json.Unmarshal(d, &sdk); err != nil {
		return err
	}
	*g = NewGeometryPoint(sdk.Longitude, sdk.Latitude)
	return nil
}
func (g *GeometryPoint) Scan(v interface{}) error {
	switch val := v.(type) {
	case models.GeometryPoint:
		*g = NewGeometryPoint(val.Longitude, val.Latitude)
		return nil
	case *models.GeometryPoint:
		*g = NewGeometryPoint(val.Longitude, val.Latitude)
		return nil
	}
	return scanGeoJSON(v, g)
}
func (g GeometryPoint) Value() (driver.Value, error) {
	type Alias GeometryPoint
	return json.Marshal(Alias(g))
}

// GeometryLineString is a GeoJSON LineString (SurrealDB geometry<line>).
type GeometryLineString struct {
	Type        string      `json:"type"`
	Coordinates [][]float64 `json:"coordinates"`
}

// NewGeometryLineString builds a GeometryLineString from [lon, lat] positions.
func NewGeometryLineString(coords [][]float64) GeometryLineString {
	return GeometryLineString{Type: "LineString", Coordinates: coords}
}

func (GeometryLineString) GormDataType() string { return "geometry(linestring)" }
func (g GeometryLineString) MarshalJSON() ([]byte, error) {
	type Alias GeometryLineString
	return json.Marshal(Alias(g))
}
func (g *GeometryLineString) UnmarshalJSON(d []byte) error {
	type Alias GeometryLineString
	if err := json.Unmarshal(d, (*Alias)(g)); err == nil && g.Type != "" {
		return nil
	}
	var sdk []struct {
		Longitude float64 `json:"Longitude"`
		Latitude  float64 `json:"Latitude"`
	}
	if err := json.Unmarshal(d, &sdk); err != nil {
		return err
	}
	coords := make([][]float64, len(sdk))
	for i, p := range sdk {
		coords[i] = []float64{p.Longitude, p.Latitude}
	}
	*g = GeometryLineString{Type: "LineString", Coordinates: coords}
	return nil
}
func (g *GeometryLineString) Scan(v interface{}) error {
	switch val := v.(type) {
	case models.GeometryLine:
		coords := make([][]float64, len(val))
		for i, p := range val {
			coords[i] = []float64{p.Longitude, p.Latitude}
		}
		*g = GeometryLineString{Type: "LineString", Coordinates: coords}
		return nil
	case *models.GeometryLine:
		coords := make([][]float64, len(*val))
		for i, p := range *val {
			coords[i] = []float64{p.Longitude, p.Latitude}
		}
		*g = GeometryLineString{Type: "LineString", Coordinates: coords}
		return nil
	}
	return scanGeoJSON(v, g)
}
func (g GeometryLineString) Value() (driver.Value, error) {
	type Alias GeometryLineString
	return json.Marshal(Alias(g))
}

// GeometryPolygon is a GeoJSON Polygon (SurrealDB geometry<polygon>).
type GeometryPolygon struct {
	Type        string        `json:"type"`
	Coordinates [][][]float64 `json:"coordinates"`
}

// NewGeometryPolygon builds a GeometryPolygon from linear rings; the first is the exterior ring.
func NewGeometryPolygon(coords [][][]float64) GeometryPolygon {
	return GeometryPolygon{Type: "Polygon", Coordinates: coords}
}

func (GeometryPolygon) GormDataType() string { return "geometry(polygon)" }
func (g GeometryPolygon) MarshalJSON() ([]byte, error) {
	type Alias GeometryPolygon
	return json.Marshal(Alias(g))
}
func (g *GeometryPolygon) UnmarshalJSON(d []byte) error {
	type Alias GeometryPolygon
	if err := json.Unmarshal(d, (*Alias)(g)); err == nil && g.Type != "" {
		return nil
	}
	var sdk [][]struct {
		Longitude float64 `json:"Longitude"`
		Latitude  float64 `json:"Latitude"`
	}
	if err := json.Unmarshal(d, &sdk); err != nil {
		return err
	}
	coords := make([][][]float64, len(sdk))
	for i, line := range sdk {
		coords[i] = make([][]float64, len(line))
		for j, p := range line {
			coords[i][j] = []float64{p.Longitude, p.Latitude}
		}
	}
	*g = GeometryPolygon{Type: "Polygon", Coordinates: coords}
	return nil
}
func (g *GeometryPolygon) Scan(v interface{}) error {
	switch val := v.(type) {
	case models.GeometryPolygon:
		coords := make([][][]float64, len(val))
		for i, ring := range val {
			coords[i] = make([][]float64, len(ring))
			for j, p := range ring {
				coords[i][j] = []float64{p.Longitude, p.Latitude}
			}
		}
		*g = GeometryPolygon{Type: "Polygon", Coordinates: coords}
		return nil
	case *models.GeometryPolygon:
		coords := make([][][]float64, len(*val))
		for i, ring := range *val {
			coords[i] = make([][]float64, len(ring))
			for j, p := range ring {
				coords[i][j] = []float64{p.Longitude, p.Latitude}
			}
		}
		*g = GeometryPolygon{Type: "Polygon", Coordinates: coords}
		return nil
	}
	return scanGeoJSON(v, g)
}
func (g GeometryPolygon) Value() (driver.Value, error) {
	type Alias GeometryPolygon
	return json.Marshal(Alias(g))
}

// GeometryMultiPoint is a GeoJSON MultiPoint (SurrealDB geometry<multipoint>).
type GeometryMultiPoint struct {
	Type        string      `json:"type"`
	Coordinates [][]float64 `json:"coordinates"`
}

// NewGeometryMultiPoint builds a GeometryMultiPoint from [lon, lat] positions.
func NewGeometryMultiPoint(coords [][]float64) GeometryMultiPoint {
	return GeometryMultiPoint{Type: "MultiPoint", Coordinates: coords}
}

func (GeometryMultiPoint) GormDataType() string { return "geometry(multipoint)" }
func (g GeometryMultiPoint) MarshalJSON() ([]byte, error) {
	type Alias GeometryMultiPoint
	return json.Marshal(Alias(g))
}
func (g *GeometryMultiPoint) UnmarshalJSON(d []byte) error {
	type Alias GeometryMultiPoint
	if err := json.Unmarshal(d, (*Alias)(g)); err == nil && g.Type != "" {
		return nil
	}
	var sdk []struct {
		Longitude float64 `json:"Longitude"`
		Latitude  float64 `json:"Latitude"`
	}
	if err := json.Unmarshal(d, &sdk); err != nil {
		return err
	}
	coords := make([][]float64, len(sdk))
	for i, p := range sdk {
		coords[i] = []float64{p.Longitude, p.Latitude}
	}
	*g = GeometryMultiPoint{Type: "MultiPoint", Coordinates: coords}
	return nil
}
func (g *GeometryMultiPoint) Scan(v interface{}) error {
	switch val := v.(type) {
	case models.GeometryMultiPoint:
		coords := make([][]float64, len(val))
		for i, p := range val {
			coords[i] = []float64{p.Longitude, p.Latitude}
		}
		*g = GeometryMultiPoint{Type: "MultiPoint", Coordinates: coords}
		return nil
	case *models.GeometryMultiPoint:
		coords := make([][]float64, len(*val))
		for i, p := range *val {
			coords[i] = []float64{p.Longitude, p.Latitude}
		}
		*g = GeometryMultiPoint{Type: "MultiPoint", Coordinates: coords}
		return nil
	}
	return scanGeoJSON(v, g)
}
func (g GeometryMultiPoint) Value() (driver.Value, error) {
	type Alias GeometryMultiPoint
	return json.Marshal(Alias(g))
}

// GeometryMultiLineString is a GeoJSON MultiLineString (SurrealDB geometry<multiline>).
type GeometryMultiLineString struct {
	Type        string        `json:"type"`
	Coordinates [][][]float64 `json:"coordinates"`
}

// NewGeometryMultiLineString builds a GeometryMultiLineString from line strings.
func NewGeometryMultiLineString(coords [][][]float64) GeometryMultiLineString {
	return GeometryMultiLineString{Type: "MultiLineString", Coordinates: coords}
}

func (GeometryMultiLineString) GormDataType() string { return "geometry(multilinestring)" }
func (g GeometryMultiLineString) MarshalJSON() ([]byte, error) {
	type Alias GeometryMultiLineString
	return json.Marshal(Alias(g))
}
func (g *GeometryMultiLineString) UnmarshalJSON(d []byte) error {
	type Alias GeometryMultiLineString
	if err := json.Unmarshal(d, (*Alias)(g)); err == nil && g.Type != "" {
		return nil
	}
	var sdk [][]struct {
		Longitude float64 `json:"Longitude"`
		Latitude  float64 `json:"Latitude"`
	}
	if err := json.Unmarshal(d, &sdk); err != nil {
		return err
	}
	coords := make([][][]float64, len(sdk))
	for i, line := range sdk {
		coords[i] = make([][]float64, len(line))
		for j, p := range line {
			coords[i][j] = []float64{p.Longitude, p.Latitude}
		}
	}
	*g = GeometryMultiLineString{Type: "MultiLineString", Coordinates: coords}
	return nil
}
func (g *GeometryMultiLineString) Scan(v interface{}) error {
	switch val := v.(type) {
	case models.GeometryMultiLine:
		coords := make([][][]float64, len(val))
		for i, line := range val {
			lineCoords := make([][]float64, len(line))
			for j, p := range line {
				lineCoords[j] = []float64{p.Longitude, p.Latitude}
			}
			coords[i] = lineCoords
		}
		*g = GeometryMultiLineString{Type: "MultiLineString", Coordinates: coords}
		return nil
	case *models.GeometryMultiLine:
		coords := make([][][]float64, len(*val))
		for i, line := range *val {
			lineCoords := make([][]float64, len(line))
			for j, p := range line {
				lineCoords[j] = []float64{p.Longitude, p.Latitude}
			}
			coords[i] = lineCoords
		}
		*g = GeometryMultiLineString{Type: "MultiLineString", Coordinates: coords}
		return nil
	}
	return scanGeoJSON(v, g)
}
func (g GeometryMultiLineString) Value() (driver.Value, error) {
	type Alias GeometryMultiLineString
	return json.Marshal(Alias(g))
}

// GeometryMultiPolygon is a GeoJSON MultiPolygon (SurrealDB geometry<multipolygon>).
type GeometryMultiPolygon struct {
	Type        string          `json:"type"`
	Coordinates [][][][]float64 `json:"coordinates"`
}

// NewGeometryMultiPolygon builds a GeometryMultiPolygon from polygons.
func NewGeometryMultiPolygon(coords [][][][]float64) GeometryMultiPolygon {
	return GeometryMultiPolygon{Type: "MultiPolygon", Coordinates: coords}
}

func (GeometryMultiPolygon) GormDataType() string { return "geometry(multipolygon)" }
func (g GeometryMultiPolygon) MarshalJSON() ([]byte, error) {
	type Alias GeometryMultiPolygon
	return json.Marshal(Alias(g))
}
func (g *GeometryMultiPolygon) UnmarshalJSON(d []byte) error {
	type Alias GeometryMultiPolygon
	if err := json.Unmarshal(d, (*Alias)(g)); err == nil && g.Type != "" {
		return nil
	}
	var sdk [][][]struct {
		Longitude float64 `json:"Longitude"`
		Latitude  float64 `json:"Latitude"`
	}
	if err := json.Unmarshal(d, &sdk); err != nil {
		return err
	}
	coords := make([][][][]float64, len(sdk))
	for i, polygon := range sdk {
		coords[i] = make([][][]float64, len(polygon))
		for j, line := range polygon {
			coords[i][j] = make([][]float64, len(line))
			for k, p := range line {
				coords[i][j][k] = []float64{p.Longitude, p.Latitude}
			}
		}
	}
	*g = GeometryMultiPolygon{Type: "MultiPolygon", Coordinates: coords}
	return nil
}
func (g *GeometryMultiPolygon) Scan(v interface{}) error {
	switch val := v.(type) {
	case models.GeometryMultiPolygon:
		coords := make([][][][]float64, len(val))
		for i, polygon := range val {
			polyCoords := make([][][]float64, len(polygon))
			for j, line := range polygon {
				lineCoords := make([][]float64, len(line))
				for k, p := range line {
					lineCoords[k] = []float64{p.Longitude, p.Latitude}
				}
				polyCoords[j] = lineCoords
			}
			coords[i] = polyCoords
		}
		*g = GeometryMultiPolygon{Type: "MultiPolygon", Coordinates: coords}
		return nil
	case *models.GeometryMultiPolygon:
		coords := make([][][][]float64, len(*val))
		for i, polygon := range *val {
			polyCoords := make([][][]float64, len(polygon))
			for j, line := range polygon {
				lineCoords := make([][]float64, len(line))
				for k, p := range line {
					lineCoords[k] = []float64{p.Longitude, p.Latitude}
				}
				polyCoords[j] = lineCoords
			}
			coords[i] = polyCoords
		}
		*g = GeometryMultiPolygon{Type: "MultiPolygon", Coordinates: coords}
		return nil
	}
	return scanGeoJSON(v, g)
}
func (g GeometryMultiPolygon) Value() (driver.Value, error) {
	type Alias GeometryMultiPolygon
	return json.Marshal(Alias(g))
}

// GeometryCollection is a GeoJSON GeometryCollection (SurrealDB geometry<collection>).
type GeometryCollection struct {
	Type       string        `json:"type"`
	Geometries []interface{} `json:"geometries"`
}

// NewGeometryCollection builds a GeometryCollection from Geometry* values.
func NewGeometryCollection(geoms []interface{}) GeometryCollection {
	return GeometryCollection{Type: "GeometryCollection", Geometries: geoms}
}

func (GeometryCollection) GormDataType() string { return "geometry(collection)" }
func (g GeometryCollection) MarshalJSON() ([]byte, error) {
	type Alias GeometryCollection
	return json.Marshal(Alias(g))
}
func (g *GeometryCollection) UnmarshalJSON(d []byte) error {
	type Alias GeometryCollection
	if err := json.Unmarshal(d, (*Alias)(g)); err != nil {
		// Fallback to SDK format: raw array of geometry objects
		var raw []json.RawMessage
		if err := json.Unmarshal(d, &raw); err != nil {
			return err
		}
		geoms := make([]interface{}, len(raw))
		for i, item := range raw {
			geom, err := geometryFromJSON(item)
			if err != nil {
				return err
			}
			geoms[i] = geom
		}
		*g = GeometryCollection{Type: "GeometryCollection", Geometries: geoms}
		return nil
	}
	// Post-process: turn the members (GeoJSON objects or [x, y] tuples) into
	// the driver's geometry types.
	for i, geom := range g.Geometries {
		b, err := json.Marshal(geom)
		if err != nil {
			return err
		}
		typed, err := geometryFromJSON(b)
		if err != nil {
			return err
		}
		g.Geometries[i] = typed
	}
	return nil
}

// geometryFromJSON reads one member of a geometry collection: a GeoJSON
// geometry, an [x, y] tuple, or the JSON of the SDK's models (a point is
// {"Longitude":x,"Latitude":y}, a line an array of points, and so on).
// The SDK forms of a line and a multipoint (and of a polygon and a
// multiline) look the same in JSON; they read as a line (and a polygon).
func geometryFromJSON(item []byte) (interface{}, error) {
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(item, &head) == nil && head.Type != "" {
		var dst interface{}
		switch head.Type {
		case "Point":
			dst = &GeometryPoint{}
		case "LineString":
			dst = &GeometryLineString{}
		case "Polygon":
			dst = &GeometryPolygon{}
		case "MultiPoint":
			dst = &GeometryMultiPoint{}
		case "MultiLineString":
			dst = &GeometryMultiLineString{}
		case "MultiPolygon":
			dst = &GeometryMultiPolygon{}
		case "GeometryCollection":
			dst = &GeometryCollection{}
		default:
			return nil, fmt.Errorf("unknown geometry type %q", head.Type)
		}
		if err := json.Unmarshal(item, dst); err != nil {
			return nil, err
		}
		return reflect.ValueOf(dst).Elem().Interface(), nil
	}
	var p GeometryPoint
	if bytes.HasPrefix(bytes.TrimSpace(item), []byte("{")) {
		if err := p.UnmarshalJSON(item); err != nil {
			return nil, err
		}
		return p, nil
	}
	var tuple []float64
	if json.Unmarshal(item, &tuple) == nil && len(tuple) == 2 {
		return NewGeometryPoint(tuple[0], tuple[1]), nil
	}
	switch jsonArrayDepth(item) {
	case 1:
		var line GeometryLineString
		err := line.UnmarshalJSON(item)
		return line, err
	case 2:
		var poly GeometryPolygon
		err := poly.UnmarshalJSON(item)
		return poly, err
	case 3:
		var mp GeometryMultiPolygon
		err := mp.UnmarshalJSON(item)
		return mp, err
	}
	return nil, fmt.Errorf("cannot read geometry %s", item)
}

// jsonArrayDepth counts the '[' before the first '{' of a JSON value.
func jsonArrayDepth(b []byte) int {
	depth := 0
	for _, c := range b {
		switch c {
		case '[':
			depth++
		case '{':
			return depth
		case ' ', '\t', '\n', '\r':
		default:
			return 0
		}
	}
	return 0
}
func (g *GeometryCollection) Scan(v interface{}) error {
	switch val := v.(type) {
	case models.GeometryCollection:
		geoms := make([]interface{}, len(val))
		for i, item := range val {
			switch geom := item.(type) {
			case models.GeometryPoint:
				p := NewGeometryPoint(geom.Longitude, geom.Latitude)
				geoms[i] = p
			case models.GeometryLine:
				line := GeometryLineString{Type: "LineString"}
				for _, p := range geom {
					line.Coordinates = append(line.Coordinates, []float64{p.Longitude, p.Latitude})
				}
				geoms[i] = line
			case models.GeometryPolygon:
				poly := GeometryPolygon{Type: "Polygon"}
				for _, line := range geom {
					lineCoords := make([][]float64, len(line))
					for j, p := range line {
						lineCoords[j] = []float64{p.Longitude, p.Latitude}
					}
					poly.Coordinates = append(poly.Coordinates, lineCoords)
				}
				geoms[i] = poly
			case models.GeometryMultiPoint:
				mp := GeometryMultiPoint{Type: "MultiPoint"}
				for _, p := range geom {
					mp.Coordinates = append(mp.Coordinates, []float64{p.Longitude, p.Latitude})
				}
				geoms[i] = mp
			case models.GeometryMultiLine:
				ml := GeometryMultiLineString{Type: "MultiLineString"}
				for _, line := range geom {
					lineCoords := make([][]float64, len(line))
					for j, p := range line {
						lineCoords[j] = []float64{p.Longitude, p.Latitude}
					}
					ml.Coordinates = append(ml.Coordinates, lineCoords)
				}
				geoms[i] = ml
			case models.GeometryMultiPolygon:
				mpoly := GeometryMultiPolygon{Type: "MultiPolygon"}
				for _, polygon := range geom {
					polyCoords := make([][][]float64, len(polygon))
					for j, line := range polygon {
						lineCoords := make([][]float64, len(line))
						for k, p := range line {
							lineCoords[k] = []float64{p.Longitude, p.Latitude}
						}
						polyCoords[j] = lineCoords
					}
					mpoly.Coordinates = append(mpoly.Coordinates, polyCoords)
				}
				geoms[i] = mpoly
			default:
				geoms[i] = item
			}
		}
		*g = GeometryCollection{Type: "GeometryCollection", Geometries: geoms}
		return nil
	case *models.GeometryCollection:
		return g.Scan(*val)
	}
	return scanGeoJSON(v, g)
}
func (g GeometryCollection) Value() (driver.Value, error) {
	type Alias GeometryCollection
	return json.Marshal(Alias(g))
}

// scanGeoJSON scans a driver value ([]byte, string, or map) into a geometry struct.
func scanGeoJSON(value interface{}, dst interface{}) error {
	var data []byte
	switch v := value.(type) {
	case []byte:
		data = v
	case string:
		data = []byte(v)
	case map[string]interface{}:
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		data = b
	default:
		return fmt.Errorf("cannot scan %T into geometry type", value)
	}
	return json.Unmarshal(data, dst)
}

// Bytes - Custom type needed for native storage
type Bytes []byte

func (b Bytes) MarshalJSON() ([]byte, error) {
	if b == nil {
		return []byte("null"), nil
	}
	ints := make([]int, len(b))
	for i, v := range b {
		ints[i] = int(v)
	}
	return json.Marshal(ints)
}

func (b *Bytes) UnmarshalJSON(data []byte) error {
	var v interface{}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	switch val := v.(type) {
	case string:
		decoded, err := base64.StdEncoding.DecodeString(val)
		if err != nil {
			*b = []byte(val)
		} else {
			*b = decoded
		}
	case []interface{}:
		bytes := make([]byte, len(val))
		for i, item := range val {
			if num, ok := item.(float64); ok {
				bytes[i] = byte(num)
			}
		}
		*b = bytes
	}
	return nil
}

func (Bytes) GormDataType() string {
	return "bytes"
}

func (b *Bytes) Scan(value interface{}) error {
	switch v := value.(type) {
	case []byte:
		*b = Bytes(v)
	case string:
		// SurrealDB may store bytes as base64 string
		decoded, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			// fallback: treat as raw string
			*b = Bytes(v)
			return nil
		}
		*b = Bytes(decoded)
	case []interface{}:
		bytes := make([]byte, len(v))
		for i, item := range v {
			switch num := item.(type) {
			case float64:
				bytes[i] = byte(num)
			case int64:
				bytes[i] = byte(num)
			case int:
				bytes[i] = byte(num)
			}
		}
		*b = bytes
	default:
		return errors.New("unsupported scan type for Bytes")
	}
	return nil
}

// Value implements driver.Valuer.
func (b Bytes) Value() (driver.Value, error) {
	return []byte(b), nil
}
