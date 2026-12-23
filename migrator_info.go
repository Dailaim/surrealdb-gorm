package surrealdb

import (
	"database/sql"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm/migrator"
	"gorm.io/gorm/schema"
)

// This file holds the pure (no database) helpers of the Migrator: turning
// GORM `default:` tags into SurrealQL DEFAULT expressions, and parsing the
// DEFINE FIELD / DEFINE INDEX statements that INFO FOR TABLE returns into
// GORM column types and indexes.

// surrealString renders s as a single-quoted SurrealQL string literal.
func surrealString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `'`, `\'`)
	return "'" + s + "'"
}

// unquoteLiteral strips one level of SurrealQL/SQL string quoting ('x', "x",
// and the s'x' / d'x' / u'x' prefixed forms). ok is false when s is not quoted.
func unquoteLiteral(s string) (inner string, ok bool) {
	if len(s) >= 3 && strings.ContainsRune("sdur", rune(s[0])) && (s[1] == '\'' || s[1] == '"') {
		s = s[1:]
	}
	if len(s) < 2 {
		return s, false
	}
	q := s[0]
	if (q != '\'' && q != '"') || s[len(s)-1] != q {
		return s, false
	}
	inner = s[1 : len(s)-1]
	var b strings.Builder
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if c == '\\' && i+1 < len(inner) {
			i++
			c = inner[i]
		} else if c == q && i+1 < len(inner) && inner[i+1] == q {
			i++ // SQL-style doubled quote
		}
		b.WriteByte(c)
	}
	return b.String(), true
}

// baseType returns the SurrealDB type without an option<...> wrapper, lower-cased.
func baseType(dataType string) string {
	t := strings.ToLower(strings.TrimSpace(dataType))
	if strings.HasPrefix(t, "option<") && strings.HasSuffix(t, ">") {
		t = strings.TrimSpace(t[len("option<") : len(t)-1])
	}
	return t
}

// defaultExpr turns a field's `default:` tag into a SurrealQL DEFAULT
// expression for a field of the given SurrealDB type. ok is false when no
// DEFAULT clause should be emitted (no tag, or `default:null`, since optional
// fields already default to NONE).
//
//   - numbers are emitted unquoted (`default:18`, `default:'18'` -> 18)
//   - booleans become true / false
//   - strings are quoted once (`default:hello`, `default:'hello'` -> 'hello')
//   - CURRENT_TIMESTAMP / now() become time::now(); a quoted date on a
//     datetime field becomes a d'...' literal
//   - gen_random_uuid() / uuid_generate_v4() / uuid() become rand::uuid::v4()
//   - any other unquoted expression with a call or :: (e.g. rand::uuid::v7())
//     is passed through as SurrealQL
func defaultExpr(field *schema.Field, dataType string) (string, bool) {
	raw, has := field.TagSettings["DEFAULT"]
	if !has {
		if !field.HasDefaultValue || field.DefaultValue == "" {
			return "", false
		}
		raw = field.DefaultValue
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "null") {
		return "", false
	}
	typ := baseType(dataType)

	switch strings.ToLower(raw) {
	case "current_timestamp", "current_timestamp()", "now()", "now", "localtimestamp",
		"localtimestamp()", "current_date", "current_date()", "sysdate()", "getdate()":
		return "time::now()", true
	case "gen_random_uuid()", "uuid_generate_v4()", "uuid()", "newid()":
		if typ == "string" {
			return "<string> rand::uuid::v4()", true
		}
		return "rand::uuid::v4()", true
	}

	inner, quoted := unquoteLiteral(raw)
	isExpr := !quoted && ((strings.Contains(raw, "(") && strings.Contains(raw, ")")) || strings.Contains(raw, "::"))

	switch typ {
	case "int", "float", "decimal", "number":
		if _, err := strconv.ParseFloat(inner, 64); err == nil {
			return inner, true
		}
		if quoted {
			return surrealString(inner), true
		}
		return raw, true
	case "bool":
		if b, err := strconv.ParseBool(strings.ToLower(inner)); err == nil {
			return strconv.FormatBool(b), true
		}
		if quoted {
			return surrealString(inner), true
		}
		return raw, true
	case "string":
		if isExpr {
			return raw, true
		}
		return surrealString(inner), true
	case "datetime":
		if isExpr {
			return raw, true
		}
		if quoted || looksLikeDate(inner) {
			return "d" + surrealString(inner), true
		}
		return raw, true
	}
	if quoted {
		return surrealString(inner), true
	}
	return raw, true
}

// looksLikeDate reports whether s parses as an RFC 3339 timestamp or a date.
func looksLikeDate(s string) bool {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02"} {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}

// splitTopLevel splits a SurrealQL statement on whitespace outside quotes and
// brackets, so `TYPE option<string> DEFAULT 'a b'` gives
// [TYPE option<string> DEFAULT 'a b'].
func splitTopLevel(s string) []string {
	var tokens []string
	var cur strings.Builder
	depth := 0
	var quote rune
	flush := func() {
		if cur.Len() > 0 {
			tokens = append(tokens, cur.String())
			cur.Reset()
		}
	}
	runes := []rune(s)
	for i := 0; i < len(runes); i++ {
		r := runes[i]
		if quote != 0 {
			cur.WriteRune(r)
			if r == '\\' && i+1 < len(runes) {
				i++
				cur.WriteRune(runes[i])
				continue
			}
			if r == quote {
				quote = 0
			}
			continue
		}
		switch r {
		case '\'', '"', '`':
			quote = r
		case '⟨':
			quote = '⟩'
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth > 0 {
				depth--
			}
		case ' ', '\t', '\n', '\r':
			if depth == 0 {
				flush()
				continue
			}
		}
		cur.WriteRune(r)
	}
	flush()
	return tokens
}

// defClauses groups the tokens of a DEFINE statement by the keywords in kw:
// the result maps each keyword present to the text that follows it (up to the
// next keyword). Keywords without a value (READONLY, UNIQUE) map to "".
func defClauses(tokens []string, kw map[string]bool) map[string]string {
	out := map[string]string{}
	cur := ""
	var parts []string
	flush := func() {
		if cur != "" {
			out[cur] = strings.Join(parts, " ")
		}
	}
	for _, t := range tokens {
		if kw[t] {
			flush()
			cur, parts = t, nil
			continue
		}
		if cur != "" {
			parts = append(parts, t)
		}
	}
	flush()
	return out
}

var fieldKeywords = map[string]bool{
	"TYPE": true, "FLEXIBLE": true, "DEFAULT": true, "READONLY": true, "VALUE": true,
	"COMPUTED": true, "ASSERT": true, "PERMISSIONS": true, "COMMENT": true, "REFERENCE": true,
}

// fieldDef is the parsed form of a DEFINE FIELD statement from INFO FOR TABLE.
type fieldDef struct {
	Type       string // full TYPE expression, e.g. "none | string"; "" when untyped
	DataType   string // TYPE without none/option, e.g. "string"; "any" when untyped
	Nullable   bool
	Default    string // the DEFAULT value as text, unquoted for string literals
	HasDefault bool
	Comment    string
	HasComment bool
}

// parseFieldDefinition parses a DEFINE FIELD statement.
func parseFieldDefinition(def string) fieldDef {
	c := defClauses(splitTopLevel(def), fieldKeywords)
	var f fieldDef
	f.Type = c["TYPE"]
	f.DataType, f.Nullable = splitNullable(f.Type)

	if d, ok := c["DEFAULT"]; ok {
		d = strings.TrimSpace(strings.TrimPrefix(d, "ALWAYS "))
		if inner, quoted := unquoteLiteral(d); quoted {
			d = inner
		}
		f.Default, f.HasDefault = d, true
	}
	if cm, ok := c["COMMENT"]; ok {
		if inner, quoted := unquoteLiteral(cm); quoted {
			cm = inner
		}
		f.Comment, f.HasComment = cm, true
	}
	return f
}

// splitNullable removes option<...> and none/null members from a type
// expression and reports whether any were present.
func splitNullable(t string) (dataType string, nullable bool) {
	t = strings.TrimSpace(t)
	if t == "" {
		return "any", true
	}
	if strings.HasPrefix(t, "option<") && strings.HasSuffix(t, ">") {
		t = strings.TrimSpace(t[len("option<") : len(t)-1])
		nullable = true
	}
	var kept []string
	for _, p := range splitUnion(t) {
		switch strings.ToLower(p) {
		case "none", "null":
			nullable = true
		default:
			kept = append(kept, p)
		}
	}
	if len(kept) == 0 {
		return "any", true
	}
	return strings.Join(kept, " | "), nullable
}

// splitUnion splits a type on top-level `|` (not inside <...>).
func splitUnion(t string) []string {
	var parts []string
	depth, start := 0, 0
	for i, r := range t {
		switch r {
		case '<', '(', '[', '{':
			depth++
		case '>', ')', ']', '}':
			depth--
		case '|':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(t[start:i]))
				start = i + 1
			}
		}
	}
	return append(parts, strings.TrimSpace(t[start:]))
}

var indexKeywords = map[string]bool{
	"FIELDS": true, "COLUMNS": true, "UNIQUE": true, "COUNT": true, "FULLTEXT": true, "SEARCH": true,
	"HNSW": true, "MTREE": true, "COMMENT": true, "CONCURRENTLY": true, "DEFER": true,
}

// indexDef is the parsed form of a DEFINE INDEX statement from INFO FOR TABLE.
type indexDef struct {
	Columns []string
	Unique  bool
	Rest    string // everything after the column list, e.g. "UNIQUE"
}

// Option is Rest without UNIQUE (reported by Unique) and CONCURRENTLY: the
// index kind and parameters, e.g. "FULLTEXT ANALYZER a BM25"; "" for a plain
// or unique index.
func (d indexDef) Option() string {
	var kept []string
	for _, t := range splitTopLevel(d.Rest) {
		if t != "UNIQUE" && t != "CONCURRENTLY" {
			kept = append(kept, t)
		}
	}
	return strings.Join(kept, " ")
}

// varcharTypes are the `type:` tag names whose (n) is a maximum length.
var varcharTypes = map[string]bool{
	"varchar": true, "nvarchar": true, "varchar2": true, "nvarchar2": true, "character varying": true,
}

// stringSizeLimit returns the maximum length of a string field: its `size:`
// tag, or n of a `type:varchar(n)` tag; 0 when unlimited or not a string.
func stringSizeLimit(field *schema.Field, dataType string) int {
	if baseType(dataType) != "string" {
		return 0
	}
	if field.Size > 0 && field.DataType == schema.String {
		return field.Size
	}
	t := strings.ToLower(strings.TrimSpace(field.TagSettings["TYPE"]))
	open, end := strings.IndexByte(t, '('), strings.IndexByte(t, ')')
	if open > 0 && end > open && varcharTypes[sqlTypeBase(t)] {
		if n, err := strconv.Atoi(strings.TrimSpace(t[open+1 : end])); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// lengthAssert is the ASSERT expression that limits a string field to n
// characters (NONE passes; NOT NULL is asserted separately).
func lengthAssert(n int) string {
	return fmt.Sprintf("string::len($value ?? '') <= %d", n)
}

// lengthAssertRe finds lengthAssert's limit in a DEFINE FIELD statement.
var lengthAssertRe = regexp.MustCompile(`string::len\(\$value \?\? ''\) <= (\d+)`)

// parseLengthAssert returns the limit lengthAssert put in def, if any.
func parseLengthAssert(def string) (int64, bool) {
	m := lengthAssertRe.FindStringSubmatch(def)
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseInt(m[1], 10, 64)
	return n, err == nil
}

// parseIndexDefinition parses a DEFINE INDEX statement.
func parseIndexDefinition(def string) indexDef {
	tokens := splitTopLevel(def)
	var d indexDef
	i := 0
	for i < len(tokens) && tokens[i] != "FIELDS" && tokens[i] != "COLUMNS" {
		i++
	}
	if i == len(tokens) {
		return d
	}
	i++
	var cols []string
	for ; i < len(tokens) && !indexKeywords[tokens[i]]; i++ {
		cols = append(cols, tokens[i])
	}
	for _, c := range strings.Split(strings.Join(cols, " "), ",") {
		if c = strings.TrimSpace(c); c != "" {
			d.Columns = append(d.Columns, c)
		}
	}
	rest := tokens[i:]
	for _, t := range rest {
		if t == "UNIQUE" {
			d.Unique = true
		}
	}
	d.Rest = strings.Join(rest, " ")
	return d
}

// idColumnType describes the record id every SurrealDB table has.
func idColumnType() migrator.ColumnType {
	return migrator.ColumnType{
		NameValue:       sql.NullString{String: "id", Valid: true},
		DataTypeValue:   sql.NullString{String: "record", Valid: true},
		ColumnTypeValue: sql.NullString{String: "record", Valid: true},
		PrimaryKeyValue: sql.NullBool{Bool: true, Valid: true},
		UniqueValue:     sql.NullBool{Bool: true, Valid: true},
		NullableValue:   sql.NullBool{Bool: false, Valid: true},
	}
}

// fieldColumnType builds a GORM column type from a DEFINE FIELD statement.
func fieldColumnType(name, def string, unique bool) migrator.ColumnType {
	f := parseFieldDefinition(def)
	ct := migrator.ColumnType{
		NameValue:       sql.NullString{String: name, Valid: true},
		DataTypeValue:   sql.NullString{String: f.DataType, Valid: true},
		ColumnTypeValue: sql.NullString{String: f.Type, Valid: f.Type != ""},
		PrimaryKeyValue: sql.NullBool{Bool: false, Valid: true},
		UniqueValue:     sql.NullBool{Bool: unique, Valid: true},
		NullableValue:   sql.NullBool{Bool: f.Nullable, Valid: true},
	}
	if f.HasDefault {
		ct.DefaultValueValue = sql.NullString{String: f.Default, Valid: true}
	}
	if f.HasComment {
		ct.CommentValue = sql.NullString{String: f.Comment, Valid: true}
	}
	if n, ok := parseLengthAssert(def); ok {
		ct.LengthValue = sql.NullInt64{Int64: n, Valid: true}
	}
	return ct
}
