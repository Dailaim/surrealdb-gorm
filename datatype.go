package surrealdb

import "strings"

// surrealTypes are the SurrealDB type names a `type:` tag may use as is.
var surrealTypes = map[string]bool{
	"any": true, "array": true, "bool": true, "bytes": true, "datetime": true, "decimal": true,
	"duration": true, "float": true, "geometry": true, "int": true, "number": true, "object": true,
	"option": true, "record": true, "set": true, "string": true, "uuid": true, "regex": true,
	"range": true, "literal": true, "file": true, "function": true, "references": true,
	"none": true, "null": true,
}

// sqlTypes maps SQL column type names (as used in `type:` tags written for
// MySQL/Postgres/SQLite/SQL Server) to SurrealDB types. Lengths, precision
// and modifiers such as UNSIGNED are dropped: SurrealDB types carry none.
var sqlTypes = map[string]string{
	// strings
	"varchar": "string", "char": "string", "character": "string", "character varying": "string",
	"nvarchar": "string", "nchar": "string", "varchar2": "string", "nvarchar2": "string",
	"text": "string", "tinytext": "string", "mediumtext": "string", "longtext": "string",
	"ntext": "string", "clob": "string", "citext": "string", "enum": "string", "string": "string",
	// integers
	"int": "int", "integer": "int", "tinyint": "int", "smallint": "int", "mediumint": "int",
	"bigint": "int", "int2": "int", "int4": "int", "int8": "int", "serial": "int",
	"smallserial": "int", "bigserial": "int",
	// floating point
	"float": "float", "double": "float", "double precision": "float", "real": "float",
	"float4": "float", "float8": "float",
	// exact numbers
	"decimal": "decimal", "numeric": "decimal", "money": "decimal", "smallmoney": "decimal",
	// booleans
	"bool": "bool", "boolean": "bool",
	// date and time
	"datetime": "datetime", "datetime2": "datetime", "smalldatetime": "datetime",
	"datetimeoffset": "datetime", "timestamp": "datetime", "timestamptz": "datetime",
	"timestamp with time zone": "datetime", "timestamp without time zone": "datetime",
	"date": "datetime",
	// binary
	"blob": "bytes", "tinyblob": "bytes", "mediumblob": "bytes", "longblob": "bytes",
	"bytea": "bytes", "binary": "bytes", "varbinary": "bytes", "image": "bytes", "bytes": "bytes",
}

// sqlTypeBase returns the lower-cased type name of a type expression without
// its parameters or modifiers: "VARCHAR(50)" -> "varchar",
// "double precision" -> "double precision", "int unsigned" -> "int".
func sqlTypeBase(t string) string {
	t = strings.ToLower(strings.TrimSpace(t))
	if i := strings.IndexAny(t, "(<"); i >= 0 {
		t = strings.TrimSpace(t[:i])
	}
	for _, multi := range []string{"character varying", "double precision", "timestamp with time zone", "timestamp without time zone"} {
		if strings.HasPrefix(t, multi) {
			return multi
		}
	}
	if i := strings.IndexByte(t, ' '); i >= 0 {
		t = t[:i]
	}
	return t
}

// surrealTypeOf translates a type name from a `type:` tag or a custom
// GormDataType into a SurrealDB type. SurrealDB type expressions
// (record<user>, option<int>, "a" | "b", geometry(point), ...) are returned
// unchanged and SQL type names are mapped (varchar(50) -> string). ok is false
// for names it does not know.
func surrealTypeOf(t string) (string, bool) {
	t = strings.TrimSpace(t)
	if t == "" {
		return "", false
	}
	base := sqlTypeBase(t)
	if base == "geometry" || strings.ContainsAny(t, "<|") || strings.HasPrefix(t, "\"") || strings.HasPrefix(t, "'") {
		return t, true
	}
	if mapped, ok := sqlTypes[base]; ok {
		return mapped, true
	}
	if surrealTypes[base] && !strings.Contains(t, "(") {
		return t, true
	}
	return "", false
}
