package surrealdb

import (
	"regexp"
	"strings"
)

// rewriteExists translates SQL `EXISTS (SELECT … FROM t WHERE …)` predicates,
// which SurrealQL does not have. GORM emits them for association operations on
// many2many relationships (generics `Set(...).Update` with
// clause.Association: `UPDATE langs … WHERE EXISTS (SELECT 1 FROM user_langs
// WHERE user_langs.lang_code = langs.code AND EXISTS (SELECT 1 FROM users WHERE
// users.id = user_langs.user_id))`, and the matching join-table DELETE).
//
// Nested EXISTS are translated innermost first. A subquery correlated with the
// enclosing statement by exactly one equality `t.col = outer.col` (the other
// conditions only on t) is decorrelated into a semi-join:
//
//	EXISTS (SELECT 1 FROM t WHERE t.a = o.b AND t.c = $p1)
//	→ (o.b IN (SELECT VALUE a FROM t WHERE c = $p1))
//
// so the key mapping of `IN (SELECT VALUE …)` subqueries (unwrapSubqueryKeys:
// record ids of plain-key tables vs. the integer/string keys foreign keys
// hold) applies. Any other EXISTS becomes a test on the rows of the subquery,
// with references to one enclosing table turned into $parent:
//
//	EXISTS (SELECT 1 FROM t WHERE t.a > o.b)
//	→ (array::len((SELECT VALUE 1 FROM t WHERE a > $parent.b LIMIT 1)) > 0)
//
// SQL without EXISTS subqueries is returned unchanged.
func rewriteExists(sql string) string {
	if !strings.Contains(strings.ToUpper(sql), "EXISTS") {
		return sql
	}
	var b strings.Builder
	prev := 0
	for i := 0; i < len(sql); i++ {
		switch sql[i] {
		case '\'', '"', '`':
			i = skipQuoted(sql, i) - 1
			continue
		}
		if !wordAt(sql, i, "EXISTS") {
			continue
		}
		open := i + len("EXISTS")
		for open < len(sql) && sql[open] == ' ' {
			open++
		}
		if open >= len(sql) || sql[open] != '(' {
			continue
		}
		closeAt := matchingParen(sql, open)
		if closeAt < 0 {
			return sql
		}
		inner := strings.TrimSpace(sql[open+1 : closeAt])
		if !wordAt(inner, 0, "SELECT") {
			continue
		}
		inner = rewriteExists(inner)
		repl, ok := translateExists(inner)
		if !ok {
			repl = "EXISTS (" + inner + ")"
		}
		b.WriteString(sql[prev:i])
		b.WriteString(repl)
		prev = closeAt + 1
		i = closeAt
	}
	b.WriteString(sql[prev:])
	return b.String()
}

// matchingParen returns the index of the ')' closing the '(' at s[open], or -1.
func matchingParen(s string, open int) int {
	depth := 0
	for i := open; i < len(s); i++ {
		switch s[i] {
		case '\'', '"', '`':
			i = skipQuoted(s, i) - 1
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

var (
	// existsFromRe parses the FROM target of an EXISTS subquery: the table and
	// an optional alias, then what follows (WHERE …).
	existsFromRe = regexp.MustCompile("(?is)^\\s*(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)(?:\\s+(?:AS\\s+)?(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*))?\\s*(.*)$")
	// qualifiedRefRe matches a qualified column reference `q`.`c` / q.c,
	// capturing the qualifier (group 1 backticked, group 2 bare).
	qualifiedRefRe = regexp.MustCompile("(?:`([^`]+)`|(?:^|[^A-Za-z0-9_$`.:])([A-Za-z_][A-Za-z0-9_]*))\\.(?:`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)")
	// plainColumnRe is one column, optionally qualified.
	plainColumnRe = regexp.MustCompile("^(?:(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)\\.)?(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)$")
)

// existsAliasKeywords cannot be a table alias after FROM t.
var existsAliasKeywords = map[string]bool{
	"WHERE": true, "LIMIT": true, "ORDER": true, "GROUP": true, "START": true, "OFFSET": true,
	"FETCH": true, "JOIN": true, "INNER": true, "LEFT": true, "RIGHT": true, "SPLIT": true,
	"TIMEOUT": true, "PARALLEL": true, "WITH": true,
}

// translateExists translates the subquery of one EXISTS (see rewriteExists).
// ok is false when the subquery has a shape it does not handle (joins,
// grouping, several tables).
func translateExists(sub string) (string, bool) {
	from := topLevelIndex(sub, []string{"FROM"})
	if from < 0 {
		return "", false
	}
	m := existsFromRe.FindStringSubmatch(sub[from+len("FROM"):])
	if m == nil {
		return "", false
	}
	tableTok, alias, rest := m[1], m[2], m[3]
	if alias != "" && existsAliasKeywords[strings.ToUpper(alias)] {
		rest = alias + " " + rest
		alias = ""
	}
	own := map[string]bool{strings.Trim(tableTok, "`"): true}
	if alias != "" {
		own[strings.Trim(alias, "`")] = true
	}

	rest = strings.TrimSpace(rest)
	var cond string
	if wordAt(rest, 0, "WHERE") {
		cond = rest[len("WHERE"):]
		rest = ""
		if end := topLevelIndex(cond, []string{"ORDER BY", "GROUP BY", "GROUP ALL", "LIMIT", "START", "OFFSET", "FETCH", "SPLIT"}); end >= 0 {
			cond, rest = cond[:end], cond[end:]
		}
		cond = strings.TrimSpace(cond)
	}
	// Only a LIMIT may follow (it does not change whether a row exists).
	if rest = strings.TrimSpace(rest); rest != "" && !wordAt(rest, 0, "LIMIT") {
		return "", false
	}

	var (
		outerRef, ownCol string
		filters          []string
		correlated       []string
		outers           = map[string]bool{}
	)
	if cond != "" {
		for _, c := range splitTopLevelAnd(cond) {
			c = strings.TrimSpace(c)
			refs := outerQualifiers(c, own)
			if len(refs) == 0 {
				filters = append(filters, c)
				continue
			}
			for q := range refs {
				outers[q] = true
			}
			if outerRef == "" {
				if l, r, ok := strings.Cut(c, " = "); ok {
					l, r = strings.TrimSpace(l), strings.TrimSpace(r)
					if lo, ro := isOwnColumn(l, own), isOwnColumn(r, own); lo != ro {
						if ro {
							l, r = r, l
						}
						if isOuterColumn(r, own) {
							ownCol, outerRef = l, r
							continue
						}
					}
				}
			}
			correlated = append(correlated, c)
		}
	}

	strip := func(s string) string {
		for q := range own {
			s = stripTablePrefix(s, q)
		}
		return s
	}

	if outerRef != "" && len(correlated) == 0 {
		q := "SELECT VALUE " + strip(ownCol) + " FROM " + tableTok
		if len(filters) > 0 {
			q += " WHERE " + strip(strings.Join(filters, " AND "))
		}
		return "(" + outerRef + " IN (" + q + "))", true
	}

	// General form: correlated references to one enclosing table → $parent.
	if len(outers) > 1 {
		return "", false
	}
	conds := filters
	if outerRef != "" {
		conds = append(conds, ownCol+" = "+outerRef)
	}
	conds = append(conds, correlated...)
	where := strings.Join(conds, " AND ")
	for q := range outers {
		where = replaceQualifier(where, q, "$parent.")
	}
	q := "SELECT VALUE 1 FROM " + tableTok
	if where != "" {
		q += " WHERE " + strip(where)
	}
	return "(array::len((" + q + " LIMIT 1)) > 0)", true
}

// outerQualifiers returns the table qualifiers of column references in c that
// are not the subquery's own table (nor inside a nested subquery or a string).
func outerQualifiers(c string, own map[string]bool) map[string]bool {
	refs := map[string]bool{}
	for _, m := range qualifiedRefRe.FindAllStringSubmatch(maskNested(c), -1) {
		q := m[1]
		if q == "" {
			q = m[2]
		}
		if q != "" && !own[q] {
			refs[q] = true
		}
	}
	return refs
}

// maskNested blanks string literals and parenthesised SELECT subqueries in s,
// so only the references of the current query level remain.
func maskNested(s string) string {
	b := []byte(s)
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '\'', '"':
			j := skipQuoted(s, i)
			for k := i; k < j; k++ {
				b[k] = ' '
			}
			i = j - 1
		case '`':
			i = skipQuoted(s, i) - 1
		case '(':
			if inner := strings.TrimSpace(s[i+1:]); wordAt(inner, 0, "SELECT") {
				if j := matchingParen(s, i); j > 0 {
					for k := i; k <= j; k++ {
						b[k] = ' '
					}
					i = j
				}
			}
		}
	}
	return string(b)
}

// isOwnColumn reports whether s is a single column of the subquery's table
// (unqualified, or qualified by the table or its alias).
func isOwnColumn(s string, own map[string]bool) bool {
	m := plainColumnRe.FindStringSubmatch(s)
	return m != nil && (m[1] == "" || own[strings.Trim(m[1], "`")])
}

// isOuterColumn reports whether s is a single column qualified by another
// table than the subquery's own.
func isOuterColumn(s string, own map[string]bool) bool {
	m := plainColumnRe.FindStringSubmatch(s)
	return m != nil && m[1] != "" && !own[strings.Trim(m[1], "`")]
}

// replaceQualifier replaces the qualifier `q`. / q. of column references in s
// (outside string literals) with repl.
func replaceQualifier(s, q, repl string) string {
	re := regexp.MustCompile("(^|[^A-Za-z0-9_$`.:])(?:`" + regexp.QuoteMeta(q) + "`|" + regexp.QuoteMeta(q) + ")\\.")
	return mapOutsideQuotes(s, func(part string) string {
		return re.ReplaceAllString(part, "${1}"+strings.ReplaceAll(repl, "$", "$$"))
	})
}
