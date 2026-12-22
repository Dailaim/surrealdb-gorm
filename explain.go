package surrealdb

import (
	"database/sql/driver"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"
	"gorm.io/gorm/clause"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// buildDryRunCreate builds, without running it, the statement a Create would
// send, so DryRun sessions (and db.ToSQL) expose Statement.SQL and Vars. The
// driver creates records through the SDK, so it otherwise never builds SQL for
// a Create; INSERT INTO t (cols) VALUES (...) is valid SurrealQL.
func buildDryRunCreate(db *gorm.DB) {
	if db.Error != nil || db.Statement.SQL.Len() > 0 {
		return
	}
	db.Statement.SQL.Grow(180)
	db.Statement.AddClauseIfNotExists(clause.Insert{})
	db.Statement.AddClause(callbacks.ConvertToCreateValues(db.Statement))
	db.Statement.Build("INSERT", "VALUES", "ON CONFLICT")
}

// explainPlaceholderRe matches the $pN bind variables written by Dialector.BindVarTo.
var explainPlaceholderRe = regexp.MustCompile(`\$p(\d+)\b`)

// explainSQL replaces every $pN placeholder in sql with vars[N-1] rendered as
// a SurrealQL literal. Placeholders without a matching var are left as is.
func explainSQL(sql string, vars ...interface{}) string {
	if len(vars) == 0 {
		return sql
	}
	rendered := make([]string, len(vars))
	done := make([]bool, len(vars))
	return explainPlaceholderRe.ReplaceAllStringFunc(sql, func(m string) string {
		n, err := strconv.Atoi(m[2:])
		if err != nil || n < 1 || n > len(vars) {
			return m
		}
		if !done[n-1] {
			rendered[n-1] = surrealLiteral(vars[n-1])
			done[n-1] = true
		}
		return rendered[n-1]
	})
}

// surrealLiteral renders v as a SurrealQL literal.
func surrealLiteral(v interface{}) string { return renderLiteral(v, 0) }

func renderLiteral(v interface{}, depth int) string {
	if depth > 16 {
		return quoteSurrealString(fmt.Sprintf("%v", v))
	}
	depth++

	switch x := v.(type) {
	case nil:
		return "NULL"
	case string:
		return quoteSurrealString(x)
	case bool:
		return strconv.FormatBool(x)
	case []byte:
		return bytesLiteral(x)
	case json.RawMessage:
		if json.Valid(x) {
			return string(x)
		}
		return bytesLiteral(x)
	case time.Time:
		return dateLiteral(x)
	case *time.Time:
		if x == nil {
			return "NULL"
		}
		return dateLiteral(*x)
	case time.Duration:
		// Stored as int nanoseconds, like ToSDKValue sends it.
		return strconv.FormatInt(int64(x), 10)
	case TypesM.RecordID:
		return x.String()
	case *TypesM.RecordID:
		if x == nil {
			return "NULL"
		}
		return x.String()
	case sdkModels.RecordID:
		return TypesM.RecordID{RecordID: x}.String()
	case *sdkModels.RecordID:
		if x == nil {
			return "NULL"
		}
		return TypesM.RecordID{RecordID: *x}.String()
	case sdkModels.CustomDateTime:
		return dateLiteral(x.Time)
	case *sdkModels.CustomDateTime:
		if x == nil {
			return "NULL"
		}
		return dateLiteral(x.Time)
	case sdkModels.CustomNil, *sdkModels.CustomNil:
		return "NONE"
	case sdkModels.CustomDuration:
		return durationLiteral(x.Duration)
	case *sdkModels.CustomDuration:
		if x == nil {
			return "NULL"
		}
		return durationLiteral(x.Duration)
	case sdkModels.DecimalString:
		return string(x) + "dec"
	case TypesM.Duration:
		return durationLiteral(x.Duration)
	case *TypesM.Duration:
		if x == nil {
			return "NULL"
		}
		return durationLiteral(x.Duration)
	case TypesM.DateTime:
		return dateLiteral(x.Time)
	case *TypesM.DateTime:
		if x == nil {
			return "NULL"
		}
		return dateLiteral(x.Time)
	case TypesM.Decimal:
		return x.String() + "dec"
	case *TypesM.Decimal:
		if x == nil {
			return "NULL"
		}
		return x.String() + "dec"
	case TypesM.UUID:
		return "u" + quoteSurrealString(x.String)
	case *TypesM.UUID:
		if x == nil {
			return "NULL"
		}
		return "u" + quoteSurrealString(x.String)
	case TypesM.DeletedAt:
		if !x.Valid {
			return "NONE"
		}
		return dateLiteral(x.Time)
	case *TypesM.DeletedAt:
		if x == nil || !x.Valid {
			return "NONE"
		}
		return dateLiteral(x.Time)
	case gorm.DeletedAt:
		if !x.Valid {
			return "NULL"
		}
		return dateLiteral(x.Time)
	}

	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return "NULL"
		}
		if _, ok := v.(driver.Valuer); !ok {
			return renderLiteral(rv.Elem().Interface(), depth)
		}
	}

	if valuer, ok := v.(driver.Valuer); ok {
		val, err := valuer.Value()
		if err != nil {
			return quoteSurrealString(fmt.Sprintf("%v", v))
		}
		// Driver types such as the geometries encode themselves as JSON
		// (GeoJSON), which is a valid SurrealQL object literal.
		if b, ok := val.([]byte); ok && json.Valid(b) && isStructLike(rv) {
			return string(b)
		}
		return renderLiteral(val, depth)
	}

	switch rv.Kind() {
	case reflect.Bool:
		return strconv.FormatBool(rv.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.FormatUint(rv.Uint(), 10)
	case reflect.Float32, reflect.Float64:
		return floatLiteral(rv.Float(), rv.Type().Bits())
	case reflect.String:
		return quoteSurrealString(rv.String())
	case reflect.Slice, reflect.Array:
		if rv.Type().Elem().Kind() == reflect.Uint8 {
			b := make([]byte, rv.Len())
			reflect.Copy(reflect.ValueOf(b), rv)
			return bytesLiteral(b)
		}
		if rv.Kind() == reflect.Slice && rv.IsNil() {
			return "NULL"
		}
		parts := make([]string, rv.Len())
		for i := range parts {
			parts[i] = renderLiteral(rv.Index(i).Interface(), depth)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case reflect.Map:
		if rv.IsNil() {
			return "NULL"
		}
		type kv struct{ k, v string }
		entries := make([]kv, 0, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			entries = append(entries, kv{
				k: quoteSurrealString(fmt.Sprintf("%v", iter.Key().Interface())),
				v: renderLiteral(iter.Value().Interface(), depth),
			})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].k < entries[j].k })
		parts := make([]string, len(entries))
		for i, e := range entries {
			parts[i] = e.k + ": " + e.v
		}
		return "{" + strings.Join(parts, ", ") + "}"
	case reflect.Struct:
		if s, ok := v.(fmt.Stringer); ok {
			return quoteSurrealString(s.String())
		}
		if b, err := json.Marshal(v); err == nil {
			return string(b)
		}
	}
	return quoteSurrealString(fmt.Sprintf("%v", v))
}

func isStructLike(rv reflect.Value) bool {
	for rv.Kind() == reflect.Pointer && !rv.IsNil() {
		rv = rv.Elem()
	}
	return rv.Kind() == reflect.Struct
}

// quoteSurrealString renders s as a single-quoted SurrealQL string, escaping
// backslashes and single quotes.
func quoteSurrealString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('\'')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\'':
			b.WriteString(`\'`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// dateLiteral renders t as a SurrealQL datetime literal (d'...', UTC).
func dateLiteral(t time.Time) string {
	return "d'" + t.UTC().Format(time.RFC3339Nano) + "'"
}

// durationLiteral renders d as a SurrealQL duration literal, e.g. 1h30m15s250ms.
func durationLiteral(d time.Duration) string {
	if d == 0 {
		return "0ns"
	}
	if d < 0 {
		// SurrealDB durations are unsigned.
		return quoteSurrealString(d.String())
	}
	units := []struct {
		name string
		size time.Duration
	}{
		{"h", time.Hour}, {"m", time.Minute}, {"s", time.Second},
		{"ms", time.Millisecond}, {"us", time.Microsecond}, {"ns", time.Nanosecond},
	}
	var b strings.Builder
	for _, u := range units {
		if n := d / u.size; n > 0 {
			b.WriteString(strconv.FormatInt(int64(n), 10))
			b.WriteString(u.name)
			d -= n * u.size
		}
	}
	return b.String()
}

// floatLiteral renders f; NaN and infinities use SurrealQL's math constants.
func floatLiteral(f float64, bits int) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "math::inf"
	case math.IsInf(f, -1):
		return "math::neg_inf"
	}
	return strconv.FormatFloat(f, 'g', -1, bits)
}

// bytesLiteral renders b as SurrealQL bytes: a cast of the text when it is
// valid UTF-8, a base64 decode otherwise.
func bytesLiteral(b []byte) string {
	if utf8.Valid(b) {
		return "<bytes>" + quoteSurrealString(string(b))
	}
	return "encoding::base64::decode('" + base64.StdEncoding.EncodeToString(b) + "')"
}
