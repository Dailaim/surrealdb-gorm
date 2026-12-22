package surrealdb

import "regexp"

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
// db.Where("name IN ?", names) fails with a parse error.
func rewriteInLists(sql string) string {
	sql = inListRe.ReplaceAllStringFunc(sql, func(m string) string {
		inner := inListRe.FindStringSubmatch(m)[1]
		return "IN [" + placeholderListRe.ReplaceAllString(inner, ", ") + "]"
	})
	return inEmptyListRe.ReplaceAllString(sql, "IN []")
}

var placeholderListRe = regexp.MustCompile(`\s*,\s*`)
