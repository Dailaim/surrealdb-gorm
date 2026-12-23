package surrealdb

import (
	"regexp"
	"strings"
)

// inListRe matches the SQL-style list GORM emits when a slice is bound to a
// placeholder, e.g. `IN ($p1,$p2)` or `NOT IN ($p3)`. Only lists made purely of
// $pN placeholders are matched, so subqueries such as `IN (SELECT ...)` and
// SurrealQL arrays are left alone.
var inListRe = regexp.MustCompile(`(?i)\bIN\s*\(\s*(\$p\d+(?:\s*,\s*\$p\d+)*)\s*\)`)

// inEmptyListRe matches `IN (NULL)`, which GORM emits for an empty slice.
var inEmptyListRe = regexp.MustCompile(`(?i)\bIN\s*\(\s*NULL\s*\)`)

// rewriteInLists turns SQL value lists into SurrealQL arrays:
//
//	`name` IN ($p1,$p2)  →  `name` IN [$p1, $p2]
//	`name` IN (NULL)     →  `name` IN []
//
// In SurrealQL `(a, b)` is not a list, so without this rewrite
// db.Where("name IN ?", names) fails with a parse error. Single-field
// `IN (SELECT …)` subqueries are rewritten too, see rewriteInSubqueries.
func rewriteInLists(sql string) string {
	sql = inListRe.ReplaceAllStringFunc(sql, func(m string) string {
		inner := inListRe.FindStringSubmatch(m)[1]
		return "IN [" + placeholderListRe.ReplaceAllString(inner, ", ") + "]"
	})
	sql = inEmptyListRe.ReplaceAllString(sql, "IN []")
	return rewriteInSubqueries(sql)
}

var placeholderListRe = regexp.MustCompile(`\s*,\s*`)

// inSubqueryRe matches the start of an `IN (SELECT …` subquery.
var inSubqueryRe = regexp.MustCompile(`(?i)\bIN\s*\(\s*SELECT\s+`)

// rewriteInSubqueries makes `x IN (SELECT col FROM …)` compare against the
// column's values: a SurrealQL SELECT returns objects ({col: …}), so the
// subquery becomes `SELECT VALUE col FROM …`. Only single-field projections
// are rewritten (not `*`, not several fields, not already VALUE).
func rewriteInSubqueries(sql string) string {
	locs := inSubqueryRe.FindAllStringIndex(sql, -1)
	if locs == nil {
		return sql
	}
	var b strings.Builder
	prev := 0
	for _, l := range locs {
		b.WriteString(sql[prev:l[1]])
		prev = l[1]
		rest := sql[l[1]:]
		from := topLevelIndex(rest, []string{"FROM"})
		if from <= 0 {
			continue
		}
		proj := strings.TrimSpace(rest[:from])
		if proj == "*" || strings.HasSuffix(proj, ".*") || wordAt(proj, 0, "VALUE") || hasTopLevelComma(proj) {
			continue
		}
		b.WriteString("VALUE ")
	}
	b.WriteString(sql[prev:])
	return b.String()
}
