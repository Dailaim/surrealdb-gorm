package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/dailaim/surrealdb-gorm/v2/types"
	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

// decodeTyped turns typed JSON (spec/README.md#typed-json) into the Go values
// the driver accepts as query parameters: time.Time, types.Decimal,
// types.RecordID, ... A value the driver has no type for answers Unsupported.
func decodeTyped(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return fromTyped(v)
}

func fromTyped(v any) (any, error) {
	switch x := v.(type) {
	case nil, bool, string:
		return x, nil
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return i, nil
		}
		return x.Float64()
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			c, err := fromTyped(e)
			if err != nil {
				return nil, err
			}
			out[i] = c
		}
		return out, nil
	case map[string]any:
		if len(x) == 1 {
			for k, inner := range x {
				if strings.HasPrefix(k, "$") {
					return fromTag(k, inner)
				}
			}
		}
		out := make(map[string]any, len(x))
		for k, e := range x {
			c, err := fromTyped(e)
			if err != nil {
				return nil, err
			}
			out[k] = c
		}
		return out, nil
	}
	return nil, fmt.Errorf("unexpected JSON value %T", v)
}

func fromTag(tag string, v any) (any, error) {
	switch tag {
	case "$string":
		s, _ := v.(string)
		return s, nil
	case "$array":
		return fromTyped(v)
	case "$object":
		m, _ := v.(map[string]any)
		out := make(map[string]any, len(m))
		for k, e := range m {
			c, err := fromTyped(e)
			if err != nil {
				return nil, err
			}
			out[k] = c
		}
		return out, nil
	case "$int":
		return strconv.ParseInt(fmt.Sprint(v), 10, 64)
	case "$float":
		switch s := fmt.Sprint(v); s {
		case "NaN":
			return math.NaN(), nil
		case "Infinity":
			return math.Inf(1), nil
		case "-Infinity":
			return math.Inf(-1), nil
		default:
			return strconv.ParseFloat(s, 64)
		}
	case "$decimal":
		return types.NewDecimal(fmt.Sprint(v))
	case "$datetime":
		return time.Parse(time.RFC3339Nano, fmt.Sprint(v))
	case "$duration":
		parts, _ := v.([]any)
		if len(parts) != 2 {
			return nil, fmt.Errorf("bad $duration")
		}
		s, err1 := strconv.ParseInt(fmt.Sprint(parts[0]), 10, 64)
		ns, err2 := strconv.ParseInt(fmt.Sprint(parts[1]), 10, 64)
		if err1 != nil || err2 != nil {
			return nil, fmt.Errorf("bad $duration")
		}
		return types.Duration{Duration: time.Duration(s)*time.Second + time.Duration(ns)}, nil
	case "$uuid":
		return types.NewUUID(fmt.Sprint(v)), nil
	case "$bytes":
		return hex.DecodeString(fmt.Sprint(v))
	case "$record":
		m, _ := v.(map[string]any)
		table, _ := m["table"].(string)
		key, err := recordKey(m["key"])
		if err != nil {
			return nil, err
		}
		return types.NewRecordID(table, key), nil
	case "$file":
		m, _ := v.(map[string]any)
		return types.NewFile(fmt.Sprint(m["bucket"]), fmt.Sprint(m["key"])), nil
	case "$geometry":
		return geometry(v)
	}
	return nil, unsupported("the driver has no Go type for %s values", tag)
}

// recordKey converts a record key: int, string, array or object. A uuid or
// range key has no driver type.
func recordKey(v any) (any, error) {
	if m, ok := v.(map[string]any); ok && len(m) == 1 {
		for k := range m {
			if strings.HasPrefix(k, "$") && k != "$int" && k != "$string" {
				return nil, unsupported("the driver has no record id key type for %s", k)
			}
		}
	}
	return fromTyped(v)
}

func geometry(v any) (any, error) {
	b, _ := json.Marshal(v)
	var g struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	}
	if err := json.Unmarshal(b, &g); err != nil {
		return nil, err
	}
	// Coordinates are typed JSON floats ({"$float": x}); flatten them.
	var c any
	if err := json.Unmarshal(g.Coordinates, &c); err != nil {
		return nil, err
	}
	flat, _ := json.Marshal(flattenFloats(c))
	switch g.Type {
	case "Point":
		var p []float64
		if err := json.Unmarshal(flat, &p); err != nil || len(p) != 2 {
			return nil, fmt.Errorf("bad Point")
		}
		return types.NewGeometryPoint(p[0], p[1]), nil
	case "LineString":
		var p [][]float64
		if err := json.Unmarshal(flat, &p); err != nil {
			return nil, err
		}
		return types.NewGeometryLineString(p), nil
	case "Polygon":
		var p [][][]float64
		if err := json.Unmarshal(flat, &p); err != nil {
			return nil, err
		}
		return types.NewGeometryPolygon(p), nil
	}
	return nil, unsupported("the adapter does not map %s geometries", g.Type)
}

func flattenFloats(v any) any {
	switch x := v.(type) {
	case []any:
		for i := range x {
			x[i] = flattenFloats(x[i])
		}
		return x
	case map[string]any:
		if f, ok := x["$float"]; ok && len(x) == 1 {
			return f
		}
	}
	return v
}

// encodeTyped turns a value the driver returned into typed JSON. Rows from
// db.Raw(...).Rows() hold database/sql values (int64, float64, string,
// time.Time, []byte with JSON for nested values); live notifications hold the
// decoded record.
func encodeTyped(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case bool, string:
		return x
	case int:
		return encodeInt(int64(x))
	case int8:
		return encodeInt(int64(x))
	case int16:
		return encodeInt(int64(x))
	case int32:
		return encodeInt(int64(x))
	case int64:
		return encodeInt(x)
	case uint:
		return encodeUint(uint64(x))
	case uint8:
		return encodeUint(uint64(x))
	case uint16:
		return encodeUint(uint64(x))
	case uint32:
		return encodeUint(uint64(x))
	case uint64:
		return encodeUint(x)
	case float32:
		return encodeFloat(float64(x))
	case float64:
		return encodeFloat(x)
	case json.Number:
		if i, err := x.Int64(); err == nil {
			return encodeInt(i)
		}
		f, _ := x.Float64()
		return encodeFloat(f)
	case time.Time:
		return map[string]any{"$datetime": formatTime(x)}
	case []byte:
		// Nested values (objects, arrays, records...) reach database/sql as
		// JSON text; anything else is bytes.
		dec := json.NewDecoder(bytes.NewReader(x))
		dec.UseNumber()
		var j any
		if err := dec.Decode(&j); err == nil && !dec.More() {
			return encodeTyped(j)
		}
		return map[string]any{"$bytes": hex.EncodeToString(x)}
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = encodeTyped(e)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = encodeTyped(e)
		}
		return out
	// SDK values inside live notification records.
	case models.RecordID:
		return map[string]any{"$record": map[string]any{"table": x.Table, "key": encodeTyped(x.ID)}}
	case *models.RecordID:
		if x == nil {
			return nil
		}
		return encodeTyped(*x)
	case models.CustomDateTime:
		return map[string]any{"$datetime": formatTime(x.Time)}
	case *models.CustomDateTime:
		if x == nil {
			return nil
		}
		return encodeTyped(*x)
	case models.UUID:
		return map[string]any{"$uuid": x.String()}
	case *models.UUID:
		if x == nil {
			return nil
		}
		return encodeTyped(*x)
	case models.Table:
		return map[string]any{"$table": string(x)}
	case models.CustomNil:
		return map[string]any{"$none": nil}
	case models.DecimalString:
		return map[string]any{"$decimal": string(x)}
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		out := make([]any, rv.Len())
		for i := range out {
			out[i] = encodeTyped(rv.Index(i).Interface())
		}
		return out
	case reflect.Map:
		out := map[string]any{}
		for _, k := range rv.MapKeys() {
			out[fmt.Sprint(k.Interface())] = encodeTyped(rv.MapIndex(k).Interface())
		}
		return out
	case reflect.Pointer:
		if rv.IsNil() {
			return nil
		}
		return encodeTyped(rv.Elem().Interface())
	}
	return fmt.Sprint(v)
}

func encodeInt(i int64) any {
	if i > 1<<53 || i < -(1<<53) {
		return map[string]any{"$int": strconv.FormatInt(i, 10)}
	}
	return i
}

func encodeUint(u uint64) any {
	if u > 1<<53 {
		return map[string]any{"$int": strconv.FormatUint(u, 10)}
	}
	return u
}

func encodeFloat(f float64) any {
	switch {
	case math.IsNaN(f):
		return map[string]any{"$float": "NaN"}
	case math.IsInf(f, 1):
		return map[string]any{"$float": "Infinity"}
	case math.IsInf(f, -1):
		return map[string]any{"$float": "-Infinity"}
	case f == 0 && math.Signbit(f):
		return map[string]any{"$float": "-0"}
	}
	return map[string]any{"$float": f}
}

func formatTime(t time.Time) string {
	t = t.UTC()
	if t.Nanosecond() == 0 {
		return t.Format("2006-01-02T15:04:05Z")
	}
	return t.Format("2006-01-02T15:04:05.000000000Z")
}

// splitStatements splits SurrealQL text on the top-level semicolons, outside
// strings, identifiers, comments and brackets.
func splitStatements(sql string) []string {
	var out []string
	depth := 0
	start := 0
	flush := func(end int) {
		if s := strings.TrimSpace(sql[start:end]); s != "" {
			out = append(out, s)
		}
	}
	for i := 0; i < len(sql); i++ {
		c := sql[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			j := i + 1
			for j < len(sql) && sql[j] != c {
				if sql[j] == '\\' {
					j++
				}
				j++
			}
			i = j
		case strings.HasPrefix(sql[i:], "⟨"):
			if k := strings.Index(sql[i:], "⟩"); k >= 0 {
				i += k + len("⟩") - 1
			}
		case c == '-' && strings.HasPrefix(sql[i:], "--"), c == '#',
			c == '/' && strings.HasPrefix(sql[i:], "//"):
			if k := strings.IndexByte(sql[i:], '\n'); k >= 0 {
				i += k
			} else {
				i = len(sql)
			}
		case c == '/' && strings.HasPrefix(sql[i:], "/*"):
			if k := strings.Index(sql[i+2:], "*/"); k >= 0 {
				i += k + 3
			} else {
				i = len(sql)
			}
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
		case c == ';' && depth == 0:
			flush(i)
			start = i + 1
		}
	}
	if start < len(sql) {
		flush(len(sql))
	}
	return out
}
