package surrealdb

import (
	"context"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// stringKeySubqueryRe matches `[(][t.]col[)] IN (SELECT VALUE record::id(id)`
// (the key subquery unwrapSubqueryKeys builds), capturing the qualifier and
// the column.
var stringKeySubqueryRe = regexp.MustCompile("(?i)\\(?\\s*(?:`?([A-Za-z_][A-Za-z0-9_]*)`?\\.)?`?([A-Za-z_][A-Za-z0-9_]*)`?\\s*\\)?\\s+IN\\s+\\(\\s*SELECT\\s+VALUE\\s+(record::id\\(id\\))")

// stringifySubqueryKeys makes a Go string column of the statement's model
// compare with the keys of `IN (SELECT VALUE record::id(id) …)`: a polymorphic
// `OwnerID string` holds "7" for the owner users:7, and SurrealDB compares 7
// and "7" as different values (SQL databases convert). The subquery then
// selects `<string> record::id(id)`. Used by association operations such as
// `Set(clause.Association{Type: clause.OpUnlink})` on a polymorphic has-many.
func stringifySubqueryKeys(sql string, stmt *gorm.Statement) string {
	if stmt == nil || stmt.Schema == nil || !strings.Contains(sql, "record::id(id)") {
		return sql
	}
	locs := stringKeySubqueryRe.FindAllStringSubmatchIndex(sql, -1)
	for i := len(locs) - 1; i >= 0; i-- {
		l := locs[i]
		if l[2] >= 0 && sql[l[2]:l[3]] != stmt.Table {
			continue
		}
		f := stmt.Schema.LookUpField(sql[l[4]:l[5]])
		if f == nil || f.DBName == "" || f.IndirectFieldType.Kind() != reflect.String {
			continue
		}
		sql = sql[:l[6]] + "<string> " + sql[l[6]:]
	}
	return sql
}

// selectHeadOnlyRe matches the start of a SELECT statement.
var selectHeadOnlyRe = regexp.MustCompile(`(?is)^\s*SELECT\s`)

// resetEmptySliceDest empties a slice destination when a SELECT returned no
// rows, as GORM's Scan does: `db.Find(&rows)` into a slice that already held
// records (a reload after a delete) must leave it empty, not stale.
func resetEmptySliceDest(db *gorm.DB, sql string) {
	if db.Statement.Dest == nil || !selectHeadOnlyRe.MatchString(sql) {
		return
	}
	rv := reflect.ValueOf(db.Statement.Dest)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return
	}
	rv = rv.Elem()
	if rv.Kind() == reflect.Interface && !rv.IsNil() { // Find(&v), v holding &[]T
		rv = rv.Elem()
		for rv.Kind() == reflect.Pointer && !rv.IsNil() {
			rv = rv.Elem()
		}
	}
	if rv.Kind() == reflect.Slice && rv.CanSet() && rv.Len() > 0 {
		rv.Set(rv.Slice(0, 0))
	}
}

// fullRowSelectRe matches a SELECT of whole records (`SELECT * FROM …`).
var fullRowSelectRe = regexp.MustCompile(`(?is)^\s*SELECT\s+\*\s+FROM\s`)

// zeroMissingFields sets the columns of sch that the result row m does not
// have to their zero value, for a `SELECT *` (isFullRow). SurrealDB leaves a
// field unset (NONE) instead of storing NULL, so a record whose foreign key was
// cleared comes back without it; a SQL driver returns NULL for every column of
// `SELECT *` and GORM overwrites the destination's field. Without this,
// reloading into the same struct (`db.First(&user, user.ID)` after an unlink)
// would keep the stale value.
func zeroMissingFields(ctx context.Context, sch *schema.Schema, rv reflect.Value, m map[string]interface{}) {
	for _, field := range sch.Fields {
		if field.DBName == "" || !field.Readable {
			continue
		}
		if _, ok := m[field.DBName]; ok {
			continue
		}
		if _, isZero := field.ValueOf(ctx, rv); isZero {
			continue // also keeps nil embedded pointers nil
		}
		fv := field.ReflectValueOf(ctx, rv)
		if fv.CanSet() {
			fv.Set(reflect.Zero(fv.Type()))
		}
	}
}

// ---------------------------------------------------------------------------
// Composite primary keys that include `id` (keyCompositeID)
// ---------------------------------------------------------------------------

var (
	// compositeIDCmpRe: [`t`.]`id` followed by a comparison operator; group 1
	// is the column reference, group 2 the qualifier.
	compositeIDCmpRe = backtickRe(`((?:~?([A-Za-z_][A-Za-z0-9_]*)~?\.)?~?\b[iI][dD]\b~?)\s*(?:!=|<=|>=|=|<|>|(?i:NOT\s+IN|IN|NOT\s+INSIDE|INSIDE)\b)`)
	// compositeIDValueRe: SELECT VALUE id FROM t — group 1 `id`, group 2 t.
	compositeIDValueRe = backtickRe(`(?i)SELECT\s+VALUE\s+(~?id~?)\s+FROM\s+~?([A-Za-z_][A-Za-z0-9_]*)~?`)
)

// backtickRe compiles a pattern written as a raw string with ~ standing for a
// backtick.
func backtickRe(p string) *regexp.Regexp {
	return regexp.MustCompile(strings.ReplaceAll(p, "~", "`"))
}

// compositeIDRefs rewrites comparisons on the `id` column of tables keyed by a
// composite primary key that includes `id` (record id `blogs:[1, 'ZH']`):
// such a record has no `id` field besides its record id, so `id = $p1`
// becomes `record::id(id)[0] = $p1` (the position of `id` in the key), and
// `SELECT VALUE id FROM blogs` selects that part. table is the statement's
// table, for unqualified columns outside a FROM.
func compositeIDRefs(sql string, d *Dialector, table string) string {
	if d == nil || !strings.Contains(strings.ToLower(sql), "id") {
		return sql
	}
	part := func(t string) (int, bool) { return d.tableKeyKind(t).compositeIDIndex() }
	locs := compositeIDValueRe.FindAllStringSubmatchIndex(sql, -1)
	for i := len(locs) - 1; i >= 0; i-- {
		l := locs[i]
		if idx, ok := part(sql[l[4]:l[5]]); ok {
			sql = sql[:l[2]] + "record::id(id)[" + itoa(idx) + "]" + sql[l[3]:]
		}
	}
	locs = compositeIDCmpRe.FindAllStringSubmatchIndex(sql, -1)
	for i := len(locs) - 1; i >= 0; i-- {
		l := locs[i]
		if !idBoundaryOK(sql, l[0]) {
			continue
		}
		t := ""
		if l[4] >= 0 {
			t = sql[l[4]:l[5]]
		} else {
			t = tableAt(sql, l[0], table)
		}
		if idx, ok := part(t); ok {
			ref := sql[l[2]:l[3]]
			sql = sql[:l[2]] + "record::id(" + ref + ")[" + itoa(idx) + "]" + sql[l[3]:]
		}
	}
	return sql
}

func itoa(i int) string { return strconv.Itoa(i) }

// tupleInRe matches a SQL row-value IN list of placeholders,
// `(a, b) [NOT] IN (($p1,$p2),($p3,$p4))`: group 1 the columns, group 2 NOT,
// group 3 the tuples.
var tupleInRe = backtickRe(`(?i)\(\s*((?:~?[A-Za-z_][A-Za-z0-9_]*~?\.)?~?[A-Za-z_][A-Za-z0-9_]*~?(?:\s*,\s*(?:~?[A-Za-z_][A-Za-z0-9_]*~?\.)?~?[A-Za-z_][A-Za-z0-9_]*~?)+)\s*\)\s+(NOT\s+)?IN\s+\(\s*(\(\s*\$p\d+(?:\s*,\s*\$p\d+)*\s*\)(?:\s*,\s*\(\s*\$p\d+(?:\s*,\s*\$p\d+)*\s*\))*)\s*\)`)

// rewriteTupleIn turns a row-value IN (GORM's condition on composite keys,
// e.g. in the JOIN ON of a many2many association query) into an array
// membership test: `(a, b) IN (($p1,$p2))` → `[a, b] IN [[$p1, $p2]]`. An
// `id` column of a composite-key table is compared by its key part
// (compositeIDRefs).
func rewriteTupleIn(sql string, d *Dialector, table string) string {
	locs := tupleInRe.FindAllStringSubmatchIndex(sql, -1)
	for i := len(locs) - 1; i >= 0; i-- {
		l := locs[i]
		cols := splitTopLevelCommas(sql[l[2]:l[3]])
		for j, c := range cols {
			c = strings.TrimSpace(c)
			if m := plainColumnRe.FindStringSubmatch(c); m != nil && strings.Trim(m[2], "`") == "id" {
				t := strings.Trim(m[1], "`")
				if t == "" {
					t = tableAt(sql, l[0], table)
				}
				if idx, ok := d.tableKeyKind(t).compositeIDIndex(); ok {
					c = "record::id(" + c + ")[" + itoa(idx) + "]"
				}
			}
			cols[j] = c
		}
		tuples := strings.NewReplacer("(", "[", ")", "]").Replace(sql[l[6]:l[7]])
		repl := "[" + strings.Join(cols, ", ") + "] IN [" + tuples + "]"
		if l[4] >= 0 {
			repl = "!(" + repl + ")"
		}
		sql = sql[:l[0]] + repl + sql[l[1]:]
	}
	return sql
}

// rewriteMultiKeyJoin turns the join-table JOIN of a many2many association
// query whose ON clause links several columns (composite keys:
// `j.tag_id = tags.id AND j.tag_locale = tags.locale AND …`) into an array
// membership subquery, as rewriteJoinTable does for one link:
//
//	FROM `tags` JOIN `blog_tags` ON `blog_tags`.`tag_id` = `tags`.`id` AND `blog_tags`.`tag_locale` = `tags`.`locale` AND <join filters> [WHERE …]
//	→ FROM `tags` WHERE [record::id(`tags`.`id`)[0], `tags`.`locale`] IN (SELECT VALUE [`tag_id`, `tag_locale`] FROM `blog_tags` WHERE <join filters>) [AND (…)]
//
// A single link is left to rewriteJoinTable.
func rewriteMultiKeyJoin(sql string, d *Dialector) string {
	loc := joinTableRe.FindStringSubmatchIndex(sql)
	if loc == nil {
		return sql
	}
	a, j := sql[loc[2]:loc[3]], sql[loc[4]:loc[5]]
	if _, isEdge := d.FindEdgeTable(j); isEdge {
		return sql
	}
	rest := sql[loc[1]:]
	end := topLevelIndex(rest, []string{"WHERE", "GROUP BY", "GROUP ALL", "ORDER BY", "LIMIT", "START", "OFFSET", "FETCH", "JOIN"})
	if end < 0 {
		end = len(rest)
	}
	if strings.HasPrefix(strings.ToUpper(rest[end:]), "JOIN") {
		return sql
	}
	on, tail := strings.TrimSpace(rest[:end]), rest[end:]
	qa, qj := "`"+a+"`.", "`"+j+"`."
	var aCols, jCols, filters []string
	for _, cond := range splitTopLevelAnd(on) {
		cond = strings.TrimSpace(cond)
		if l, r, ok := strings.Cut(cond, " = "); ok {
			l, r = strings.TrimSpace(l), strings.TrimSpace(r)
			if strings.HasPrefix(r, qj) && strings.HasPrefix(l, qa) {
				l, r = r, l
			}
			if strings.HasPrefix(l, qj) && strings.HasPrefix(r, qa) && plainColumnRe.MatchString(l) && plainColumnRe.MatchString(r) {
				jCols = append(jCols, strings.TrimPrefix(l, qj))
				aCols = append(aCols, strings.TrimPrefix(r, qa))
				continue
			}
		}
		if !strings.Contains(cond, qj) || strings.Contains(cond, qa) {
			return sql
		}
		filters = append(filters, strings.ReplaceAll(cond, qj, ""))
	}
	if len(aCols) == 0 {
		return sql
	}
	if len(aCols) == 1 {
		// One link: rewriteJoinTable's case, unless it cannot take it (a
		// join filter that is not a plain `j`.col condition, such as a
		// composite-key row-value IN, or a composite-key outer table).
		_, composite := d.tableKeyKind(a).compositeIDIndex()
		plain := true
		for _, f := range filters {
			if !strings.HasPrefix(strings.TrimSpace(f), "`") {
				plain = false
			}
		}
		if plain && !composite {
			return sql
		}
	}
	var where []string
	if strings.HasPrefix(strings.ToUpper(tail), "WHERE ") {
		w := tail[len("WHERE "):]
		wend := topLevelIndex(w, []string{"GROUP BY", "GROUP ALL", "ORDER BY", "LIMIT", "START", "OFFSET", "FETCH"})
		if wend < 0 {
			wend = len(w)
		}
		for _, cond := range splitTopLevelAnd(w[:wend]) {
			cond = strings.TrimSpace(cond)
			if strings.Contains(cond, qj) && !strings.Contains(cond, qa) && !strings.Contains(strings.ToUpper(cond), "SELECT") {
				filters = append(filters, strings.ReplaceAll(cond, qj, ""))
			} else {
				where = append(where, cond)
			}
		}
		tail = w[wend:]
	}
	outer := make([]string, len(aCols))
	for i, c := range aCols {
		outer[i] = qa + c
		if strings.Trim(c, "`") != "id" {
			continue
		}
		k := d.tableKeyKind(a)
		if idx, ok := k.compositeIDIndex(); ok {
			outer[i] = "record::id(" + qa + c + ")[" + itoa(idx) + "]"
		} else if k == keyInteger || k == keyString {
			outer[i] = "record::id(" + qa + c + ")"
		}
	}
	sub := "SELECT VALUE [" + strings.Join(jCols, ", ") + "] FROM `" + j + "`"
	lhs := "[" + strings.Join(outer, ", ") + "]"
	if len(jCols) == 1 {
		sub = "SELECT VALUE " + jCols[0] + " FROM `" + j + "`"
		lhs = outer[0]
	}
	if len(filters) > 0 {
		sub += " WHERE " + strings.Join(filters, " AND ")
	}
	pred := lhs + " IN (" + sub + ")"
	if len(where) > 0 {
		pred += " AND (" + strings.Join(where, " AND ") + ")"
	}
	return strings.TrimSpace(sql[:loc[0]] + "FROM `" + a + "` WHERE " + pred + " " + strings.TrimSpace(tail))
}
