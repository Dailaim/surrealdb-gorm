package surrealdb

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"gorm.io/gorm"
)

// This file translates SQL dialect features that SurrealQL spells differently
// or does not have, in statements built by GORM or written by the user in
// Table/Select/Where/Raw:
//
//	FROM users AS u WHERE u.name = $p1    →  FROM users WHERE name = $p1
//	FROM (SELECT …) AS t / (SELECT …) t   →  FROM (SELECT …)
//	UPDATE users u SET u.age = 1          →  UPDATE users SET age = 1
//	correlated `u.col` in a subquery      →  $parent.col
//	CASE WHEN c THEN a ELSE b END         →  (IF c THEN a ELSE b END)
//	CASE x WHEN v THEN a END              →  (IF (x) = (v) THEN a END)
//	COALESCE(a, b, c) / IFNULL / NVL      →  (a ?? b ?? c)
//	FROM `gorm`.`user` (schema.table)     →  FROM `user`
//
// It works on a small token stream (words, quoted literals, backtick
// identifiers, bracket groups) instead of regular expressions, so string
// literals and nested subqueries are never rewritten by accident.

// ErrUnsupportedSQL is wrapped by the errors of SQL constructs the driver
// cannot translate to SurrealQL, such as a FROM list of several aliased
// sources (an SQL cross join) or a table qualified with another database.
var ErrUnsupportedSQL = errors.New("surrealdb: unsupported SQL")

// translateSQLDialect rewrites Statement.SQL in place (see the file comment).
// When the statement uses an aliased table (Table("users AS u")) it also sets
// Statement.Table back to the real table, so record ids and key lookups use
// `users`, not `u`. It returns false, with the error added to db, when the
// statement cannot be translated.
func translateSQLDialect(db *gorm.DB) bool {
	stmt := db.Statement
	if stmt == nil || stmt.SQL.Len() == 0 {
		return true
	}
	if stmt.TableExpr != nil && len(stmt.TableExpr.Vars) == 0 {
		if table, alias, ok := parseAliasedTable(stmt.TableExpr.SQL); ok && alias != "" && alias == stmt.Table {
			stmt.Table = table
		}
	}
	database := ""
	if d, ok := db.Dialector.(*Dialector); ok {
		database = d.databaseName()
	}
	sql := stmt.SQL.String()
	src, err := translateRawJoins(db, sql) // SELECT … JOIN … in raw SQL (raw_join.go)
	if err != nil {
		db.AddError(fmt.Errorf("%w: %v (query: %s)", ErrUnsupportedSQL, err, sql))
		return false
	}
	out, err := rewriteSQLDialect(src, database)
	if err != nil {
		db.AddError(fmt.Errorf("%w: %v (query: %s)", ErrUnsupportedSQL, err, sql))
		return false
	}
	out = addRawInsertIDs(out, func(table string) bool {
		if table == stmt.Table && stmt.Schema != nil {
			return schemaKeyKind(stmt.Schema) == keyInteger
		}
		d, _ := db.Dialector.(*Dialector)
		return d.tableKeyKind(table) == keyInteger
	})
	if out != sql {
		stmt.SQL.Reset()
		stmt.SQL.WriteString(out)
	}
	return true
}

// databaseName returns the database named in the DSN ("" when unknown).
func (dialector *Dialector) databaseName() string {
	if dialector == nil || dialector.DSN == "" {
		return ""
	}
	u, err := url.Parse(dialector.DSN)
	if err != nil {
		return ""
	}
	return u.Query().Get("database")
}

// rewriteSQLDialect applies the translations of this file to sql. database is
// the connection's database: a schema qualifier naming another one is an
// error ("" accepts any qualifier).
func rewriteSQLDialect(sql, database string) (string, error) {
	return rewriteDialectLevel(sql, aliasScope{}, true, database)
}

// sqlTokKind classifies the tokens of tokenizeSQL.
type sqlTokKind uint8

const (
	tokSpace  sqlTokKind = iota // whitespace
	tokWord                     // identifier, keyword, number, $param, record id, fn::path
	tokQuoted                   // `backtick identifier`
	tokString                   // '…' or "…" literal
	tokGroup                    // (…), […] or {…}, brackets included
	tokPunct                    // any other single byte
)

type sqlTok struct {
	kind sqlTokKind
	text string
}

func isWordByte(c byte) bool {
	return isIdentByte(c) || c == '$' || c == ':' || c >= 0x80
}

func isSpaceByte(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}

// tokenizeSQL splits s into one level of tokens: a bracket group is a single
// token (its contents are tokenized when it is rewritten).
func tokenizeSQL(s string) []sqlTok {
	var toks []sqlTok
	for i := 0; i < len(s); {
		c := s[i]
		j := i + 1
		kind := tokPunct
		switch {
		case isSpaceByte(c):
			for j < len(s) && isSpaceByte(s[j]) {
				j++
			}
			kind = tokSpace
		case c == '`':
			j, kind = skipQuoted(s, i), tokQuoted
		case c == '\'' || c == '"':
			j, kind = skipQuoted(s, i), tokString
		case c == '(' || c == '[' || c == '{':
			j, kind = groupEnd(s, i), tokGroup
		case isWordByte(c):
			for j < len(s) && isWordByte(s[j]) {
				j++
			}
			kind = tokWord
		}
		toks = append(toks, sqlTok{kind, s[i:j]})
		i = j
	}
	return toks
}

// groupEnd returns the index just past the bracket group opening at s[i]
// (len(s) when it is not closed).
func groupEnd(s string, i int) int {
	depth := 0
	for j := i; j < len(s); j++ {
		switch s[j] {
		case '\'', '"', '`':
			j = skipQuoted(s, j) - 1
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
			if depth == 0 {
				return j + 1
			}
		}
	}
	return len(s)
}

func joinToks(toks []sqlTok) string {
	var b strings.Builder
	for _, t := range toks {
		b.WriteString(t.text)
	}
	return b.String()
}

func (t sqlTok) isWord(w string) bool {
	return t.kind == tokWord && strings.EqualFold(t.text, w)
}

// identName returns the name of an identifier token (backticks removed).
func identName(t sqlTok) string {
	if t.kind == tokQuoted && len(t.text) >= 2 {
		return strings.ReplaceAll(t.text[1:len(t.text)-1], "\\`", "`")
	}
	return t.text
}

// isPlainIdent reports whether t can name a table or an alias.
func isPlainIdent(t sqlTok) bool {
	switch t.kind {
	case tokQuoted:
		return true
	case tokWord:
		c := t.text[0]
		return (c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') && !strings.Contains(t.text, ":")
	}
	return false
}

// aliasScope holds the table aliases visible where a token is rewritten.
type aliasScope struct {
	strip  map[string]bool // aliases of the current SELECT: `u.col` → `col`
	parent map[string]bool // aliases of the enclosing SELECT: `u.col` → `$parent.col`
}

// startsStatement reports whether s (a bracket group's contents) is a
// subquery, which opens a new alias scope.
func startsStatement(s string) bool {
	for _, t := range tokenizeSQL(s) {
		if t.kind == tokSpace {
			continue
		}
		for _, w := range []string{"SELECT", "UPDATE", "DELETE", "UPSERT"} {
			if t.isWord(w) {
				return true
			}
		}
		return false
	}
	return false
}

// rewriteDialectLevel rewrites one bracket level of a statement. newScope is
// set for a whole statement or a subquery: its FROM/UPDATE aliases are then
// collected (and removed) first.
func rewriteDialectLevel(s string, sc aliasScope, newScope bool, database string) (string, error) {
	toks := tokenizeSQL(s)
	if !newScope {
		return rewriteDialectToks(toks, sc, database)
	}
	var b strings.Builder
	start := 0
	for i := 0; i <= len(toks); i++ {
		if i < len(toks) && !(toks[i].kind == tokPunct && toks[i].text == ";") {
			continue
		}
		part, aliases, err := extractTableAliases(toks[start:i], database)
		if err != nil {
			return "", err
		}
		r, err := rewriteDialectToks(part, aliasScope{strip: aliases, parent: sc.strip}, database)
		if err != nil {
			return "", err
		}
		b.WriteString(r)
		if i < len(toks) {
			b.WriteString(toks[i].text)
		}
		start = i + 1
	}
	return b.String(), nil
}

// rewriteDialectToks rewrites alias qualifiers, CASE and COALESCE in toks and
// recurses into bracket groups.
func rewriteDialectToks(toks []sqlTok, sc aliasScope, database string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		switch {
		case t.kind == tokGroup:
			open, closing := t.text[:1], ""
			inner := t.text[1:]
			if n := len(t.text); n >= 2 && strings.ContainsRune(")]}", rune(t.text[n-1])) {
				inner, closing = t.text[1:n-1], t.text[n-1:]
			}
			r, err := rewriteDialectLevel(inner, sc, open == "(" && startsStatement(inner), database)
			if err != nil {
				return "", err
			}
			b.WriteString(open + r + closing)
		case isPlainIdent(t) && i+1 < len(toks) && toks[i+1].text == "." && !(i > 0 && toks[i-1].text == "."):
			// A qualifier: `u`.`col` / u.col / u.*.
			switch name := identName(t); {
			case sc.strip[name]:
				i++ // drop "u."
			case sc.parent[name]:
				b.WriteString("$parent")
			default:
				b.WriteString(t.text)
			}
		case t.isWord("CASE") && !(i > 0 && toks[i-1].text == "."):
			end := matchingCaseEnd(toks, i)
			if end < 0 {
				b.WriteString(t.text)
				continue
			}
			r, err := translateCase(toks[i+1:end], sc, database)
			if err != nil {
				return "", err
			}
			b.WriteString(r)
			i = end
		case isCoalesceWord(t) && !(i > 0 && toks[i-1].text == "."):
			g := i + 1
			for g < len(toks) && toks[g].kind == tokSpace {
				g++
			}
			if g >= len(toks) || toks[g].kind != tokGroup || toks[g].text[0] != '(' || !strings.HasSuffix(toks[g].text, ")") {
				b.WriteString(t.text)
				continue
			}
			args := splitTopLevelCommas(toks[g].text[1 : len(toks[g].text)-1])
			parts := make([]string, len(args))
			for k, a := range args {
				r, err := rewriteDialectLevel(strings.TrimSpace(a), sc, false, database)
				if err != nil {
					return "", err
				}
				parts[k] = r
			}
			b.WriteString("(" + strings.Join(parts, " ?? ") + ")")
			i = g
		default:
			b.WriteString(t.text)
		}
	}
	return b.String(), nil
}

// isCoalesceWord reports whether t is an SQL null-coalescing function name.
func isCoalesceWord(t sqlTok) bool {
	return t.isWord("COALESCE") || t.isWord("IFNULL") || t.isWord("NVL")
}

// matchingCaseEnd returns the index of the END closing the CASE at toks[i],
// or -1.
func matchingCaseEnd(toks []sqlTok, i int) int {
	depth := 0
	for j := i; j < len(toks); j++ {
		switch {
		case toks[j].isWord("CASE"):
			depth++
		case toks[j].isWord("END"):
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// translateCase turns the body of an SQL CASE expression (between CASE and
// END) into a SurrealQL IF … THEN … ELSE IF … END expression.
func translateCase(body []sqlTok, sc aliasScope, database string) (string, error) {
	// Split at the WHEN / THEN / ELSE keywords of this CASE (not of a nested one).
	type piece struct {
		kw   string
		toks []sqlTok
	}
	pieces := []piece{{kw: ""}}
	depth := 0
	for _, t := range body {
		switch {
		case t.isWord("CASE"):
			depth++
		case t.isWord("END"):
			depth--
		case depth == 0 && (t.isWord("WHEN") || t.isWord("THEN") || t.isWord("ELSE")):
			pieces = append(pieces, piece{kw: strings.ToUpper(t.text)})
			continue
		}
		pieces[len(pieces)-1].toks = append(pieces[len(pieces)-1].toks, t)
	}
	rewrite := func(p piece) (string, error) {
		r, err := rewriteDialectToks(p.toks, sc, database)
		return strings.TrimSpace(r), err
	}
	operand, err := rewrite(pieces[0])
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("(IF ")
	branches := 0
	for k := 1; k < len(pieces); k++ {
		r, err := rewrite(pieces[k])
		if err != nil {
			return "", err
		}
		switch pieces[k].kw {
		case "WHEN":
			if branches > 0 {
				b.WriteString(" ELSE IF ")
			}
			if operand != "" {
				r = "(" + operand + ") = (" + r + ")"
			}
			b.WriteString(r)
			branches++
		case "THEN":
			b.WriteString(" THEN " + r)
		case "ELSE":
			b.WriteString(" ELSE " + r)
		}
	}
	if branches == 0 {
		return "", errors.New("CASE without WHEN")
	}
	b.WriteString(" END)")
	return b.String(), nil
}

// sourceListEnd are the keywords that end a FROM / UPDATE source list.
var sourceListEnd = map[string]bool{
	"WHERE": true, "GROUP": true, "ORDER": true, "LIMIT": true, "START": true, "OFFSET": true,
	"FETCH": true, "SPLIT": true, "TIMEOUT": true, "PARALLEL": true, "TEMPFILES": true,
	"EXPLAIN": true, "WITH": true, "VERSION": true, "SET": true, "CONTENT": true, "MERGE": true,
	"PATCH": true, "REPLACE": true, "UNSET": true, "RETURN": true, "HAVING": true, "UNION": true,
	"OMIT": true,
}

// joinKeywords mark an SQL join in a source list; those statements are left
// to the JOIN emulation.
var joinKeywords = map[string]bool{
	"JOIN": true, "INNER": true, "LEFT": true, "RIGHT": true, "FULL": true, "CROSS": true,
	"NATURAL": true, "OUTER": true, "ON": true, "USING": true,
}

// extractTableAliases removes the table aliases of the statement in toks
// (FROM t [AS] a, FROM (subquery) [AS] a, UPDATE t [AS] a) and strips schema
// qualifiers from its tables. It returns the rewritten tokens and the aliases.
func extractTableAliases(toks []sqlTok, database string) ([]sqlTok, map[string]bool, error) {
	from, first := -1, true
	for i, t := range toks {
		if t.kind == tokSpace {
			continue
		}
		if (first && t.isWord("UPDATE")) || t.isWord("FROM") {
			from = i + 1
			break
		}
		first = false
	}
	if from < 0 {
		return toks, nil, nil
	}
	end := len(toks)
	for i := from; i < len(toks); i++ {
		t := toks[i]
		if t.kind != tokWord {
			continue
		}
		up := strings.ToUpper(t.text)
		if joinKeywords[up] {
			return toks, nil, nil
		}
		if sourceListEnd[up] {
			end = i
			break
		}
	}

	// Split the sources at top-level commas.
	var items [][]sqlTok
	cur := []sqlTok{}
	for _, t := range toks[from:end] {
		if t.kind == tokPunct && t.text == "," {
			items = append(items, cur)
			cur = []sqlTok{}
			continue
		}
		cur = append(cur, t)
	}
	items = append(items, cur)

	aliases := map[string]bool{}
	var out []sqlTok
	for k, item := range items {
		if k > 0 {
			out = append(out, sqlTok{tokPunct, ","})
		}
		item, alias, err := stripSourceAlias(item, database)
		if err != nil {
			return nil, nil, err
		}
		if alias != "" {
			aliases[alias] = true
		}
		out = append(out, item...)
	}
	if len(aliases) > 0 && len(items) > 1 {
		return nil, nil, fmt.Errorf("a FROM list of several sources with aliases is an SQL cross join, which SurrealQL does not have (SurrealQL `FROM a, b` reads a then b); use Joins or separate queries")
	}
	if len(aliases) == 0 {
		aliases = nil
	}
	res := append(append(append([]sqlTok{}, toks[:from]...), out...), toks[end:]...)
	return res, aliases, nil
}

// stripSourceAlias removes `[AS] alias` from one FROM source and the schema
// qualifier from its table name.
func stripSourceAlias(item []sqlTok, database string) ([]sqlTok, string, error) {
	var ns []int // indexes of the non-space tokens
	for i, t := range item {
		if t.kind != tokSpace {
			ns = append(ns, i)
		}
	}
	n := len(ns)
	alias, cut := "", -1
	switch {
	case n >= 3 && item[ns[n-2]].isWord("AS") && isPlainIdent(item[ns[n-1]]):
		alias, cut = identName(item[ns[n-1]]), n-2
	case n >= 2 && isPlainIdent(item[ns[n-1]]) && item[ns[n-1]-1].kind == tokSpace &&
		!item[ns[n-2]].isWord("ONLY") && item[ns[n-2]].text != ".":
		alias, cut = identName(item[ns[n-1]]), n-1
	}
	ref := ns
	if cut >= 0 {
		ref = ns[:cut]
	}
	if len(ref) == 0 {
		return item, "", nil
	}
	var out []sqlTok
	out = append(out, item[:ref[0]]...)
	refToks := item[ref[0] : ref[len(ref)-1]+1]
	// schema.table → table (SurrealDB has no schemas; the connection's
	// database is the only one a statement can read).
	if len(refToks) == 3 && isPlainIdent(refToks[0]) && refToks[1].text == "." && isPlainIdent(refToks[2]) {
		schema, table := identName(refToks[0]), identName(refToks[2])
		if database != "" && schema != database {
			return nil, "", fmt.Errorf("table %s.%s: SurrealDB has no schemas and a statement can only read the connection's database %q", schema, table, database)
		}
		refToks = []sqlTok{{tokQuoted, "`" + strings.ReplaceAll(table, "`", "\\`") + "`"}}
	}
	out = append(out, refToks...)
	if cut < 0 {
		out = append(out, item[ref[len(ref)-1]+1:]...)
	} else {
		// Keep the whitespace that followed the alias.
		out = append(out, item[ns[n-1]+1:]...)
	}
	return out, alias, nil
}

// addRawInsertIDs gives the rows of a raw `INSERT INTO t (cols) VALUES (…), …`
// an id from the table's sequence when t has an integer auto-increment key
// (integerKeyed) and the column list has no id, like SQL AUTO_INCREMENT does:
// without it SurrealDB would give the record a random id, which an integer
// primary key cannot hold (see autoincrement.go). Unlike Create, it does not
// skip sequence values taken by explicitly set ids.
func addRawInsertIDs(sql string, integerKeyed func(table string) bool) string {
	toks := tokenizeSQL(sql)
	var ns []int
	for i, t := range toks {
		if t.kind != tokSpace {
			ns = append(ns, i)
		}
	}
	at := func(k int) sqlTok {
		if k < len(ns) {
			return toks[ns[k]]
		}
		return sqlTok{}
	}
	k := 0
	if !at(k).isWord("INSERT") {
		return sql
	}
	k++
	if at(k).isWord("IGNORE") {
		k++
	}
	if !at(k).isWord("INTO") || !isPlainIdent(at(k+1)) {
		return sql
	}
	table := identName(at(k + 1))
	cols := at(k + 2)
	if cols.kind != tokGroup || cols.text[0] != '(' || !at(k+3).isWord("VALUES") || !integerKeyed(table) {
		return sql
	}
	for _, c := range splitTopLevelCommas(cols.text[1 : len(cols.text)-1]) {
		if c = strings.TrimSpace(c); strings.EqualFold(c, "id") || c == "`id`" {
			return sql
		}
	}
	next := "sequence::nextval(" + surrealString(sequenceName(table)) + ")"
	addCol := func(g string, v string) string { return g[:len(g)-1] + ", " + v + ")" }
	toks[ns[k+2]].text = addCol(cols.text, "id")
	for j := k + 4; j < len(ns); j += 2 {
		g := toks[ns[j]]
		if g.kind != tokGroup || g.text[0] != '(' || !strings.HasSuffix(g.text, ")") {
			break
		}
		toks[ns[j]].text = addCol(g.text, next)
		if j+1 >= len(ns) || toks[ns[j+1]].text != "," {
			break
		}
	}
	return joinToks(toks)
}

// splitIdentPath splits a.b / `a`.`b` at the dots outside backticks and
// returns the unquoted parts (QuoteTo).
func splitIdentPath(s string) []string {
	var parts []string
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '`':
			if b.Len() > 0 || (i > 0 && s[i-1] != '.') {
				b.WriteByte(c) // a backtick inside a name
				continue
			}
			j := skipQuoted(s, i)
			body := s[i+1 : j]
			if strings.HasSuffix(body, "`") {
				body = body[:len(body)-1]
			}
			b.WriteString(strings.ReplaceAll(body, "\\`", "`"))
			i = j - 1
		case '.':
			parts = append(parts, b.String())
			b.Reset()
		default:
			b.WriteByte(c)
		}
	}
	return append(parts, b.String())
}

// parseAliasedTable parses a Table() expression of the form `table [AS] alias`
// (table possibly `schema.table` or backticked) and returns the table and the
// alias ("" without one). ok is false for anything else (subqueries, lists).
func parseAliasedTable(expr string) (table, alias string, ok bool) {
	var ns []sqlTok
	for _, t := range tokenizeSQL(expr) {
		if t.kind != tokSpace {
			ns = append(ns, t)
		}
	}
	switch {
	case len(ns) >= 3 && ns[len(ns)-2].isWord("AS") && isPlainIdent(ns[len(ns)-1]):
		alias, ns = identName(ns[len(ns)-1]), ns[:len(ns)-2]
	case len(ns) == 2 || len(ns) == 4:
		if !isPlainIdent(ns[len(ns)-1]) {
			return "", "", false
		}
		alias, ns = identName(ns[len(ns)-1]), ns[:len(ns)-1]
	}
	switch {
	case len(ns) == 1 && isPlainIdent(ns[0]):
		return identName(ns[0]), alias, true
	case len(ns) == 3 && isPlainIdent(ns[0]) && ns[1].text == "." && isPlainIdent(ns[2]):
		return identName(ns[2]), alias, true
	}
	return "", "", false
}
