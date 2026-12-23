package surrealdb

import (
	"regexp"
	"strings"
)

// Scalar subqueries.
//
// In SQL a parenthesised SELECT that projects one expression and is used as a
// value — an operand of a comparison or arithmetic, or the value of a SET
// assignment — is a scalar: the single value of its single row. In SurrealQL a
// subquery is always an array of row objects, so
//
//	age >= (SELECT AVG(age) FROM users WHERE …)
//	SET name = (SELECT name FROM companies WHERE companies.id = users.company_id)
//
// compare with / store `[{ … }]`. rewriteScalarSubqueries turns such a
// subquery into the value of its first row:
//
//	(SELECT AVG(age) AS __scalar FROM users WHERE … GROUP ALL)[0].__scalar
//	(SELECT name AS __scalar FROM companies WHERE record::id(id) = $parent.company_id LIMIT 1)[0].__scalar
//
// Details:
//
//   - an aggregate projection gets GROUP ALL (one row over the whole set);
//     the aggregate itself is translated later by rewriteAggregates;
//   - any other projection gets LIMIT 1 unless it already has a LIMIT;
//   - the projection is aliased rather than selected with VALUE because
//     SurrealDB 3.x returns `{count: n}` for SELECT VALUE count() … GROUP ALL;
//   - no row gives NONE, which compares like SQL's NULL (no match);
//   - a correlated reference to the enclosing table (`users.company_id`,
//     any qualifier other than the subquery's own table or alias) becomes
//     `$parent.company_id`, and the subquery's own qualifier is dropped;
//   - in a correlated equality, the `id` of a table keyed by a plain integer
//     or string (record_key.go) is compared through record::id(…), since the
//     foreign key on the other side holds the plain key.
//
// Subqueries that are not in value position — IN (SELECT …), EXISTS, FROM
// (SELECT …), function arguments, projections — and subqueries already written
// in SurrealQL (SELECT VALUE …) or projecting several columns are left as they
// are. Nested subqueries are translated innermost first.
func rewriteScalarSubqueries(sql string, d *Dialector) string {
	if !strings.Contains(strings.ToUpper(sql), "SELECT") {
		return sql
	}
	var b strings.Builder
	prev := 0
	for i := 0; i < len(sql); i++ {
		switch sql[i] {
		case '\'', '"', '`':
			i = skipQuoted(sql, i) - 1
			continue
		case '(':
		default:
			continue
		}
		inner := strings.TrimSpace(sql[i+1:])
		if !wordAt(inner, 0, "SELECT") {
			continue
		}
		closeAt := matchingParen(sql, i)
		if closeAt < 0 {
			return sql
		}
		if !scalarPosition(sql[:i], sql[closeAt+1:]) {
			continue // e.g. IN (SELECT …): nested scalars are handled when the scan reaches them
		}
		body := rewriteScalarSubqueries(sql[i+1:closeAt], d)
		repl, ok := translateScalarSubquery(strings.TrimSpace(body), d)
		if !ok {
			continue
		}
		b.WriteString(sql[prev:i])
		b.WriteString(repl)
		prev = closeAt + 1
		i = closeAt
	}
	if prev == 0 {
		return sql
	}
	b.WriteString(sql[prev:])
	return b.String()
}

// scalarPosition reports whether a parenthesised subquery between before and
// after is used as a value: the previous token is a comparison, arithmetic or
// assignment operator, or the next one is a comparison operator.
func scalarPosition(before, after string) bool {
	p := strings.TrimRight(before, " \t\r\n")
	if p != "" {
		switch p[len(p)-1] {
		case '=', '<', '>', '+', '*', '/':
			return true
		case '-':
			return !strings.HasSuffix(p, "<-") // graph traversal, not minus
		}
	}
	a := strings.TrimLeft(after, " \t\r\n")
	if a == "" {
		return false
	}
	switch a[0] {
	case '=', '<', '>':
		return !strings.HasPrefix(a, "<-")
	case '!':
		return strings.HasPrefix(a, "!=")
	}
	return false
}

// scalarAlias names the single projected value of a translated subquery.
const scalarAlias = "__scalar"

// translateScalarSubquery translates the body of one scalar subquery (see
// rewriteScalarSubqueries). ok is false for a shape it leaves alone.
func translateScalarSubquery(sub string, d *Dialector) (string, bool) {
	head := selectHeadRe.FindStringIndex(sub)
	if head == nil {
		return "", false
	}
	rest := sub[head[1]:]
	from := topLevelIndex(rest, []string{"FROM"})
	if from <= 0 {
		return "", false
	}
	proj := strings.TrimSpace(rest[:from])
	if proj == "*" || wordAt(proj, 0, "VALUE") || wordAt(proj, 0, "DISTINCT") || hasTopLevelComma(proj) {
		return "", false
	}
	proj = trailingAliasRe.ReplaceAllString(proj, "")
	tail, own := decorrelate(rest[from:], d) // "FROM …"
	for q := range own {
		proj = stripTablePrefix(proj, q)
	}

	q := "SELECT " + proj + " AS " + scalarAlias + " " + strings.TrimSpace(tail)
	switch {
	case isAggregateSelect(sub):
		if !hasTopLevelGroup(q) {
			q = insertGroupAll(q)
		}
	case topLevelIndex(q, []string{"LIMIT"}) < 0:
		q = insertLimitOne(q)
	}
	return "(" + q + ")[0]." + scalarAlias, true
}

// insertLimitOne adds LIMIT 1 where SurrealQL expects it: before START /
// OFFSET / FETCH and the statement options.
func insertLimitOne(q string) string {
	if i := topLevelIndex(q, []string{"START", "OFFSET", "FETCH", "TIMEOUT", "PARALLEL", "EXPLAIN"}); i >= 0 {
		return strings.TrimRight(q[:i], " ") + " LIMIT 1 " + q[i:]
	}
	return strings.TrimRight(q, " ") + " LIMIT 1"
}

// decorrelate rewrites the `FROM t [alias] …` part of a scalar subquery and
// returns it with the qualifiers that name the subquery's own table (t and its
// alias). The alias is dropped (SurrealQL has none) along with every own
// qualifier in the conditions. When the conditions reference exactly one other
// (enclosing) table, those references become $parent.<col>, and the record id
// of a plain-keyed table compared with a column of the other side is unwrapped
// with record::id.
func decorrelate(tail string, d *Dialector) (string, map[string]bool) {
	m := existsFromRe.FindStringSubmatch(tail[len("FROM"):])
	if m == nil {
		return tail, nil
	}
	tableTok, alias, rest := m[1], m[2], m[3]
	if alias != "" && existsAliasKeywords[strings.ToUpper(alias)] {
		rest = alias + " " + rest
		alias = ""
	}
	table := strings.Trim(tableTok, "`")
	own := map[string]bool{table: true}
	if alias != "" {
		own[strings.Trim(alias, "`")] = true
	}
	outer := ""
	if outers := outerQualifiers(rest, own); len(outers) == 1 {
		for q := range outers {
			outer = q
		}
	}

	if outer != "" {
		rest = mapCorrelatedConds(rest, own, outer, table, d)
		rest = replaceQualifier(rest, outer, "$parent.")
	}
	for q := range own {
		rest = stripTablePrefix(rest, q)
	}
	return strings.TrimSpace("FROM " + tableTok + " " + rest), own
}

// mapCorrelatedConds applies mapCorrelatedKey to each top-level AND condition
// of the WHERE in rest (`WHERE … [ORDER BY …]`).
func mapCorrelatedConds(rest string, own map[string]bool, outer, table string, d *Dialector) string {
	where := topLevelIndex(rest, []string{"WHERE"})
	if where < 0 {
		return rest
	}
	start := where + len("WHERE")
	end := len(rest)
	if e := topLevelIndex(rest[start:], trailingClauseKeywords); e >= 0 {
		end = start + e
	}
	conds := splitTopLevelAnd(rest[start:end])
	for i, c := range conds {
		conds[i] = mapCorrelatedKey(strings.TrimSpace(c), own, outer, table, d)
	}
	out := rest[:start] + " " + strings.Join(conds, " AND ")
	if end < len(rest) {
		out += " " + strings.TrimLeft(rest[end:], " ")
	}
	return out
}

// correlatedEqRe splits `l = r` (one equality between two operands).
var correlatedEqRe = regexp.MustCompile(`^(\S+)\s*=\s*(\S+)$`)

// mapCorrelatedKey rewrites `own.id = outer.fk` (either order) to compare the
// plain key: record::id(own.id) when the subquery's table is keyed by a plain
// value, and likewise record::id(outer.id) for the enclosing table's id.
func mapCorrelatedKey(c string, own map[string]bool, outer, table string, d *Dialector) string {
	m := correlatedEqRe.FindStringSubmatch(c)
	if m == nil {
		return c
	}
	l, r := m[1], m[2]
	lOwn, rOwn := isOwnColumn(l, own), isOwnColumn(r, own)
	lOut, rOut := isOuterColumn(l, own), isOuterColumn(r, own)
	if !(lOwn && rOut || lOut && rOwn) {
		return c
	}
	plain := func(k keyKind) bool { return k == keyInteger || k == keyString }
	wrap := func(col, tbl string) string {
		if bareField(col) == "id" && plain(d.tableKeyKind(tbl)) {
			return "record::id(" + col + ")"
		}
		return col
	}
	tableOf := func(col string, isOwn bool) string {
		if isOwn {
			return table
		}
		return outer
	}
	lw, rw := wrap(l, tableOf(l, lOwn)), wrap(r, tableOf(r, rOwn))
	if bareField(l) == "id" && bareField(r) == "id" {
		return c // record id against record id
	}
	return lw + " = " + rw
}
