package surrealdb

import (
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// SQL databases treat unquoted identifiers case-insensitively, so GORM code
// often writes raw conditions with the Go spelling of a column:
// Where("Code = ?", …) for a field stored as `code`. SurrealDB field names are
// case-sensitive, and the same condition would never match. foldColumnCase
// gives such identifiers the SQL meaning: an unquoted identifier that equals,
// ignoring case, exactly one column (DBName) of the statement's model is
// written with that column's spelling. Quoted text ('…', "…", `…`), $params,
// path parts after a dot, function names (followed by `(` or `::`), record ids
// (`t:1`) and identifiers that already match a column exactly are left alone.
// Keywords that happen to fold onto a column name only change case, which
// SurrealQL keywords ignore.
func foldColumnCase(db *gorm.DB) {
	stmt := db.Statement
	if stmt == nil || stmt.Schema == nil || stmt.SQL.Len() == 0 {
		return
	}
	sql := stmt.SQL.String()
	if folded := foldIdentifiers(sql, columnFolds(stmt.Schema)); folded != sql {
		stmt.SQL.Reset()
		stmt.SQL.WriteString(folded)
	}
}

// columnFolds maps the lower-case spelling of each column of sch to its DBName.
// A spelling shared by two columns that differ only in case is ambiguous and
// maps to "" (left alone).
func columnFolds(sch *schema.Schema) map[string]string {
	folds := make(map[string]string, len(sch.DBNames))
	for _, name := range sch.DBNames {
		key := strings.ToLower(name)
		if prev, ok := folds[key]; ok && prev != name {
			folds[key] = ""
			continue
		}
		folds[key] = name
	}
	return folds
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentChar(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

// foldIdentifiers rewrites the unquoted identifiers of sql that fold onto a
// column in folds (see foldColumnCase).
func foldIdentifiers(sql string, folds map[string]string) string {
	if len(folds) == 0 {
		return sql
	}
	var b strings.Builder
	changed := false
	last := 0
	for i := 0; i < len(sql); {
		c := sql[i]
		if c == '\'' || c == '"' || c == '`' {
			i = skipQuoted(sql, i)
			continue
		}
		if !isIdentStart(c) || (i > 0 && (isIdentChar(sql[i-1]) || strings.IndexByte("$.:@", sql[i-1]) >= 0)) {
			i++
			continue
		}
		j := i + 1
		for j < len(sql) && isIdentChar(sql[j]) {
			j++
		}
		word := sql[i:j]
		if j < len(sql) && strings.IndexByte("(:'\"`", sql[j]) >= 0 {
			i = j // function call, record id / namespace, typed literal
			continue
		}
		if col := folds[strings.ToLower(word)]; col != "" && col != word {
			b.WriteString(sql[last:i])
			b.WriteString(col)
			last = j
			changed = true
		}
		i = j
	}
	if !changed {
		return sql
	}
	b.WriteString(sql[last:])
	return b.String()
}
