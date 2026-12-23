package surrealdb

import (
	"fmt"
	"regexp"
	"strings"
)

// This file holds the text-level SQL → SurrealQL translations executeSQL
// applies to every statement (built by GORM or written by the user in
// Where/Raw strings). Each one only touches SQL constructs that are not valid
// SurrealQL, so statements already written in SurrealQL pass through unchanged.

// rewriteSQLText applies the SQL → SurrealQL rewrites that do not depend on
// the GORM statement (value lists, aggregates, GROUP ALL for counts, OFFSET,
// NULL checks, NOT, LIKE). executeSQL does the same plus statement-aware
// rewrites; the database/sql bridge (db.Row/db.Rows, see sqldriver.go) uses
// this. params are the bound $pN values; rewriteLike adds its own.
func rewriteSQLText(sql string, params map[string]interface{}) string {
	sql = rewriteExists(sql)
	sql = rewriteInLists(sql)
	sql = rewriteScalarSubqueries(sql, nil)
	isCount := isAggregateSelect(sql)
	sql = rewriteAggregates(sql)
	if isCount && !hasTopLevelGroup(sql) {
		sql = insertGroupAll(sql)
	}
	sql = strings.ReplaceAll(sql, " OFFSET ", " START ")
	sql = widenNullChecks(sql)
	sql = rewriteNot(sql)
	return rewriteLike(sql, params)
}

// stripTablePrefix drops the `table`. / table. qualifier from column
// references: in SurrealQL `users`.`name` is a path into a field `users`.
func stripTablePrefix(sql, table string) string {
	if table == "" {
		return sql
	}
	sql = strings.ReplaceAll(sql, "`"+table+"`.", "")
	re := regexp.MustCompile(`(^|[^\w$])` + regexp.QuoteMeta(table) + `\.`)
	return re.ReplaceAllString(sql, "$1")
}

// skipQuoted returns the index just past the quoted literal or identifier that
// starts at s[i] ('…', "…" or `…`; a backslash escapes the next byte).
func skipQuoted(s string, i int) int {
	q := s[i]
	for j := i + 1; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case q:
			return j + 1
		}
	}
	return len(s)
}

// mapOutsideQuotes applies fn to every part of s that is not inside a '…' or
// "…" string literal. Backtick identifiers are left in place (fn sees them).
func mapOutsideQuotes(s string, fn func(string) string) string {
	var b strings.Builder
	start := 0
	for i := 0; i < len(s); {
		if s[i] == '\'' || s[i] == '"' {
			b.WriteString(fn(s[start:i]))
			j := skipQuoted(s, i)
			b.WriteString(s[i:j])
			i, start = j, j
			continue
		}
		i++
	}
	b.WriteString(fn(s[start:]))
	return b.String()
}

func isIdentByte(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// wordAt reports whether s has the keyword w (case-insensitive) at i, delimited
// by non-identifier bytes on both sides.
func wordAt(s string, i int, w string) bool {
	if i < 0 || i+len(w) > len(s) || !strings.EqualFold(s[i:i+len(w)], w) {
		return false
	}
	if i > 0 && isIdentByte(s[i-1]) {
		return false
	}
	return i+len(w) == len(s) || !isIdentByte(s[i+len(w)])
}

// trailingClauseKeywords end a WHERE condition at the top level.
var trailingClauseKeywords = []string{"ORDER BY", "GROUP BY", "GROUP ALL", "SPLIT", "LIMIT", "START", "FETCH", "TIMEOUT", "PARALLEL", "EXPLAIN", "RETURN"}

// topLevelIndex returns the index of the first of the keywords that appears in
// s outside quotes and parentheses, or -1.
func topLevelIndex(s string, keywords []string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\'', '"', '`':
			i = skipQuoted(s, i) - 1
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		default:
			if depth == 0 {
				for _, k := range keywords {
					if wordAt(s, i, k) {
						return i
					}
				}
			}
		}
	}
	return -1
}

var (
	selectHeadRe    = regexp.MustCompile(`(?is)^\s*SELECT\s+`)
	sqlAggregateRe  = regexp.MustCompile(`(?i)^(?:count|sum|avg|min|max)\s*\(`)
	trailingAliasRe = regexp.MustCompile(`(?is)\s+AS\s+\S+\s*$`)
)

// isAggregateSelect reports whether sql (still in SQL form) is a SELECT whose
// projection is made only of SQL aggregate calls — count/sum/avg/min/max —
// e.g. `SELECT sum(age) FROM users WHERE …`. SurrealQL computes those per
// record unless the statement groups, so such a SELECT needs GROUP ALL.
func isAggregateSelect(sql string) bool {
	loc := selectHeadRe.FindStringIndex(sql)
	if loc == nil {
		return false
	}
	rest := sql[loc[1]:]
	from := topLevelIndex(rest, []string{"FROM"})
	if from <= 0 {
		return false
	}
	for _, item := range splitTopLevelCommas(rest[:from]) {
		item = trailingAliasRe.ReplaceAllString(strings.TrimSpace(item), "")
		if !sqlAggregateRe.MatchString(item) {
			return false
		}
	}
	return true
}

// splitTopLevelCommas splits s at commas outside quotes and brackets.
func splitTopLevelCommas(s string) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'', '"', '`':
			i = skipQuoted(s, i) - 1
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, s[start:i])
				start = i + 1
			}
		}
	}
	return append(parts, s[start:])
}

// hasTopLevelComma reports whether s has a comma outside quotes and brackets.
func hasTopLevelComma(s string) bool {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'', '"', '`':
			i = skipQuoted(s, i) - 1
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		case ',':
			if depth == 0 {
				return true
			}
		}
	}
	return false
}

// insertGroupAll adds GROUP ALL to an aggregate SELECT, in the position
// SurrealQL requires: before ORDER BY / LIMIT / START / FETCH. (GORM's
// Count() with Limit() would otherwise send `… LIMIT 1 GROUP ALL`.)
func insertGroupAll(sql string) string {
	if i := topLevelIndex(sql, []string{"ORDER BY", "LIMIT", "START", "FETCH", "TIMEOUT", "PARALLEL", "EXPLAIN"}); i >= 0 {
		return strings.TrimRight(sql[:i], " ") + " GROUP ALL " + sql[i:]
	}
	return strings.TrimRight(sql, " ") + " GROUP ALL"
}

// hasTopLevelGroup reports whether the statement already groups (GROUP BY or
// GROUP ALL) outside any subquery.
func hasTopLevelGroup(sql string) bool {
	return topLevelIndex(sql, []string{"GROUP BY", "GROUP ALL"}) >= 0
}

var (
	countStarRe     = regexp.MustCompile(`(?i)\bcount\(\s*(?:\*|1)\s*\)`)
	countDistinctRe = regexp.MustCompile(`(?i)\bcount\(\s*distinct\s*\(?\s*((?:` + "`[^`]+`" + `|[\w.])+)\s*\)?\s*\)`)
	// aggregateFuncRe matches a bare SQL aggregate call (not math::sum, not
	// a.sum, not checksum).
	aggregateFuncRe = regexp.MustCompile(`(?i)(^|[^:\w.])(sum|avg|min|max)\s*\(`)
	aggregateNames  = map[string]string{"sum": "math::sum(", "avg": "math::mean(", "min": "math::min(", "max": "math::max("}
)

// rewriteAggregates translates SQL aggregate functions to SurrealQL:
// count(*)/count(1) → count(), COUNT(DISTINCT(c)) →
// array::len(array::distinct(array::group(c))) AS count, sum → math::sum,
// avg → math::mean, min → math::min, max → math::max. String literals are
// left alone.
func rewriteAggregates(sql string) string {
	return mapOutsideQuotes(sql, func(s string) string {
		s = countStarRe.ReplaceAllString(s, "count()")
		s = rewriteCountDistinct(s)
		return aggregateFuncRe.ReplaceAllStringFunc(s, func(m string) string {
			sub := aggregateFuncRe.FindStringSubmatch(m)
			return sub[1] + aggregateNames[strings.ToLower(sub[2])]
		})
	})
}

var asAliasRe = regexp.MustCompile(`(?i)^\s+AS\s`)

// rewriteCountDistinct counts distinct values the SurrealQL way. The result is
// aliased `count` (what GORM's Count reads) unless the SQL already aliases it.
func rewriteCountDistinct(s string) string {
	locs := countDistinctRe.FindAllStringSubmatchIndex(s, -1)
	if locs == nil {
		return s
	}
	var b strings.Builder
	prev := 0
	for _, l := range locs {
		b.WriteString(s[prev:l[0]])
		b.WriteString("array::len(array::distinct(array::group(" + s[l[2]:l[3]] + ")))")
		if !asAliasRe.MatchString(s[l[1]:]) {
			b.WriteString(" AS count")
		}
		prev = l[1]
	}
	b.WriteString(s[prev:])
	return b.String()
}

// nullCheckRe matches `col` IS [NOT] NULL (or `t`.`col`, or a bare col / t.col
// as written in a raw condition), optionally already followed by the matching
// NONE check. A $param operand is matched too, so that it can be skipped.
var nullCheckRe = regexp.MustCompile("((?:`[^`]+`|\\$?\\w+)(?:\\.(?:`[^`]+`|\\w+))?)\\s+IS\\s+(NOT\\s+)?NULL(\\s+(?:OR|AND)\\s+(?:`[^`]+`|\\w+)(?:\\.(?:`[^`]+`|\\w+))?\\s+IS\\s+(?:NOT\\s+)?NONE)?")

// widenNullChecks makes GORM's `col` IS NULL also match NONE: in SurrealDB a
// field that was never set is NONE, which is not equal to NULL. This is what
// keeps soft-delete filters (`deleted_at` IS NULL) and Where(map{"x": nil})
// working on records that never had the field.
//
//	`c` IS NULL      →  (`c` IS NULL OR `c` IS NONE)
//	`c` IS NOT NULL  →  (`c` IS NOT NULL AND `c` IS NOT NONE)
func widenNullChecks(sql string) string {
	return mapOutsideQuotes(sql, func(s string) string {
		return nullCheckRe.ReplaceAllStringFunc(s, func(m string) string {
			sub := nullCheckRe.FindStringSubmatch(m)
			if sub[3] != "" || strings.HasPrefix(sub[1], "$") {
				return m
			}
			if sub[2] != "" {
				return "(" + sub[1] + " IS NOT NULL AND " + sub[1] + " IS NOT NONE)"
			}
			return "(" + sub[1] + " IS NULL OR " + sub[1] + " IS NONE)"
		})
	})
}

// likeRe matches `<operand> [NOT] LIKE|ILIKE <pattern>` where the operand is a
// (possibly qualified or backticked) field, optionally wrapped in one function
// call, and the pattern is a $pN parameter or a string literal.
var likeRe = regexp.MustCompile(`(?i)((?:\w+\(\s*)?(?:` + "`[^`]+`" + `|\w+)(?:\.(?:` + "`[^`]+`" + `|\w+))*(?:\s*\))?)\s+(NOT\s+)?(I?LIKE)\s+(\$p\d+|'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*")`)

// likePatternToRegex converts an SQL LIKE pattern into an anchored regular
// expression: % → .*, _ → ., a backslash escapes the next character, every
// other character matches itself.
func likePatternToRegex(pattern string, caseInsensitive bool) string {
	var b strings.Builder
	b.WriteString("(?s")
	if caseInsensitive {
		b.WriteString("i")
	}
	b.WriteString(")^")
	rs := []rune(pattern)
	for i := 0; i < len(rs); i++ {
		switch r := rs[i]; r {
		case '%':
			b.WriteString(".*")
		case '_':
			b.WriteString(".")
		case '\\':
			if i+1 < len(rs) {
				i++
				b.WriteString(regexp.QuoteMeta(string(rs[i])))
			} else {
				b.WriteString(`\\`)
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteString("$")
	return b.String()
}

// unquoteSQLString strips the quotes of a '…' or "…" literal and resolves
// backslash escapes and doubled quotes.
func unquoteSQLString(lit string) string {
	q := lit[0]
	body := lit[1 : len(lit)-1]
	var b strings.Builder
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c == '\\' && i+1 < len(body) {
			i++
			// Keep the escape for LIKE metacharacters so they stay literal.
			if body[i] == '%' || body[i] == '_' || body[i] == '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(body[i])
			continue
		}
		if c == q && i+1 < len(body) && body[i+1] == q {
			i++
		}
		b.WriteByte(c)
	}
	return b.String()
}

// rewriteLike translates SQL LIKE / NOT LIKE / ILIKE into SurrealQL, which has
// no LIKE operator:
//
//	name LIKE $p1       →  string::matches(name, $like1)
//	name NOT LIKE 'a%'  →  !string::matches(name, $like2)
//	name ILIKE $p1      →  string::matches(name, $like3)   (case-insensitive)
//
// The pattern becomes an anchored regex in a new parameter (% → .*, _ → .,
// backslash escapes; see likePatternToRegex). LIKE is case-sensitive, as in
// standard SQL and PostgreSQL; use ILIKE for a case-insensitive match. A $pN
// pattern whose value is not a string is left untranslated.
func rewriteLike(sql string, params map[string]interface{}) string {
	if !strings.Contains(strings.ToUpper(sql), "LIKE") {
		return sql
	}
	n := 0
	return likeRe.ReplaceAllStringFunc(sql, func(m string) string {
		sub := likeRe.FindStringSubmatch(m)
		operand, not, op, rhs := sub[1], sub[2] != "", strings.ToUpper(sub[3]), sub[4]
		var pattern string
		if strings.HasPrefix(rhs, "$p") {
			v, ok := params[rhs[1:]]
			s, isStr := v.(string)
			if !ok || !isStr {
				return m
			}
			pattern = s
		} else {
			pattern = unquoteSQLString(rhs)
		}
		n++
		name := fmt.Sprintf("like%d", n)
		for params[name] != nil {
			n++
			name = fmt.Sprintf("like%d", n)
		}
		params[name] = likePatternToRegex(pattern, op == "ILIKE")
		out := "string::matches(" + operand + ", $" + name + ")"
		if not {
			out = "!" + out
		}
		return out
	})
}

// rewriteNot translates SQL's prefix NOT, which SurrealQL does not have, into
// the ! operator over a parenthesised predicate:
//
//	WHERE NOT name = $p1             →  WHERE !(name = $p1)
//	AND NOT (a = $p1 AND b = $p2)    →  AND !((a = $p1 AND b = $p2))
//
// Only a NOT in condition position (after WHERE, AND, OR, ON, HAVING or an
// opening parenthesis) is rewritten, so NOT IN, NOT LIKE, IS NOT and
// NOT NONE comparisons are untouched. The predicate extends to the next
// top-level AND/OR, closing parenthesis or trailing clause (ORDER BY, LIMIT…).
func rewriteNot(sql string) string {
	if !strings.Contains(strings.ToUpper(sql), "NOT") {
		return sql
	}
	var b strings.Builder
	for i := 0; i < len(sql); {
		c := sql[i]
		if c == '\'' || c == '"' || c == '`' {
			j := skipQuoted(sql, i)
			b.WriteString(sql[i:j])
			i = j
			continue
		}
		if wordAt(sql, i, "NOT") && conditionPosition(sql[:i]) {
			k := i + 3
			for k < len(sql) && sql[k] == ' ' {
				k++
			}
			end := predicateEnd(sql, k)
			b.WriteString("!(" + rewriteNot(strings.TrimRight(sql[k:end], " ")) + ")")
			if end > 0 && sql[end-1] == ' ' {
				b.WriteByte(' ')
			}
			i = end
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

// conditionPosition reports whether a NOT preceded by prefix starts a
// condition (rather than being part of NOT IN / IS NOT / NOT LIKE).
func conditionPosition(prefix string) bool {
	p := strings.TrimRight(prefix, " \t\n")
	if p == "" {
		return false
	}
	if last := p[len(p)-1]; last == '(' || last == '!' {
		return true
	}
	j := len(p)
	for j > 0 && isIdentByte(p[j-1]) {
		j--
	}
	switch strings.ToUpper(p[j:]) {
	case "WHERE", "AND", "OR", "ON", "HAVING", "NOT":
		return true
	}
	return false
}

// predicateEnd returns the end index of the predicate that starts at s[i].
func predicateEnd(s string, i int) int {
	depth := 0
	for j := i; j < len(s); j++ {
		switch c := s[j]; c {
		case '\'', '"', '`':
			j = skipQuoted(s, j) - 1
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				return j
			}
			depth--
		case ';':
			if depth == 0 {
				return j
			}
		default:
			if depth == 0 && j > i && (wordAt(s, j, "AND") || wordAt(s, j, "OR")) {
				return j
			}
			if depth == 0 && j > i {
				for _, k := range trailingClauseKeywords {
					if wordAt(s, j, k) {
						return j
					}
				}
			}
		}
	}
	return len(s)
}
