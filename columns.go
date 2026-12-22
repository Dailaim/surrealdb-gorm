package surrealdb

import (
	"sort"
	"strings"
)

// newRowsFor is newRows with the columns in the order of the query's SELECT
// projection. SurrealDB returns each row as an object (a map once decoded),
// which loses the field order, while Row().Scan(&a, &b) assigns by position.
func newRowsFor(query string, result interface{}) *sdRows {
	r := newRows(result)
	if len(r.columns) > 1 {
		r.columns = orderColumns(selectProjection(query), r.columns)
	}
	return r
}

// orderColumns returns cols (sorted) reordered so the names listed in
// projection come first, in projection order; the other columns (`*`,
// unaliased expressions whose result key differs from their text) follow in
// alphabetical order.
func orderColumns(projection []string, cols []string) []string {
	if len(projection) == 0 {
		return cols
	}
	present := make(map[string]bool, len(cols))
	for _, c := range cols {
		present[c] = true
	}
	out := make([]string, 0, len(cols))
	used := make(map[string]bool, len(cols))
	for _, p := range projection {
		if present[p] && !used[p] {
			out = append(out, p)
			used[p] = true
		}
	}
	rest := make([]string, 0, len(cols)-len(out))
	for _, c := range cols {
		if !used[c] {
			rest = append(rest, c)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// selectProjection returns the output names of a SELECT's projection: the
// alias of `expr AS alias`, otherwise the expression text without backticks.
// It returns nil for anything that is not a plain SELECT ... FROM.
func selectProjection(query string) []string {
	q := strings.TrimSpace(query)
	if len(q) < 7 || !strings.EqualFold(q[:7], "SELECT ") {
		return nil
	}
	q = strings.TrimSpace(q[7:])
	if len(q) >= 6 && strings.EqualFold(q[:6], "VALUE ") {
		return nil
	}

	var items []string
	depth, start := 0, 0
	var quote rune
	end := len(q)
scan:
	for i, r := range q {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"' || r == '`':
			quote = r
		case r == '(' || r == '[' || r == '{':
			depth++
		case r == ')' || r == ']' || r == '}':
			depth--
		case depth == 0 && r == ',':
			items = append(items, q[start:i])
			start = i + 1
		case depth == 0 && (r == ' ' || r == '\t' || r == '\n') && hasKeywordAt(q, i+1, "FROM"):
			end = i
			break scan
		}
	}
	items = append(items, q[start:end])

	names := make([]string, 0, len(items))
	for _, it := range items {
		it = strings.TrimSpace(it)
		if alias := topLevelAlias(it); alias != "" {
			it = alias
		}
		names = append(names, strings.ReplaceAll(it, "`", ""))
	}
	return names
}

// topLevelAlias returns the alias of `expr AS alias` (outside brackets and
// quotes), or "".
func topLevelAlias(item string) string {
	depth := 0
	var quote rune
	alias := ""
	for i, r := range item {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '\'' || r == '"' || r == '`':
			quote = r
		case r == '(' || r == '[' || r == '{':
			depth++
		case r == ')' || r == ']' || r == '}':
			depth--
		case depth == 0 && (r == ' ' || r == '\t') && hasKeywordAt(item, i+1, "AS"):
			alias = strings.TrimSpace(item[i+1+2:])
		}
	}
	return alias
}

// hasKeywordAt reports whether s has the keyword kw (any case) at i,
// followed by whitespace.
func hasKeywordAt(s string, i int, kw string) bool {
	j := i + len(kw)
	if j >= len(s) || !strings.EqualFold(s[i:j], kw) {
		return false
	}
	c := s[j]
	return c == ' ' || c == '\t' || c == '\n'
}
