package cborvectors

import (
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
)

// Typed JSON, as spec/README.md of surrealdb-protocol defines it: plain YAML
// scalars, arrays and maps mean what they say; every other SurrealDB value is
// a single-key map whose key starts with "$".

// TypedKey returns the "$" key and payload of a typed JSON value, if m is one.
func TypedKey(m map[string]any) (key string, val any, ok bool) {
	if len(m) != 1 {
		return "", nil, false
	}
	for k, v := range m {
		switch k {
		case "$none", "$int", "$float", "$i8", "$u8", "$i16", "$u16", "$i32", "$u32", "$u64", "$f16", "$f32",
			"$decimal", "$string", "$bytes", "$uuid", "$datetime", "$duration", "$array", "$object", "$set",
			"$table", "$record", "$range", "$file", "$geometry", "$regex",
			"$date", "$time", "$timestamp", "$interval", "$bigdecimal":
			return k, v, true
		}
	}
	return "", nil, false
}

// Kind returns the typed JSON kind of a value: "$datetime" and so on for typed
// values, else "null", "bool", "int", "string", "array" or "object".
func Kind(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return "bool"
	case int:
		return "int"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		if k, _, ok := TypedKey(x); ok {
			return k
		}
		return "object"
	}
	return fmt.Sprintf("%T", v)
}

// Int reads an integer written as a YAML number or a decimal string.
func Int(v any) (*big.Int, error) {
	switch n := v.(type) {
	case int:
		return big.NewInt(int64(n)), nil
	case string:
		i, ok := new(big.Int).SetString(n, 10)
		if !ok {
			return nil, fmt.Errorf("bad integer %q", n)
		}
		return i, nil
	}
	return nil, fmt.Errorf("bad integer %#v", v)
}

// Float reads a float written as a YAML number or one of NaN, Infinity,
// -Infinity and -0.
func Float(v any) (float64, error) {
	switch n := v.(type) {
	case int:
		return float64(n), nil
	case float64:
		return n, nil
	case string:
		switch n {
		case "NaN":
			return math.NaN(), nil
		case "Infinity":
			return math.Inf(1), nil
		case "-Infinity":
			return math.Inf(-1), nil
		case "-0":
			return math.Copysign(0, -1), nil
		}
		return strconv.ParseFloat(n, 64)
	}
	return 0, fmt.Errorf("bad float %#v", v)
}

// SameFloat compares floats so that NaN equals NaN and -0 differs from 0.
func SameFloat(a, b float64) bool {
	if math.IsNaN(a) || math.IsNaN(b) {
		return math.IsNaN(a) && math.IsNaN(b)
	}
	return a == b && math.Signbit(a) == math.Signbit(b)
}

// Datetime parses an RFC 3339 datetime, including years outside 0000-9999
// written with a sign (+262142-12-31T00:00:00Z).
func Datetime(s string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, nil
	}
	sign, rest := 1, s
	switch {
	case strings.HasPrefix(s, "+"):
		rest = s[1:]
	case strings.HasPrefix(s, "-"):
		sign, rest = -1, s[1:]
	}
	yearText, tail, found := strings.Cut(rest, "-")
	year, err := strconv.Atoi(yearText)
	if !found || err != nil {
		return time.Time{}, fmt.Errorf("bad datetime %q", s)
	}
	year *= sign
	standIn := 2001
	if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
		standIn = 2000
	}
	t, err := time.Parse(time.RFC3339Nano, strconv.Itoa(standIn)+"-"+tail)
	if err != nil {
		return time.Time{}, err
	}
	return t.AddDate(year-standIn, 0, 0), nil
}

// Duration reads a typed [seconds, nanoseconds] duration as a time.Duration.
func Duration(val any) (time.Duration, error) {
	pair, ok := val.([]any)
	if !ok || len(pair) != 2 {
		return 0, fmt.Errorf("bad duration %#v", val)
	}
	s, err := Int(pair[0])
	if err != nil {
		return 0, err
	}
	ns, err := Int(pair[1])
	if err != nil {
		return 0, err
	}
	total := new(big.Int).Mul(s, big.NewInt(int64(time.Second)))
	total.Add(total, ns)
	if !total.IsInt64() {
		return 0, fmt.Errorf("duration of %s ns does not fit time.Duration", total)
	}
	return time.Duration(total.Int64()), nil
}

// position reads a [x, y] GeoJSON position.
func position(v any) ([]float64, error) {
	c, ok := v.([]any)
	if !ok || len(c) != 2 {
		return nil, fmt.Errorf("bad position %#v", v)
	}
	x, err := Float(c[0])
	if err != nil {
		return nil, err
	}
	y, err := Float(c[1])
	if err != nil {
		return nil, err
	}
	return []float64{x, y}, nil
}

func positions(v any) ([][]float64, error) {
	items, _ := v.([]any)
	out := make([][]float64, 0, len(items))
	for _, p := range items {
		pos, err := position(p)
		if err != nil {
			return nil, err
		}
		out = append(out, pos)
	}
	return out, nil
}

func rings(v any) ([][][]float64, error) {
	items, _ := v.([]any)
	out := make([][][]float64, 0, len(items))
	for _, r := range items {
		ring, err := positions(r)
		if err != nil {
			return nil, err
		}
		out = append(out, ring)
	}
	return out, nil
}
