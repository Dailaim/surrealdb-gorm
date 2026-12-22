package types

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// stringLikeToFloat64 tries to parse a string-like value (including SurrealDB
// DecimalString and similar custom string types) into a float64.
func stringLikeToFloat64(v interface{}) (float64, error) {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.String {
		s := rv.String()
		// Strip SurrealDB suffixes like 'dec' or 'f' before parsing
		clean := strings.TrimSuffix(strings.TrimSuffix(s, "dec"), "f")
		if f, err := strconv.ParseFloat(clean, 64); err == nil {
			return f, nil
		}
		return 0, fmt.Errorf("cannot convert string-like %q to float64", s)
	}
	return 0, fmt.Errorf("cannot convert %T to float64", v)
}

// stringLikeToInt64 tries to parse a string-like value into an int64.
func stringLikeToInt64(v interface{}) (int64, error) {
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.String {
		s := rv.String()
		if i, err := strconv.ParseInt(s, 10, 64); err == nil {
			return i, nil
		}
		return 0, fmt.Errorf("cannot convert string-like %q to int64", s)
	}
	return 0, fmt.Errorf("cannot convert %T to int64", v)
}

// ToFloat64 coerces a SurrealDB numeric value (which may come back as float64,
// int64, uint64, json.Number, or DecimalString) into a Go float64.
func ToFloat64(v interface{}) (float64, error) {
	switch n := v.(type) {
	case float64:
		return n, nil
	case float32:
		return float64(n), nil
	case int:
		return float64(n), nil
	case int8:
		return float64(n), nil
	case int16:
		return float64(n), nil
	case int32:
		return float64(n), nil
	case int64:
		return float64(n), nil
	case uint:
		return float64(n), nil
	case uint8:
		return float64(n), nil
	case uint16:
		return float64(n), nil
	case uint32:
		return float64(n), nil
	case uint64:
		return float64(n), nil
	case json.Number:
		f, err := n.Float64()
		if err != nil {
			return 0, err
		}
		return f, nil
	case string:
		return stringLikeToFloat64(n)
	default:
		// Handles custom string types like sdkModels.DecimalString
		if f, err := stringLikeToFloat64(v); err == nil {
			return f, nil
		}
		return 0, fmt.Errorf("cannot convert %T to float64", v)
	}
}

// ToInt64 coerces a SurrealDB numeric value into a Go int64.
func ToInt64(v interface{}) (int64, error) {
	switch n := v.(type) {
	case float64:
		return int64(n), nil
	case float32:
		return int64(n), nil
	case int:
		return int64(n), nil
	case int8:
		return int64(n), nil
	case int16:
		return int64(n), nil
	case int32:
		return int64(n), nil
	case int64:
		return n, nil
	case uint:
		return int64(n), nil
	case uint8:
		return int64(n), nil
	case uint16:
		return int64(n), nil
	case uint32:
		return int64(n), nil
	case uint64:
		return int64(n), nil
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, err
		}
		return i, nil
	case string:
		return stringLikeToInt64(n)
	default:
		// Handles custom string types like sdkModels.DecimalString
		if i, err := stringLikeToInt64(v); err == nil {
			return i, nil
		}
		return 0, fmt.Errorf("cannot convert %T to int64", v)
	}
}

// ToUint64 coerces a SurrealDB numeric value into a Go uint64.
func ToUint64(v interface{}) (uint64, error) {
	switch n := v.(type) {
	case float64:
		return uint64(n), nil
	case float32:
		return uint64(n), nil
	case int:
		return uint64(n), nil
	case int8:
		return uint64(n), nil
	case int16:
		return uint64(n), nil
	case int32:
		return uint64(n), nil
	case int64:
		return uint64(n), nil
	case uint:
		return uint64(n), nil
	case uint8:
		return uint64(n), nil
	case uint16:
		return uint64(n), nil
	case uint32:
		return uint64(n), nil
	case uint64:
		return n, nil
	case json.Number:
		i, err := n.Int64()
		if err != nil {
			return 0, err
		}
		return uint64(i), nil
	case string:
		if u, err := strconv.ParseUint(n, 10, 64); err == nil {
			return u, nil
		}
		return 0, fmt.Errorf("cannot convert string %q to uint64", n)
	default:
		// Handles custom string types
		rv := reflect.ValueOf(v)
		if rv.Kind() == reflect.String {
			if u, err := strconv.ParseUint(rv.String(), 10, 64); err == nil {
				return u, nil
			}
			return 0, fmt.Errorf("cannot convert string-like %q to uint64", rv.String())
		}
		return 0, fmt.Errorf("cannot convert %T to uint64", v)
	}
}
