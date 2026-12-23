package types

import (
	"bytes"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

// RecordID is a SurrealDB record id (table + id). Use it as the type of a
// model's primary key (BaseModel.ID is a *RecordID) or of a record link.
//
// Build one with NewRecordID (structured, always safe), ParseRecordID (from
// the "table:id" text form) or MustRecordID (constants and tests).
type RecordID struct {
	models.RecordID
}

// NewRecordID returns the record id table:id. id may be a string, an integer,
// a models.UUID, an array or an object — exactly as SurrealDB stores it. A
// string id is kept verbatim (no escaping needed): NewRecordID("user",
// "john-doe") is user:⟨john-doe⟩, and NewRecordID("article", "10") is
// article:⟨10⟩, which is a different record from NewRecordID("article", 10).
func NewRecordID(table string, id any) *RecordID {
	return &RecordID{RecordID: models.RecordID{Table: table, ID: id}}
}

// ParseRecordID parses the SurrealQL text form of a record id, as printed by
// SurrealDB and by RecordID.String:
//
//	user:john            -> table "user", string id "john"
//	user:42              -> table "user", int64 id 42
//	user:⟨john-doe⟩      -> table "user", string id "john-doe"
//	user:`john-doe`      -> same as above
//	⟨my table⟩:⟨10⟩      -> table "my table", string id "10"
//	t:[1, 'a']           -> array id []any{int64(1), "a"}
//	t:{ a: 1, b: 'x' }   -> object id map[string]any{"a": int64(1), "b": "x"}
//	t:u'0189e0a5-...'    -> uuid id (models.UUID)
//
// Inside array and object ids, strings take SurrealQL's escapes (\n, \t,
// \uXXXX, \u{1F600}, ...), integers are int64, floats (1.5, 1.5f) float64,
// and true, false, NONE and NULL are themselves. Ranges are not supported.
func ParseRecordID(s string) (*RecordID, error) {
	table, rest, err := parseRecordIDPart(s, true)
	if err != nil {
		return nil, fmt.Errorf("invalid record id %q: %w", s, err)
	}
	if table == "" {
		return nil, fmt.Errorf("invalid record id %q: empty table", s)
	}
	if !strings.HasPrefix(rest, ":") {
		return nil, fmt.Errorf("invalid record id %q: want <table>:<id>", s)
	}
	rest = rest[1:]
	if rest == "" {
		return nil, fmt.Errorf("invalid record id %q: empty id", s)
	}
	if rest[0] == '[' || rest[0] == '{' || (len(rest) > 1 && rest[0] == 'u' && (rest[1] == '\'' || rest[1] == '"')) {
		p := &keyParser{s: rest}
		key, err := p.value()
		if err == nil {
			p.space()
			if p.i != len(p.s) {
				err = fmt.Errorf("unexpected %q after id", p.s[p.i:])
			}
		}
		if err != nil {
			return nil, fmt.Errorf("invalid record id %q: %w", s, err)
		}
		return NewRecordID(table, key), nil
	}

	escaped := rest[0] == '`' || strings.HasPrefix(rest, "⟨")
	idStr, tail, err := parseRecordIDPart(rest, false)
	if err != nil {
		return nil, fmt.Errorf("invalid record id %q: %w", s, err)
	}
	if tail != "" {
		return nil, fmt.Errorf("invalid record id %q: unexpected %q after id", s, tail)
	}

	var id any = idStr
	if !escaped {
		if !isPlainIdent(idStr) && !isInteger(idStr) {
			return nil, fmt.Errorf("invalid record id %q: id %q must be escaped as ⟨...⟩", s, idStr)
		}
		// An unescaped all-digit id is an integer in SurrealQL (user:42 is not
		// user:⟨42⟩). Integers outside int64 are stored as strings by SurrealDB.
		if n, err := strconv.ParseInt(idStr, 10, 64); err == nil {
			id = n
		}
	}
	return NewRecordID(table, id), nil
}

// keyParser reads the SurrealQL values of an array, object or uuid record id.
type keyParser struct {
	s string
	i int
}

func (p *keyParser) space() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t' || p.s[p.i] == '\n' || p.s[p.i] == '\r') {
		p.i++
	}
}

func (p *keyParser) eat(c byte) bool {
	p.space()
	if p.i < len(p.s) && p.s[p.i] == c {
		p.i++
		return true
	}
	return false
}

//nolint:gocyclo // one case per SurrealQL value form
func (p *keyParser) value() (any, error) {
	p.space()
	if p.i >= len(p.s) {
		return nil, fmt.Errorf("unexpected end of id")
	}
	c := p.s[p.i]
	switch {
	case c == '[':
		p.i++
		out := []any{}
		if p.eat(']') {
			return out, nil
		}
		for {
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			out = append(out, v)
			if p.eat(']') {
				return out, nil
			}
			if !p.eat(',') {
				return nil, fmt.Errorf("want ',' or ']' at %q", p.s[p.i:])
			}
			if p.eat(']') { // trailing comma
				return out, nil
			}
		}
	case c == '{':
		p.i++
		out := map[string]any{}
		if p.eat('}') {
			return out, nil
		}
		for {
			p.space()
			var key string
			if p.i < len(p.s) && (p.s[p.i] == '\'' || p.s[p.i] == '"') {
				k, err := p.str()
				if err != nil {
					return nil, err
				}
				key = k
			} else {
				start := p.i
				for p.i < len(p.s) && isIdentByte(p.s[p.i]) {
					p.i++
				}
				if start == p.i {
					return nil, fmt.Errorf("want an object key at %q", p.s[p.i:])
				}
				key = p.s[start:p.i]
			}
			if !p.eat(':') {
				return nil, fmt.Errorf("want ':' after object key %q", key)
			}
			v, err := p.value()
			if err != nil {
				return nil, err
			}
			out[key] = v
			if p.eat('}') {
				return out, nil
			}
			if !p.eat(',') {
				return nil, fmt.Errorf("want ',' or '}' at %q", p.s[p.i:])
			}
			if p.eat('}') {
				return out, nil
			}
		}
	case c == '\'' || c == '"':
		return p.str()
	case c == 'u' && p.i+1 < len(p.s) && (p.s[p.i+1] == '\'' || p.s[p.i+1] == '"'):
		p.i++
		text, err := p.str()
		if err != nil {
			return nil, err
		}
		u, err := parseUUID(text)
		if err != nil {
			return nil, err
		}
		return u, nil
	case c == '-' || c == '+' || (c >= '0' && c <= '9'):
		return p.number()
	}
	start := p.i
	for p.i < len(p.s) && isIdentByte(p.s[p.i]) {
		p.i++
	}
	switch word := p.s[start:p.i]; word {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "NONE", "NULL", "none", "null":
		return nil, nil
	case "":
		return nil, fmt.Errorf("unexpected %q", p.s[p.i:])
	default:
		return nil, fmt.Errorf("unsupported value %q in id", word)
	}
}

func isIdentByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_'
}

// number reads an integer (int64) or a float (with '.', an exponent or the
// suffix f), as SurrealQL writes them.
func (p *keyParser) number() (any, error) {
	start := p.i
	if p.s[p.i] == '-' || p.s[p.i] == '+' {
		p.i++
	}
	isFloat := false
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c >= '0' && c <= '9', c == '_':
		case c == '.' || c == 'e' || c == 'E':
			isFloat = true
		case (c == '-' || c == '+') && (p.s[p.i-1] == 'e' || p.s[p.i-1] == 'E'):
		default:
			goto done
		}
		p.i++
	}
done:
	text := strings.ReplaceAll(p.s[start:p.i], "_", "")
	if p.i < len(p.s) && p.s[p.i] == 'f' {
		p.i++
		isFloat = true
	}
	if !isFloat {
		if n, err := strconv.ParseInt(text, 10, 64); err == nil {
			return n, nil
		}
		return nil, fmt.Errorf("integer %s does not fit int64", text)
	}
	f, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return nil, fmt.Errorf("bad number %q", text)
	}
	return f, nil
}

// str reads a quoted SurrealQL string with its escapes: \\ \' \" \/ \b \f
// \n \r \t \0 \uXXXX and \u{X...}. Unknown escapes and lone surrogates are
// errors, as in SurrealDB.
func (p *keyParser) str() (string, error) {
	quote := p.s[p.i]
	p.i++
	var b strings.Builder
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case c == quote:
			p.i++
			return b.String(), nil
		case c == '\\':
			p.i++
			if p.i >= len(p.s) {
				return "", fmt.Errorf("dangling escape")
			}
			e := p.s[p.i]
			p.i++
			switch e {
			case '\\', '\'', '"', '/', '`':
				b.WriteByte(e)
			case 'b':
				b.WriteByte('\b')
			case 'f':
				b.WriteByte('\f')
			case 'n':
				b.WriteByte('\n')
			case 'r':
				b.WriteByte('\r')
			case 't':
				b.WriteByte('\t')
			case '0':
				b.WriteByte(0)
			case 'u':
				r, err := p.unicodeEscape()
				if err != nil {
					return "", err
				}
				b.WriteRune(r)
			default:
				return "", fmt.Errorf("unknown escape \\%c", e)
			}
		default:
			b.WriteByte(c)
			p.i++
		}
	}
	return "", fmt.Errorf("unterminated string")
}

func (p *keyParser) unicodeEscape() (rune, error) {
	var hexText string
	if p.i < len(p.s) && p.s[p.i] == '{' {
		end := strings.IndexByte(p.s[p.i:], '}')
		if end < 0 {
			return 0, fmt.Errorf("unterminated \\u{...} escape")
		}
		hexText = p.s[p.i+1 : p.i+end]
		p.i += end + 1
		if hexText == "" || len(hexText) > 6 {
			return 0, fmt.Errorf("bad \\u{%s} escape", hexText)
		}
	} else {
		if p.i+4 > len(p.s) {
			return 0, fmt.Errorf("short \\u escape")
		}
		hexText = p.s[p.i : p.i+4]
		p.i += 4
	}
	n, err := strconv.ParseUint(hexText, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("bad \\u escape %q", hexText)
	}
	r := rune(n)
	if r >= 0xD800 && r <= 0xDFFF {
		return 0, fmt.Errorf("\\u%s is a lone surrogate, not a character", hexText)
	}
	if !utf8.ValidRune(r) {
		return 0, fmt.Errorf("\\u%s is not a character", hexText)
	}
	return r, nil
}

// MustRecordID is like ParseRecordID but panics if s is not a valid record id.
// Intended for constants and tests.
func MustRecordID(s string) *RecordID {
	r, err := ParseRecordID(s)
	if err != nil {
		panic(err)
	}
	return r
}

// parseRecordIDPart reads one table or id component from the start of s and
// returns it unescaped together with the unread remainder. A plain table
// component stops at the first ':'; a plain id component takes the rest.
func parseRecordIDPart(s string, isTable bool) (string, string, error) {
	var closer rune
	switch {
	case strings.HasPrefix(s, "⟨"):
		closer = '⟩'
		s = s[len("⟨"):]
	case strings.HasPrefix(s, "`"):
		closer = '`'
		s = s[1:]
	default:
		if isTable {
			i := strings.IndexByte(s, ':')
			if i < 0 {
				return "", "", fmt.Errorf("want <table>:<id>")
			}
			if !isPlainIdent(s[:i]) {
				return "", "", fmt.Errorf("table %q must be escaped as ⟨...⟩", s[:i])
			}
			return s[:i], s[i:], nil
		}
		return s, "", nil
	}

	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == '\\':
			i += size
			if i >= len(s) {
				return "", "", fmt.Errorf("dangling escape")
			}
			r2, size2 := utf8.DecodeRuneInString(s[i:])
			b.WriteRune(r2)
			i += size2
		case r == closer:
			return b.String(), s[i+size:], nil
		default:
			b.WriteRune(r)
			i += size
		}
	}
	return "", "", fmt.Errorf("unterminated %q", string(closer))
}

// String returns the record id in SurrealQL syntax ("table:id"), escaping the
// table and id the way SurrealDB does (user:⟨john-doe⟩, article:⟨10⟩), so the
// result can be parsed back by ParseRecordID and by SurrealDB itself.
func (r RecordID) String() string {
	return formatIdent(r.Table) + ":" + formatRecordKey(r.ID)
}

// formatIdent escapes a table name when it is not a plain identifier.
func formatIdent(s string) string {
	if isPlainIdent(s) && !isInteger(s) && !(s[0] >= '0' && s[0] <= '9') {
		return s
	}
	return "⟨" + escapeDelimited(s, '⟩') + "⟩"
}

// formatRecordKey formats the id part of a record id. String ids are
// escaped following SurrealDB's EscapeRid rule: they are written raw only when
// made of [A-Za-z0-9_] and not all digits/underscores (which would read as a
// number).
func formatRecordKey(id any) string {
	switch v := id.(type) {
	case string:
		if isPlainIdent(v) && !isDigitsOrUnderscore(v) {
			return v
		}
		return "⟨" + escapeDelimited(v, '⟩') + "⟩"
	default:
		return formatRecordValue(id)
	}
}

// formatRecordValue formats a value nested inside an array/object record id.
func formatRecordValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "NONE"
	case string:
		return "'" + escapeDelimited(x, '\'') + "'"
	case bool:
		return strconv.FormatBool(x)
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return fmt.Sprintf("%d", x)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32) + "f"
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64) + "f"
	case models.UUID:
		return "u'" + x.String() + "'"
	case *models.UUID:
		if x == nil {
			return "NONE"
		}
		return "u'" + x.String() + "'"
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = formatRecordValue(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, len(keys))
		for i, k := range keys {
			key := k
			if !isPlainIdent(k) {
				key = "'" + escapeDelimited(k, '\'') + "'"
			}
			parts[i] = key + ": " + formatRecordValue(x[k])
		}
		return "{ " + strings.Join(parts, ", ") + " }"
	default:
		return fmt.Sprintf("%v", v)
	}
}

func escapeDelimited(s string, delim rune) string {
	var b strings.Builder
	for _, r := range s {
		if r == delim || r == '\\' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// isPlainIdent reports whether s is non-empty and made only of [A-Za-z0-9_].
func isPlainIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_') {
			return false
		}
	}
	return true
}

func isDigitsOrUnderscore(s string) bool {
	for i := 0; i < len(s); i++ {
		if !(s[i] >= '0' && s[i] <= '9' || s[i] == '_') {
			return false
		}
	}
	return s != ""
}

// isInteger reports whether s is an optionally negative run of ASCII digits.
func isInteger(s string) bool {
	s = strings.TrimPrefix(s, "-")
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// MarshalJSON serializes the RecordID as its SurrealQL text form (see String).
func (r RecordID) MarshalJSON() ([]byte, error) {
	return json.Marshal(r.String())
}

// UnmarshalJSON accepts either the text form "table:id" or the SDK's object
// form {"Table":"x","ID":"y"}.
func (r *RecordID) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		return r.parseInto(s)
	}

	// The SDK's models.RecordID has no JSON form of its own, so a record id
	// that went through encoding/json is {"Table":"t","ID":<key>}. Numbers are
	// read exactly: an integer key is an int64 (person:1), not the float64
	// json.Unmarshal would make of it (person:1f, another record).
	var raw struct {
		Table string
		ID    any
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&raw); err == nil && raw.Table != "" {
		id, err := fromJSONNumbers(raw.ID)
		if err != nil {
			return fmt.Errorf("cannot unmarshal %s into RecordID: %w", string(data), err)
		}
		r.RecordID = models.RecordID{Table: raw.Table, ID: id}
		return nil
	}

	return fmt.Errorf("cannot unmarshal %s into RecordID", string(data))
}

// fromJSONNumbers replaces the json.Numbers of a decoded value with int64
// (integers) or float64.
func fromJSONNumbers(v any) (any, error) {
	switch x := v.(type) {
	case json.Number:
		if n, err := x.Int64(); err == nil {
			return n, nil
		}
		if strings.ContainsAny(x.String(), ".eE") {
			return x.Float64()
		}
		return nil, fmt.Errorf("integer %s does not fit int64", x)
	case []any:
		for i := range x {
			e, err := fromJSONNumbers(x[i])
			if err != nil {
				return nil, err
			}
			x[i] = e
		}
	case map[string]any:
		for k := range x {
			e, err := fromJSONNumbers(x[k])
			if err != nil {
				return nil, err
			}
			x[k] = e
		}
	}
	return v, nil
}

func (r *RecordID) parseInto(s string) error {
	parsed, err := ParseRecordID(s)
	if err != nil {
		return err
	}
	*r = *parsed
	return nil
}

// Scan implements sql.Scanner.
// It accepts: models.RecordID, *models.RecordID, RecordID, *RecordID, string,
// []byte, or map[string]interface{}.
func (r *RecordID) Scan(value interface{}) error {
	if value == nil {
		return nil
	}

	switch v := value.(type) {
	case models.RecordID:
		r.RecordID = v
		return nil
	case *models.RecordID:
		if v != nil {
			r.RecordID = *v
		}
		return nil
	case RecordID:
		r.RecordID = v.RecordID
		return nil
	case *RecordID:
		if v != nil {
			r.RecordID = v.RecordID
		}
		return nil
	case string:
		return r.parseInto(v)
	case []byte:
		return r.parseInto(string(v))
	case map[string]interface{}:
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return r.UnmarshalJSON(b)
	default:
		b, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("cannot scan %T into RecordID", value)
		}
		return r.UnmarshalJSON(b)
	}
}

// Value implements driver.Valuer. The driver normally sends record ids as
// native SurrealDB values (CBOR), not through this text form.
func (r RecordID) Value() (driver.Value, error) {
	return r.String(), nil
}

// GormDataType returns "record".
func (RecordID) GormDataType() string {
	return "record"
}
