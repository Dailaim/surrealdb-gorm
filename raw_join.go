package surrealdb

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"sort"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// SQL joins written in raw SQL.
//
// db.Raw("SELECT * FROM users INNER JOIN users Manager ON users.manager_id =
// Manager.id WHERE users.id = ?", id).Scan(&dest) (and Find, Rows, Row, or a
// Table("users JOIN pets ON …") source) is parsed into
//
//	SELECT <projection> FROM base [[AS] alias] <joins> [WHERE …] [ORDER BY …] [LIMIT …] [OFFSET …]
//
// and run through the same JOIN emulation as Joins("…") (join_emulate.go):
// parseRawJoins parses the joins, rawJoin.translate maps their ON conditions,
// joinChainSource combines the rows and projectionSegments maps the
// projection, so a row carries the base row's columns followed by each
// joined table's columns, as in SQL. Find decodes those rows with joinDecode;
// Scan/Rows read them through the database/sql bridge, which keeps repeated
// column names (users.id, Manager.id) in projection order (segmentRows), so
// gorm.Scan fills embedded and prefixed fields as it does for an SQL driver.
//
// RIGHT/FULL/CROSS/NATURAL joins, USING, GROUP BY / HAVING / DISTINCT /
// aggregates / UNION with joins, several FROM tables and joins outside a
// SELECT are an ErrUnsupportedSQL error, never a different result.

// rawJoinRowsKey marks, in Statement.Settings, a statement rewritten by
// rewriteRawJoinSelect for the rows path (rowCallback).
const rawJoinRowsKey = "surrealdb:raw_join_rows"

// rawJoinSelect is a parsed SELECT with SQL joins.
type rawJoinSelect struct {
	proj  string     // projection text
	table string     // base table
	alias string     // base alias ("" when none)
	joins []*rawJoin // parsed, not yet translated
	where string     // WHERE condition ("" when none)
	tail  string     // ORDER BY / LIMIT / START clauses, SurrealQL spelling
}

// rawJoinClauseEnds are the keywords allowed after the FROM … JOIN … part.
var rawJoinClauseEnds = map[string]bool{"WHERE": true, "ORDER": true, "LIMIT": true, "OFFSET": true, "START": true}

// rawJoinRejected are clauses a raw SELECT with joins cannot have.
var rawJoinRejected = map[string]bool{
	"GROUP": true, "HAVING": true, "UNION": true, "INTERSECT": true, "EXCEPT": true, "FETCH": true,
	"SPLIT": true, "WINDOW": true, "FOR": true, "INTO": true, "TIMEOUT": true, "PARALLEL": true,
	"EXPLAIN": true, "WITH": true, "OMIT": true, "VERSION": true, "TEMPFILES": true,
}

// rawJoinStartWords start the first join of a FROM part.
var rawJoinStartWords = map[string]bool{"JOIN": true, "INNER": true, "LEFT": true, "RIGHT": true, "FULL": true, "CROSS": true, "NATURAL": true}

// aggregateWords are SQL aggregate functions; over joined rows they would be
// computed per row, so they are rejected.
var aggregateWords = map[string]bool{"COUNT": true, "SUM": true, "AVG": true, "MIN": true, "MAX": true, "GROUP_CONCAT": true, "STRING_AGG": true, "ARRAY_AGG": true}

// afterDot reports whether toks[i] follows a "." (a path segment, not a keyword).
func afterDot(toks []sqlTok, i int) bool {
	for j := i - 1; j >= 0; j-- {
		if toks[j].kind == tokSpace {
			continue
		}
		return toks[j].text == "."
	}
	return false
}

// parseRawJoinSelect parses a statement with a top-level SQL JOIN. ok is false
// when sql has none (the statement is not a raw join).
func parseRawJoinSelect(sql string) (q *rawJoinSelect, ok bool, err error) {
	toks := tokenizeSQL(sql)
	hasJoin := false
	for i, t := range toks {
		if t.isWord("JOIN") && !afterDot(toks, i) {
			hasJoin = true
			break
		}
	}
	if !hasJoin {
		return nil, false, nil
	}
	var ns []int // non-space token indexes
	for i, t := range toks {
		if t.kind == tokPunct && t.text == ";" {
			return nil, true, errors.New("a JOIN in a statement list (SQL joins are emulated in a single SELECT)")
		}
		if t.kind != tokSpace {
			ns = append(ns, i)
		}
	}
	if !toks[ns[0]].isWord("SELECT") {
		return nil, true, fmt.Errorf("a JOIN in a %s statement (SQL joins are emulated in SELECT only)", strings.ToUpper(toks[ns[0]].text))
	}
	sel := ns[0]

	// FROM, then the clause boundaries.
	from := -1
	for _, i := range ns[1:] {
		if toks[i].isWord("FROM") && !afterDot(toks, i) {
			from = i
			break
		}
	}
	if from < 0 {
		return nil, true, errors.New("a JOIN without FROM")
	}
	q = &rawJoinSelect{proj: strings.TrimSpace(joinToks(toks[sel+1 : from]))}
	if err := checkJoinProjection(q.proj); err != nil {
		return nil, true, err
	}

	type clausePos struct {
		kw string
		at int
	}
	var clauses []clausePos
	for i := from + 1; i < len(toks); i++ {
		t := toks[i]
		if t.kind != tokWord || afterDot(toks, i) {
			continue
		}
		up := strings.ToUpper(t.text)
		if rawJoinRejected[up] {
			return nil, true, fmt.Errorf("%s in a SELECT with SQL joins", up)
		}
		if rawJoinClauseEnds[up] {
			if len(clauses) > 0 && clauses[len(clauses)-1].kw == up {
				continue
			}
			clauses = append(clauses, clausePos{up, i})
		}
	}
	fromEnd := len(toks)
	if len(clauses) > 0 {
		fromEnd = clauses[0].at
	}
	for _, t := range toks[from+1 : fromEnd] {
		if t.kind == tokPunct && t.text == "," {
			return nil, true, errors.New("several FROM tables with SQL joins (an SQL cross join)")
		}
	}

	// Base table, then the joins.
	joinAt := -1
	for i := from + 1; i < fromEnd; i++ {
		if toks[i].kind == tokWord && rawJoinStartWords[strings.ToUpper(toks[i].text)] && !afterDot(toks, i) {
			joinAt = i
			break
		}
	}
	if joinAt < 0 {
		return nil, true, errors.New("JOIN outside the FROM clause")
	}
	baseToks, alias, err := stripSourceAlias(toks[from+1:joinAt], "")
	if err != nil {
		return nil, true, err
	}
	var base []sqlTok
	for _, t := range baseToks {
		if t.kind != tokSpace {
			base = append(base, t)
		}
	}
	if len(base) != 1 || !isPlainIdent(base[0]) {
		return nil, true, fmt.Errorf("the base of a JOIN must be a table, got %q", strings.TrimSpace(joinToks(toks[from+1:joinAt])))
	}
	q.table, q.alias = identName(base[0]), alias
	q.joins, err = parseRawJoins(joinToks(toks[joinAt:fromEnd]))
	if err != nil {
		return nil, true, err
	}

	// WHERE and the tail.
	for k, c := range clauses {
		end := len(toks)
		if k+1 < len(clauses) {
			end = clauses[k+1].at
		}
		text := strings.TrimSpace(joinToks(toks[c.at:end]))
		switch c.kw {
		case "WHERE":
			if k != 0 {
				return nil, true, errors.New("WHERE after ORDER BY / LIMIT")
			}
			q.where = strings.TrimSpace(text[len("WHERE"):])
		case "OFFSET":
			q.tail += " START" + text[len("OFFSET"):]
		case "LIMIT":
			if strings.Contains(text, ",") {
				return nil, true, errors.New("LIMIT offset, count (use LIMIT … OFFSET …)")
			}
			q.tail += " " + text
		default:
			q.tail += " " + text
		}
	}
	q.tail = strings.TrimSpace(q.tail)
	return q, true, nil
}

// checkJoinProjection rejects projections that need grouping over joined
// rows: DISTINCT and aggregate functions.
func checkJoinProjection(proj string) error {
	toks := tokenizeSQL(proj)
	for i, t := range toks {
		if t.kind != tokWord || afterDot(toks, i) {
			continue
		}
		up := strings.ToUpper(t.text)
		if up == "DISTINCT" {
			return errors.New("DISTINCT in a SELECT with SQL joins")
		}
		if aggregateWords[up] {
			j := i + 1
			for j < len(toks) && toks[j].kind == tokSpace {
				j++
			}
			if j < len(toks) && toks[j].kind == tokGroup && toks[j].text[0] == '(' {
				return fmt.Errorf("aggregate %s() in a SELECT with SQL joins (it needs GROUP BY over the joined rows)", up)
			}
		}
	}
	if proj == "" {
		return errors.New("empty projection")
	}
	return nil
}

// buildRawJoinSQL turns a parsed raw join into the JOIN emulation's SurrealQL
// and the plan its rows are decoded with. Column qualifiers of the base table
// are left for the dialect rewrite, which strips them: the base SELECT and
// the derived row set both carry the base table's name (or alias) as alias.
func buildRawJoinSQL(d *Dialector, q *rawJoinSelect) (string, *joinPlan, error) {
	name := q.alias
	if name == "" {
		name = q.table
	}
	baseNames := map[string]bool{q.table: true, name: true}
	plan := &joinPlan{dropKeys: map[string]bool{}, decode: true}
	for _, rj := range q.joins {
		if baseNames[rj.alias] || plan.dropKeys[rj.alias] {
			return "", nil, fmt.Errorf("the name %q is used by two tables of the join; give one of them an alias", rj.alias)
		}
		if err := rj.translate(d, q.table, baseNames, plan.raws, nil); err != nil {
			return "", nil, err
		}
		plan.raws = append(plan.raws, rj)
		plan.dropKeys[rj.alias] = true
	}

	keyKindOf := func(qual string) keyKind {
		if qual == "" || baseNames[qual] {
			return d.tableKeyKind(q.table)
		}
		for _, rj := range plan.raws {
			if rj.alias == qual && rj.table != "" {
				return d.tableKeyKind(rj.table)
			}
		}
		return keyUnknown
	}

	// WHERE: base-only conjuncts filter the base table; the others filter the
	// joined rows, comparing plain keys by value.
	var inside, outside []string
	if q.where != "" {
		parts := []string{q.where}
		if topLevelIndex(q.where, []string{"OR"}) < 0 {
			parts = splitTopLevelAnd(q.where)
		}
		for _, part := range parts {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			if referencesAlias(part, plan.dropKeys) {
				outside = append(outside, joinedKeyRefs(part, keyKindOf))
			} else {
				inside = append(inside, part)
			}
		}
	}
	base := "SELECT * FROM " + bq(q.table) + " AS " + bq(name)
	if len(inside) > 0 {
		base += " WHERE " + strings.Join(inside, " AND ")
	}
	src := joinChainSource(base, plan.raws)

	segs, sqlSegs, err := projectionSegments(q.proj, baseNames, plan, nil, keyKindOf, false)
	if err != nil {
		return "", nil, err
	}
	plan.segments = segs

	var b strings.Builder
	b.WriteString("SELECT VALUE sg_row FROM (SELECT [" + strings.Join(sqlSegs, ", ") + "] AS sg_row, * FROM " + src + " AS " + bq(name))
	if len(outside) > 0 {
		b.WriteString(" WHERE " + strings.Join(outside, " AND "))
	}
	if q.tail != "" {
		b.WriteString(" " + q.tail)
	}
	b.WriteString(")")
	return b.String(), plan, nil
}

// joinedKeyRefs makes the `id` references of a condition over joined rows
// compare plain keys: `Manager`.`id` / id of a table keyed by a plain value
// becomes its key (users:5 → 5), NONE for a left join without a match.
func joinedKeyRefs(cond string, keyKindOf func(qual string) keyKind) string {
	plain := func(qual string) bool {
		k := keyKindOf(qual)
		return k == keyInteger || k == keyString
	}
	wrap := func(ref string) string { return "(IF " + ref + " != NONE { record::id(" + ref + ") })" }
	out, _ := forEachQualifiedRef(cond, func(qual, col string) (string, bool, error) {
		if !strings.EqualFold(col, "id") || !plain(qual) {
			return "", false, nil
		}
		return wrap(bq(qual) + "." + bq(col)), true, nil
	})
	if !plain("") {
		return out
	}
	return bareKeyRefs(out, wrap)
}

// bareKeyRefs applies wrap to the unqualified `id` references of cond,
// including those in parenthesised groups but not in subqueries (their `id`
// is another table's).
func bareKeyRefs(cond string, wrap func(string) string) string {
	toks := tokenizeSQL(cond)
	var b strings.Builder
	for i, t := range toks {
		if t.kind == tokGroup && t.text[0] == '(' && strings.HasSuffix(t.text, ")") && !startsStatement(t.text[1:len(t.text)-1]) {
			b.WriteString("(" + bareKeyRefs(t.text[1:len(t.text)-1], wrap) + ")")
			continue
		}
		isID := (t.kind == tokWord && strings.EqualFold(t.text, "id")) || (t.kind == tokQuoted && strings.EqualFold(identName(t), "id"))
		next := i + 1
		for next < len(toks) && toks[next].kind == tokSpace {
			next++
		}
		if isID && !afterDot(toks, i) && !(next < len(toks) && toks[next].text == ".") {
			b.WriteString(wrap(bq(identName(t))))
			continue
		}
		b.WriteString(t.text)
	}
	return b.String()
}

// rewriteRawJoinSelect rewrites a raw SELECT with SQL joins (see the file
// comment). ok is false when sql has no top-level JOIN.
func rewriteRawJoinSelect(d *Dialector, sql string) (out string, plan *joinPlan, ok bool, err error) {
	q, ok, err := parseRawJoinSelect(sql)
	if !ok || err != nil {
		return sql, nil, ok, err
	}
	out, plan, err = buildRawJoinSQL(d, q)
	return out, plan, true, err
}

// translateRawJoins is translateSQLDialect's hook for raw SQL joins: it
// returns sql with a top-level SELECT … JOIN … rewritten into the JOIN
// emulation, and stores the decoding plan for joinDecode (Find) and
// rowCallback (Scan / Rows).
func translateRawJoins(db *gorm.DB, sql string) (string, error) {
	stmt := db.Statement
	stmt.Settings.Delete(rawJoinRowsKey)
	if c, ok := stmt.Clauses["FROM"]; ok {
		if f, ok := c.Expression.(clause.From); ok && len(f.Joins) > 0 {
			return sql, nil // many2many association queries: rewriteJoinTable / edges
		}
	}
	d, _ := db.Dialector.(*Dialector)
	out, plan, ok, err := rewriteRawJoinSelect(d, sql)
	if !ok {
		return sql, nil
	}
	if err != nil {
		return "", err
	}
	stmt.Settings.Store(joinPlanKey, plan)
	stmt.Settings.Store(rawJoinRowsKey, plan)
	return out, nil
}

// rawJoinRowsCtxKey carries the plan of a raw join query to the
// database/sql bridge (sdConn.QueryContext).
type rawJoinRowsCtxKey struct{}

// rawJoinRowsContext returns ctx carrying the raw join plan of the statement
// (if any), so the bridge returns its rows with repeated columns.
func rawJoinRowsContext(db *gorm.DB, ctx context.Context) context.Context {
	v, ok := db.Statement.Settings.LoadAndDelete(rawJoinRowsKey)
	if !ok {
		return ctx
	}
	db.Statement.Settings.Delete(joinPlanKey)
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, rawJoinRowsCtxKey{}, v.(*joinPlan))
}

// segmentRows builds the database/sql rows of a raw join query: each result
// row is an array of segments (the base row, each joined row, or one-column
// objects); the columns are those of every segment in order, so a name can
// repeat (users.id, Manager.id) as in an SQL result. A segment without a
// match (left join) gives NULLs.
func segmentRows(p *joinPlan, result interface{}) *sdRows {
	list, _ := result.([]interface{})
	n := len(p.segments)
	names := make([]map[string]bool, n)
	for i := range names {
		names[i] = map[string]bool{}
	}
	segment := func(row interface{}, i int) map[string]interface{} {
		parts, _ := row.([]interface{})
		if i >= len(parts) {
			return nil
		}
		m, _ := parts[i].(map[string]interface{})
		return m
	}
	for _, row := range list {
		for i := 0; i < n; i++ {
			for k := range segment(row, i) {
				if !(p.segments[i].base && p.dropKeys[k]) {
					names[i][k] = true
				}
			}
		}
	}
	r := &sdRows{flat: true}
	cols := make([][]string, n)
	for i := range names {
		for k := range names[i] {
			cols[i] = append(cols[i], k)
		}
		sort.Strings(cols[i])
		r.columns = append(r.columns, cols[i]...)
	}
	for _, row := range list {
		vals := make([]interface{}, 0, len(r.columns))
		for i := 0; i < n; i++ {
			m := segment(row, i)
			for _, k := range cols[i] {
				vals = append(vals, m[k])
			}
		}
		r.rows = append(r.rows, vals)
	}
	return r
}

// nextFlat is sdRows.Next for positional rows (segmentRows).
func (r *sdRows) nextFlat(row interface{}, dest []driver.Value) {
	vals, _ := row.([]interface{})
	for i := range dest {
		if i < len(vals) {
			dest[i] = toDriverValue(vals[i])
		}
	}
}
