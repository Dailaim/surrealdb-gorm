package surrealdb

import (
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
	"gorm.io/gorm/utils"
)

// JOIN emulation.
//
// SurrealQL has no JOIN. A GORM query with Joins(...) is built as a SELECT over
// a derived row set in which the joined data sits under the join's name:
//
//   - Joins("Company") / InnerJoins / Joins("Manager.Company") (belongs-to and
//     has-one associations): the row of the related table is a correlated
//     subquery in the projection of the base SELECT,
//     `(SELECT * FROM companies WHERE … $parent.company_id … LIMIT 1)[0] AS Company`,
//     nested for nested joins; an inner join also filters on `Company != NONE`.
//     The result is assigned to the association field (joinDecode).
//   - Joins("LEFT JOIN pets ON pets.user_id = users.id AND pets.name = ?", x)
//     (raw SQL joins): every base row is combined with the matching rows of
//     the joined table, `array::flatten(rows.map(|$sg_r| (SELECT * FROM pets
//     WHERE user_id = record::id($sg_r.id) AND name = $p1).map(|$sg_j|
//     object::extend($sg_r, {pets: $sg_j})) || [$sg_r]))`, so a row repeats
//     once per match as in SQL and `pets.name` is a path in it.
//
// The statement's WHERE conjuncts that only use the base table run inside the
// base SELECT; the others, ORDER BY, LIMIT, … run on the joined rows. Raw joins
// that cannot be parsed (RIGHT/FULL/CROSS joins, USING, unknown tables in ON)
// are an error, never a silently different result.

// joinRowQueryKey marks a statement built for db.Row()/db.Rows().
const joinRowQueryKey = "surrealdb:join_row_query"

// joinPlanKey stores the *joinPlan of a statement in Statement.Settings.
const joinPlanKey = "surrealdb:join_plan"

// errJoin is wrapped by every JOIN emulation error.
var errJoin = errors.New("surrealdb: unsupported JOIN")

// joinNode is one association join (a relationship of the parent).
type joinNode struct {
	key      string // field name in the result object (the relation name)
	alias    string // SQL alias: Company, Manager__Company, or the user's alias
	rel      *schema.Relationship
	inner    bool
	selects  []string
	omits    []string
	on       *clause.Where
	subquery interface{} // generics AssociationFrom: the source subquery
	children []*joinNode
}

// rawJoin is one parsed SQL join.
type rawJoin struct {
	alias string // name the joined row has in the combined row
	table string // table name ("" for a subquery source)
	src   string // FROM source in SurrealQL
	left  bool
	on    string // condition, already in SurrealQL over $sg_r / the joined table
}

// joinSegment is one part of a projection over joined rows (segment mode).
type joinSegment struct {
	base bool // the base row ($this): drop the join keys from it
}

// joinPlan is how the result of an emulated join query is decoded.
type joinPlan struct {
	roots     []*joinNode
	raws      []*rawJoin
	dropKeys  map[string]bool // keys of the row that are joined data, not columns
	segments  []joinSegment   // non-nil: rows are arrays of objects (segment mode)
	assocLast bool            // segment mode: the last segment holds the association objects
	decode    bool            // joinDecode assigns the result
}

func hasJoinPlan(db *gorm.DB) bool {
	_, ok := db.Statement.Settings.Load(joinPlanKey)
	return ok
}

// buildJoinQuerySQL builds the SELECT of a statement with Joins. sel is the
// projection buildQuerySQL computed; the other clauses are in Statement.Clauses.
func buildJoinQuerySQL(db *gorm.DB, sel clause.Select) {
	stmt := db.Statement
	defer func() {
		if r := recover(); r != nil {
			stmt.SQL.Reset()
			db.AddError(fmt.Errorf("%w: %v", errJoin, r))
		}
	}()
	d, _ := db.Dialector.(*Dialector)
	plan := &joinPlan{dropKeys: map[string]bool{}}

	baseNames := map[string]bool{}
	if stmt.Table != "" {
		baseNames[stmt.Table] = true
	}
	if stmt.TableExpr != nil {
		if m := tableAliasRe.FindStringSubmatch(stmt.TableExpr.SQL); m != nil {
			baseNames[m[1]] = true
		}
	}
	if f, ok := stmt.Clauses["FROM"].Expression.(clause.From); ok && len(f.Joins) > 0 {
		db.AddError(fmt.Errorf("%w: clause.From joins combined with Joins()", errJoin))
		return
	}

	// Association joins → tree; anything else is a raw SQL join.
	var rawTexts []string
	created := map[string]*joinNode{}
	for _, j := range stmt.Joins {
		rels := joinRelations(stmt.Schema, j.Name)
		if rels == nil {
			if j.Expression != nil {
				db.AddError(fmt.Errorf("%w: join expression %q", errJoin, j.Name))
				return
			}
			rawTexts = append(rawTexts, captureSQL(stmt, func() {
				clause.NamedExpr{SQL: j.Name, Vars: j.Conds}.Build(stmt)
			}))
			continue
		}
		path, parentAlias := "", ""
		var siblings *[]*joinNode = &plan.roots
		for i, rel := range rels {
			if path != "" {
				path += "."
			}
			path += rel.Name
			n, ok := created[path]
			if !ok {
				alias := rel.Name
				if parentAlias != "" {
					alias = utils.NestedRelationName(parentAlias, rel.Name)
				}
				n = &joinNode{key: rel.Name, alias: alias, rel: rel, inner: j.JoinType == clause.InnerJoin,
					selects: j.Selects, omits: j.Omits}
				if i == len(rels)-1 {
					if j.Alias != "" {
						n.alias = j.Alias
					}
					n.on = j.On
					if ne, ok := j.Expression.(clause.NamedExpr); ok && len(ne.Vars) > 0 {
						n.subquery = ne.Vars[0]
					}
				}
				created[path] = n
				*siblings = append(*siblings, n)
			}
			parentAlias = n.alias
			siblings = &n.children
		}
	}

	// alias (SQL name) → path in the combined row, for every association.
	assocPaths := map[string]string{}
	nodesByAlias := map[string]*joinNode{}
	var walk func(ns []*joinNode, prefix string)
	walk = func(ns []*joinNode, prefix string) {
		for _, n := range ns {
			p := prefix + "`" + n.key + "`"
			assocPaths[n.alias] = p
			nodesByAlias[n.alias] = n
			if prefix == "" {
				plan.dropKeys[n.key] = true
			}
			walk(n.children, p+".")
		}
	}
	walk(plan.roots, "")

	// Raw joins.
	for _, text := range rawTexts {
		js, err := parseRawJoins(text)
		if err != nil {
			db.AddError(err)
			return
		}
		for _, rj := range js {
			if err := rj.translate(d, stmt.Table, baseNames, plan.raws, assocPaths); err != nil {
				db.AddError(err)
				return
			}
			plan.raws = append(plan.raws, rj)
			plan.dropKeys[rj.alias] = true
		}
	}

	// Association subqueries.
	var assocFields []string
	var inners []string
	var collectInner func(ns []*joinNode, prefix string)
	collectInner = func(ns []*joinNode, prefix string) {
		for _, n := range ns {
			p := prefix + "`" + n.key + "`"
			if n.inner {
				inners = append(inners, p+" != NONE")
			}
			collectInner(n.children, p+".")
		}
	}
	collectInner(plan.roots, "")
	for _, n := range plan.roots {
		expr, err := assocJoinExpr(db, d, n, stmt.Schema)
		if err != nil {
			db.AddError(err)
			return
		}
		assocFields = append(assocFields, expr+" AS `"+n.key+"`")
	}

	rewriteAliases := func(s string) string { return rewriteJoinQualifiers(s, assocPaths) }

	// WHERE: base-only conjuncts go into the base SELECT.
	aliasNames := map[string]bool{}
	for a := range assocPaths {
		aliasNames[a] = true
	}
	for k := range plan.dropKeys {
		aliasNames[k] = true
	}
	var inside, outside []string
	if c, ok := stmt.Clauses["WHERE"]; ok {
		if w, ok := c.Expression.(clause.Where); ok && len(w.Exprs) > 0 {
			text := captureSQL(stmt, func() { w.Build(stmt) })
			parts := []string{text}
			if topLevelIndex(text, []string{"OR"}) < 0 {
				parts = splitTopLevelAnd(text)
			}
			for _, part := range parts {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				if referencesAlias(part, aliasNames) {
					outside = append(outside, rewriteAliases(part))
				} else {
					inside = append(inside, part)
				}
			}
		}
	}
	outside = append(outside, inners...)

	fromText := captureSQL(stmt, func() {
		if c, ok := stmt.Clauses["FROM"]; ok {
			c.Expression.Build(stmt)
		} else {
			clause.From{}.Build(stmt)
		}
	})
	base := "SELECT *"
	if len(assocFields) > 0 {
		base += ", " + strings.Join(assocFields, ", ")
	}
	base += " FROM " + fromText
	if len(inside) > 0 {
		base += " WHERE " + strings.Join(inside, " AND ")
	}
	src := joinChainSource(base, plan.raws)

	// Projection.
	_, hasGroup := stmt.Clauses["GROUP BY"]
	var proj string
	segmentMode := false
	switch {
	case sel.Expression != nil:
		proj = rewriteAliases(captureSQL(stmt, func() { sel.Expression.Build(stmt) }))
	case len(sel.Columns) == 0:
		proj = "*"
		plan.decode = true
	default:
		text := captureSQL(stmt, func() {
			for i, c := range sel.Columns {
				if i > 0 {
					stmt.WriteByte(',')
				}
				stmt.WriteQuoted(c)
			}
		})
		keyKindOf := func(qual string) keyKind {
			if qual == "" || baseNames[qual] {
				return statementKeyKind(db)
			}
			for _, rj := range plan.raws {
				if rj.alias == qual && rj.table != "" {
					return d.tableKeyKind(rj.table)
				}
			}
			if n := nodesByAlias[qual]; n != nil {
				return schemaKeyKind(n.rel.FieldSchema)
			}
			return keyUnknown
		}
		segs, sqlSegs, err := projectionSegments(text, baseNames, plan, assocPaths, keyKindOf, hasGroup)
		if err != nil {
			db.AddError(err)
			return
		}
		_, rowMode := stmt.Settings.Load(joinRowQueryKey)
		switch {
		case hasGroup:
			proj = strings.Join(sqlSegs, ", ")
		case rowMode:
			// db.Rows()/Scan: one object per row, its columns merged in
			// projection order (database/sql columns cannot repeat a name).
			merged := "{}"
			for _, sg := range sqlSegs {
				merged = "object::extend(" + merged + ", " + sg + " ?? {})"
			}
			proj = merged + " AS sg_row, *"
			segmentMode = true
		default:
			if len(plan.roots) > 0 {
				var parts []string
				for _, n := range plan.roots {
					parts = append(parts, "`"+n.key+"`: `"+n.key+"`")
				}
				sqlSegs = append(sqlSegs, "{"+strings.Join(parts, ", ")+"}")
				plan.assocLast = true
			}
			plan.segments = segs
			proj = "[" + strings.Join(sqlSegs, ", ") + "] AS sg_row, *"
			segmentMode = true
		}
		plan.decode = true
	}

	var tail strings.Builder
	for _, name := range stmt.BuildClauses {
		switch name {
		case "SELECT", "FROM", "WHERE":
			continue
		}
		if c, ok := stmt.Clauses[name]; ok {
			text := captureSQL(stmt, func() { c.Build(stmt) })
			if text != "" {
				tail.WriteByte(' ')
				tail.WriteString(rewriteAliases(text))
			}
		}
	}

	var b strings.Builder
	if segmentMode {
		b.WriteString("SELECT VALUE sg_row FROM (")
	}
	b.WriteString("SELECT " + proj + " FROM " + src)
	if len(outside) > 0 {
		b.WriteString(" WHERE " + strings.Join(outside, " AND "))
	}
	b.WriteString(tail.String())
	if segmentMode {
		b.WriteString(")")
	}
	stmt.SQL.Reset()
	stmt.SQL.WriteString(b.String())
	stmt.Settings.Store(joinPlanKey, plan)
}

// joinChainSource returns the row set of the base SELECT combined with the
// raw SQL joins: every base row extended with each matching joined row under
// the join's alias (a left join keeps rows without a match).
func joinChainSource(base string, raws []*rawJoin) string {
	src := "(" + base + ")"
	for _, rj := range raws {
		step := "(SELECT * FROM " + rj.src
		if rj.on != "" {
			step += " WHERE " + rj.on
		}
		step += ").map(|$sg_j| object::extend($sg_r, {`" + rj.alias + "`: $sg_j}))"
		if rj.left {
			step += " || [$sg_r]"
		}
		src = "array::flatten(" + src + ".map(|$sg_r| " + step + "))"
	}
	if len(raws) > 0 {
		// A function source loses ORDER BY + LIMIT on SurrealDB 3.3 (the limit
		// is applied first); a subquery source does not.
		src = "(SELECT * FROM " + src + ")"
	}
	return src
}

// buildGormJoinSQL builds the SQL GORM would send for a statement with
// Joins (DryRun / ToSQL show it; it is never executed).
func buildGormJoinSQL(db *gorm.DB) {
	defer func() {
		if r := recover(); r != nil {
			db.AddError(fmt.Errorf("%w: %v", errJoin, r))
		}
	}()
	callbacks.BuildQuerySQL(db)
}

// tableAliasRe matches the alias of `Table("users AS u")` / `Table("users u")`.
var tableAliasRe = regexp.MustCompile("(?i)^\\s*`?\\w+`?\\s+(?:AS\\s+)?`?(\\w+)`?\\s*$")

// captureSQL runs build, which writes into stmt.SQL (and adds vars), and
// returns what it wrote, leaving stmt.SQL as it was.
func captureSQL(stmt *gorm.Statement, build func()) string {
	prev := stmt.SQL.String()
	stmt.SQL.Reset()
	build()
	out := stmt.SQL.String()
	stmt.SQL.Reset()
	stmt.SQL.WriteString(prev)
	return strings.TrimSpace(out)
}

// joinRelations resolves a Joins name to its relationship chain, as GORM
// does: "Company", or "Manager.Company" for a nested join. nil for raw SQL.
func joinRelations(sch *schema.Schema, name string) []*schema.Relationship {
	if sch == nil {
		return nil
	}
	if rel, ok := sch.Relationships.Relations[name]; ok {
		return []*schema.Relationship{rel}
	}
	parts := strings.Split(name, ".")
	if len(parts) < 2 {
		return nil
	}
	var rels []*schema.Relationship
	cur := sch.Relationships.Relations
	for _, p := range parts {
		rel, ok := cur[p]
		if !ok {
			return nil
		}
		rels = append(rels, rel)
		cur = rel.FieldSchema.Relationships.Relations
	}
	return rels
}

// bq backtick-quotes an identifier.
func bq(s string) string { return "`" + strings.ReplaceAll(s, "`", "") + "`" }

// assocJoinExpr returns the correlated subquery that loads the row of one
// association join for the document in $parent.
func assocJoinExpr(db *gorm.DB, d *Dialector, n *joinNode, parent *schema.Schema) (string, error) {
	stmt := db.Statement
	rel := n.rel
	fs := rel.FieldSchema
	switch rel.Type {
	case schema.BelongsTo, schema.HasOne:
	default:
		return "", fmt.Errorf("%w: Joins(%q) on a %s relationship (only belongs-to and has-one can be joined)", errJoin, n.alias, rel.Type)
	}

	// Projection: Select/Omit of the join, then the nested joins.
	proj := "*"
	colStmt := gorm.Statement{Table: n.alias, DB: db, Schema: fs, Selects: n.selects, Omits: n.omits}
	if selected, restricted := colStmt.SelectAndOmitColumns(false, false); restricted || len(n.omits) > 0 {
		var cols []string
		for _, name := range fs.DBNames {
			if v, ok := selected[name]; (ok && v) || (!ok && !restricted) {
				cols = append(cols, bq(name))
			}
		}
		if len(cols) == 0 {
			cols = []string{"id"}
		}
		proj = strings.Join(cols, ", ")
	}
	for _, c := range n.children {
		expr, err := assocJoinExpr(db, d, c, fs)
		if err != nil {
			return "", err
		}
		proj += ", " + expr + " AS " + bq(c.key)
	}

	var conds []string
	src := bq(fs.Table)
	if n.subquery != nil {
		src = "(" + captureSQL(stmt, func() { stmt.AddVar(stmt, n.subquery) }) + ")"
	} else {
		relKind := schemaKeyKind(fs)
		parentKind := schemaKeyKind(parent)
		fast := false
		if len(rel.References) == 1 && n.on == nil {
			ref := rel.References[0]
			if !ref.OwnPrimaryKey && ref.PrimaryValue == "" && ref.PrimaryKey.DBName == "id" {
				fk := "$parent." + bq(ref.ForeignKey.DBName)
				switch relKind {
				case keyInteger, keyString:
					src = "type::record(" + surrealString(fs.Table) + ", " + castKey(fk, ref.ForeignKey, relKind) + ")"
					fast = true
				case keyRecord:
					if isRecordIDField(ref.ForeignKey) {
						src = fk
						fast = true
					}
				}
			}
		}
		if !fast {
			for _, ref := range rel.References {
				switch {
				case ref.OwnPrimaryKey: // has-one: rel.fk = parent.pk
					conds = append(conds, bq(ref.ForeignKey.DBName)+" = "+keyRef("$parent."+bq(ref.PrimaryKey.DBName), ref.PrimaryKey, parentKind, ref.ForeignKey))
				case ref.PrimaryValue == "": // belongs-to: rel.pk = parent.fk
					conds = append(conds, keyRef(bq(ref.PrimaryKey.DBName), ref.PrimaryKey, relKind, ref.ForeignKey)+" = $parent."+bq(ref.ForeignKey.DBName))
				default: // polymorphic type column
					conds = append(conds, bq(ref.ForeignKey.DBName)+" = "+surrealString(ref.PrimaryValue))
				}
			}
		}
		if !stmt.Unscoped {
			if f := fs.LookUpField("DeletedAt"); f != nil && f.DBName != "" {
				conds = append(conds, bq(f.DBName)+" IS NULL")
			}
		}
	}

	if n.on != nil && len(n.on.Exprs) > 0 {
		onStmt := &gorm.Statement{DB: db, Table: n.alias, Clauses: map[string]clause.Clause{}, Vars: stmt.Vars, Context: stmt.Context}
		n.on.Build(onStmt)
		stmt.Vars = onStmt.Vars
		if text := strings.TrimSpace(onStmt.SQL.String()); text != "" {
			conds = append(conds, "("+stripQualifier(text, n.alias)+")")
		}
	}

	q := "(SELECT " + proj + " FROM " + src
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	return q + " LIMIT 1)[0]", nil
}

// keyRef is a reference to a primary key column pk (expr) compared with the
// foreign key column fk: for a table keyed by a plain value (gorm.Model) the
// record id becomes that value, as a string when fk is a string field.
func keyRef(expr string, pk *schema.Field, kind keyKind, fk *schema.Field) string {
	if pk.DBName != "id" || (kind != keyInteger && kind != keyString) {
		return expr
	}
	out := "record::id(" + expr + ")"
	if kind == keyInteger && fk != nil && fk.IndirectFieldType.Kind() == reflect.String {
		out = "<string>" + out
	}
	return out
}

// castKey converts a foreign key value to the key type of the referenced
// table (a string foreign key of an integer-keyed table).
func castKey(expr string, fk *schema.Field, kind keyKind) string {
	if kind == keyInteger && fk.IndirectFieldType.Kind() == reflect.String {
		return "<int>" + expr
	}
	return expr
}

// stripQualifier removes the `alias`. / alias. qualifier from column
// references (outside string literals).
func stripQualifier(s, alias string) string {
	re := regexp.MustCompile("(^|[^\\w$.`])(?:`" + regexp.QuoteMeta(alias) + "`|" + regexp.QuoteMeta(alias) + ")\\.")
	return mapOutsideQuotes(s, func(part string) string { return re.ReplaceAllString(part, "$1") })
}

// joinQualifiedRefRe matches a qualified column reference `t`.`c` / t.c / t.*.
var joinQualifiedRefRe = regexp.MustCompile("(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)\\.(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*|\\*)")

// forEachQualifiedRef calls fn for every qualified reference outside string
// literals and replaces it with what fn returns (ok=false keeps it).
func forEachQualifiedRef(s string, fn func(qual, col string) (string, bool, error)) (string, error) {
	var firstErr error
	out := mapOutsideQuotes(s, func(part string) string {
		var b strings.Builder
		last := 0
		for _, m := range joinQualifiedRefRe.FindAllStringSubmatchIndex(part, -1) {
			if m[0] > 0 {
				c := part[m[0]-1]
				if isIdentByte(c) || c == '$' || c == '.' || c == '`' {
					continue
				}
			}
			qual := strings.Trim(part[m[2]:m[3]], "`")
			col := strings.Trim(part[m[4]:m[5]], "`")
			rep, ok, err := fn(qual, col)
			if err != nil && firstErr == nil {
				firstErr = err
			}
			if !ok {
				continue
			}
			b.WriteString(part[last:m[0]])
			b.WriteString(rep)
			last = m[1]
		}
		b.WriteString(part[last:])
		return b.String()
	})
	return out, firstErr
}

// rewriteJoinQualifiers turns references to association join aliases into
// paths in the combined row: `Manager__Company`.`name` → `Manager`.`Company`.`name`.
func rewriteJoinQualifiers(s string, assocPaths map[string]string) string {
	if len(assocPaths) == 0 {
		return s
	}
	out, _ := forEachQualifiedRef(s, func(qual, col string) (string, bool, error) {
		p, ok := assocPaths[qual]
		if !ok {
			return "", false, nil
		}
		if col == "*" {
			return p, true, nil
		}
		return p + "." + bq(col), true, nil
	})
	return out
}

// referencesAlias reports whether a condition uses a column of one of the
// joined tables (a qualifier in names).
func referencesAlias(s string, names map[string]bool) bool {
	found := false
	_, _ = forEachQualifiedRef(s, func(qual, _ string) (string, bool, error) {
		if names[qual] {
			found = true
		}
		return "", false, nil
	})
	return found
}

// rawJoinHeadRe matches the start of one SQL join.
var rawJoinHeadRe = regexp.MustCompile(`(?is)^\s*(?:(LEFT|RIGHT|FULL|INNER|CROSS|NATURAL)\s+)?(?:(OUTER)\s+)?JOIN\s+`)

// rawJoinStarts are the keywords that start the next join of a raw join text.
var rawJoinStarts = []string{"LEFT JOIN", "LEFT OUTER JOIN", "RIGHT JOIN", "RIGHT OUTER JOIN", "FULL JOIN", "FULL OUTER JOIN", "INNER JOIN", "CROSS JOIN", "NATURAL JOIN", "JOIN"}

// parseRawJoins parses `[LEFT [OUTER]|INNER] JOIN source [[AS] alias] ON cond`,
// possibly several in a row. source is a table or a parenthesised subquery.
func parseRawJoins(text string) ([]*rawJoin, error) {
	text = strings.Join(strings.Fields(text), " ")
	var out []*rawJoin
	rest := text
	for strings.TrimSpace(rest) != "" {
		m := rawJoinHeadRe.FindStringSubmatch(rest)
		if m == nil {
			return nil, fmt.Errorf("%w: cannot parse %q (expected [LEFT|INNER] JOIN table ON condition)", errJoin, text)
		}
		kind := strings.ToUpper(m[1])
		switch kind {
		case "", "INNER", "LEFT":
		default:
			return nil, fmt.Errorf("%w: %s JOIN in %q (only INNER and LEFT joins are emulated)", errJoin, kind, text)
		}
		rest = rest[len(m[0]):]
		rj := &rawJoin{left: kind == "LEFT"}
		if strings.HasPrefix(rest, "(") {
			end := matchingParen(rest, 0)
			if end < 0 {
				return nil, fmt.Errorf("%w: unbalanced parentheses in %q", errJoin, text)
			}
			rj.src = rest[:end+1]
			rest = rest[end+1:]
		} else {
			id := regexp.MustCompile("^(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)").FindString(rest)
			if id == "" {
				return nil, fmt.Errorf("%w: cannot parse the joined table in %q", errJoin, text)
			}
			rj.table = strings.Trim(id, "`")
			rj.src = bq(rj.table)
			rj.alias = rj.table
			rest = rest[len(id):]
		}
		if am := regexp.MustCompile("(?i)^\\s+(?:AS\\s+)?(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)").FindStringSubmatch(rest); am != nil && !strings.EqualFold(am[1], "ON") && !strings.EqualFold(am[1], "USING") {
			rj.alias = strings.Trim(am[1], "`")
			rest = rest[len(am[0]):]
		}
		if rj.alias == "" {
			return nil, fmt.Errorf("%w: a joined subquery needs an alias in %q", errJoin, text)
		}
		on := regexp.MustCompile(`(?i)^\s+ON\s+`).FindString(rest)
		if on == "" {
			return nil, fmt.Errorf("%w: only JOIN … ON … is supported, got %q", errJoin, text)
		}
		rest = rest[len(on):]
		end := topLevelIndex(rest, rawJoinStarts)
		if end < 0 {
			end = len(rest)
		}
		rj.on = strings.TrimSpace(rest[:end])
		rest = rest[end:]
		out = append(out, rj)
	}
	return out, nil
}

// joinRef is a resolved column reference of a join condition.
type joinRef struct {
	expr   string // SurrealQL
	table  string // table it belongs to ("" unknown)
	col    string
	inner  bool // a column of the joined table itself
	nullOK bool // may be NONE (a previous left join / association)
}

// translate rewrites the ON condition into SurrealQL: columns of the joined
// table stay plain fields of the subquery; columns of the base table become
// $sg_r.col, of earlier joins $sg_r.alias.col. Equalities between a plain-key
// id and a foreign key compare keys.
func (rj *rawJoin) translate(d *Dialector, baseTable string, baseNames map[string]bool, prev []*rawJoin, assocPaths map[string]string) error {
	resolve := func(qual, col string) (*joinRef, error) {
		r := &joinRef{col: col}
		switch {
		case qual == "":
			r.expr, r.table, r.inner = bq(col), rj.table, true
		case qual == rj.alias:
			r.expr, r.table, r.inner = bq(col), rj.table, true
		case baseNames[qual]:
			r.expr, r.table = "$sg_r."+bq(col), baseTable
		default:
			found := false
			for _, p := range prev {
				if p.alias == qual {
					r.expr, r.table, r.nullOK, found = "$sg_r."+bq(qual)+"."+bq(col), p.table, true, true
				}
			}
			if !found {
				if p, ok := assocPaths[qual]; ok {
					r.expr, r.nullOK, found = "$sg_r."+p+"."+bq(col), true, true
				}
			}
			if !found {
				return nil, fmt.Errorf("%w: unknown table %q in join condition %q", errJoin, qual, rj.on)
			}
		}
		if col == "*" {
			return nil, fmt.Errorf("%w: %s.* in join condition", errJoin, qual)
		}
		return r, nil
	}

	var parts []string
	for _, cond := range splitTopLevelAnd(rj.on) {
		cond = strings.TrimSpace(cond)
		if m := refEqRefRe.FindStringSubmatch(cond); m != nil {
			l, err := resolve(strings.Trim(m[1], "`"), strings.Trim(m[2], "`"))
			if err != nil {
				return err
			}
			r, err := resolve(strings.Trim(m[3], "`"), strings.Trim(m[4], "`"))
			if err != nil {
				return err
			}
			parts = append(parts, keyEquality(d, l, r))
			continue
		}
		out, err := forEachQualifiedRef(cond, func(qual, col string) (string, bool, error) {
			r, err := resolve(qual, col)
			if err != nil {
				return "", false, err
			}
			return r.expr, true, nil
		})
		if err != nil {
			return err
		}
		parts = append(parts, out)
	}
	rj.on = strings.Join(parts, " AND ")
	return nil
}

// refEqRefRe matches `[q.]c = [q.]c`.
var refEqRefRe = regexp.MustCompile("^\\(?\\s*(?:(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)\\.)?(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)\\s*=\\s*(?:(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)\\.)?(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)\\s*\\)?$")

// keyEquality writes l = r, comparing keys when one side is the record id of
// a table with plain keys and the other a foreign key column.
func keyEquality(d *Dialector, l, r *joinRef) string {
	isPlainID := func(x *joinRef) bool {
		if x.col != "id" || x.table == "" {
			return false
		}
		k := d.tableKeyKind(x.table)
		return k == keyInteger || k == keyString
	}
	if isPlainID(r) && !isPlainID(l) && l.col != "id" {
		l, r = r, l
	}
	if !isPlainID(l) || r.col == "id" {
		return l.expr + " = " + r.expr
	}
	// l is the plain-key id, r a foreign key.
	if l.inner {
		return l.expr + " = type::record(" + surrealString(l.table) + ", " + r.expr + ")"
	}
	eq := r.expr + " = record::id(" + l.expr + ")"
	if l.nullOK {
		return "(" + l.expr + " != NONE AND " + eq + ")"
	}
	return eq
}

// projectionSegments splits an explicit projection over joined rows into
// segments: `t.*` becomes the joined row t (the base row for the base table),
// any other item an object {name: expr}. With grouped, the items become
// `expr AS name` instead (rows are then plain objects).
func projectionSegments(text string, baseNames map[string]bool, plan *joinPlan, assocPaths map[string]string, keyKindOf func(qual string) keyKind, grouped bool) ([]joinSegment, []string, error) {
	var segs []joinSegment
	var sqls []string
	for _, item := range splitTopLevelCommas(text) {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if item == "*" {
			if grouped {
				return nil, nil, fmt.Errorf("%w: SELECT * with GROUP BY", errJoin)
			}
			segs = append(segs, joinSegment{base: true})
			sqls = append(sqls, "$this")
			for _, rj := range plan.raws {
				segs = append(segs, joinSegment{})
				sqls = append(sqls, bq(rj.alias))
			}
			continue
		}
		if m := starRe.FindStringSubmatch(item); m != nil {
			qual := strings.Trim(m[1], "`")
			if grouped {
				return nil, nil, fmt.Errorf("%w: %s with GROUP BY", errJoin, item)
			}
			switch {
			case baseNames[qual]:
				segs = append(segs, joinSegment{base: true})
				sqls = append(sqls, "$this")
			case plan.dropKeys[qual]:
				segs = append(segs, joinSegment{})
				sqls = append(sqls, bq(qual))
			default:
				if p, ok := assocPaths[qual]; ok {
					segs = append(segs, joinSegment{})
					sqls = append(sqls, p)
					continue
				}
				return nil, nil, fmt.Errorf("%w: unknown table in %q", errJoin, item)
			}
			continue
		}
		expr, name := item, ""
		if m := selectAliasRe.FindStringSubmatch(item); m != nil {
			expr, name = m[1], m[2]
		} else if plainRefRe.MatchString(item) {
			name = bareFieldName(item)
		} else {
			return nil, nil, fmt.Errorf("%w: projection %q over joined tables needs an alias (expr AS name)", errJoin, item)
		}
		plainID := false
		if m := plainRefPartsRe.FindStringSubmatch(strings.TrimSpace(expr)); m != nil && strings.Trim(m[2], "`") == "id" {
			k := keyKindOf(strings.Trim(m[1], "`"))
			plainID = k == keyInteger || k == keyString
		}
		expr = rewriteJoinQualifiers(expr, assocPaths)
		if plainID {
			// The key the model holds, as SQL returns it (users:5 → 5).
			expr = "(IF " + expr + " != NONE { record::id(" + expr + ") })"
		}
		if grouped {
			sqls = append(sqls, expr+" AS "+bq(name))
		} else {
			segs = append(segs, joinSegment{})
			sqls = append(sqls, "{"+bq(name)+": "+expr+"}")
		}
	}
	return segs, sqls, nil
}

var (
	starRe          = regexp.MustCompile("^(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)\\.\\*$")
	plainRefPartsRe = regexp.MustCompile("^(?:(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)\\.)?(`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)$")
	plainRefRe      = regexp.MustCompile("^(?:(?:`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)\\.)?(?:`[^`]+`|[A-Za-z_][A-Za-z0-9_]*)$")
)

// bareFieldName is the column name of a (qualified) reference, case kept.
func bareFieldName(s string) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "`", "")
	if i := strings.LastIndex(s, "."); i >= 0 {
		s = s[i+1:]
	}
	return s
}
