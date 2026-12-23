package surrealdb

import (
	"fmt"
	"regexp"
	"strings"
)

// joinTableRe matches the `FROM a JOIN j ON` GORM builds for association
// queries on a many2many relationship (Association("Languages").Find/Count).
var joinTableRe = regexp.MustCompile("FROM `([^`]+)` (?:INNER )?JOIN `([^`]+)` ON ")

// rewriteJoinTable turns the join-table JOIN of a many2many association query
// into a subquery, since SurrealQL has no JOIN:
//
//	SELECT * FROM `langs` JOIN `user_langs` ON `user_langs`.`lang_code` = `langs`.`code` AND `user_langs`.`user_id` = $p1 WHERE …
//	→ SELECT * FROM `langs` WHERE `langs`.`code` IN (SELECT VALUE `lang_code` FROM `user_langs` WHERE `user_id` = $p1) AND (…)
//
// The ON clause must hold exactly one column link between the two tables;
// the other conditions are on the join table. When the linked column is `id`
// of a table with plain keys (gorm.Model), the join-table values become record
// ids (type::record). Edge tables (RELATE) and anything else are left alone.
func rewriteJoinTable(sql string, d *Dialector) string {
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
		return sql // several joins: not a join-table lookup
	}
	on, tail := strings.TrimSpace(rest[:end]), rest[end:]

	qa, qj := "`"+a+"`.", "`"+j+"`."
	var aCol, jCol string
	var filters []string
	for _, cond := range splitTopLevelAnd(on) {
		cond = strings.TrimSpace(cond)
		if l, r, ok := strings.Cut(cond, " = "); ok {
			l, r = strings.TrimSpace(l), strings.TrimSpace(r)
			if strings.HasPrefix(r, qj) && strings.HasPrefix(l, qa) {
				l, r = r, l
			}
			if strings.HasPrefix(l, qj) && strings.HasPrefix(r, qa) && aCol == "" {
				jCol, aCol = strings.TrimPrefix(l, qj), strings.TrimPrefix(r, qa)
				continue
			}
		}
		if !strings.HasPrefix(cond, qj) || strings.Contains(cond, qa) {
			return sql
		}
		filters = append(filters, strings.ReplaceAll(cond, qj, ""))
	}
	if aCol == "" {
		return sql
	}

	// WHERE conditions only on the join table (its soft-delete filter with a
	// custom join model, SetupJoinTable) belong in the subquery: outside it
	// `join`.`col` would be a path into the outer record.
	var outerWhere []string
	if strings.HasPrefix(strings.ToUpper(tail), "WHERE ") {
		where := tail[len("WHERE "):]
		wend := topLevelIndex(where, []string{"GROUP BY", "GROUP ALL", "ORDER BY", "LIMIT", "START", "OFFSET", "FETCH"})
		if wend < 0 {
			wend = len(where)
		}
		moved := false
		for _, cond := range splitTopLevelAnd(where[:wend]) {
			cond = strings.TrimSpace(cond)
			if strings.Contains(cond, qj) && !strings.Contains(cond, qa) && !strings.Contains(strings.ToUpper(cond), "SELECT") {
				filters = append(filters, strings.ReplaceAll(cond, qj, ""))
				moved = true
				continue
			}
			outerWhere = append(outerWhere, cond)
		}
		if moved {
			tail = where[wend:]
			if len(outerWhere) > 0 {
				tail = "WHERE " + strings.Join(outerWhere, " AND ") + " " + tail
			}
		}
	}

	value := jCol
	if strings.Trim(aCol, "`") == "id" {
		if k := d.tableKeyKind(a); k == keyInteger || k == keyString {
			value = fmt.Sprintf("type::record(%s, %s)", surrealString(a), jCol)
		}
	}
	sub := "SELECT VALUE " + value + " FROM `" + j + "`"
	if len(filters) > 0 {
		sub += " WHERE " + strings.Join(filters, " AND ")
	}
	pred := qa + aCol + " IN (" + sub + ")"

	var b strings.Builder
	b.WriteString(sql[:loc[0]])
	b.WriteString("FROM `" + a + "`")
	if strings.HasPrefix(strings.ToUpper(tail), "WHERE ") {
		where := tail[len("WHERE "):]
		wend := topLevelIndex(where, []string{"GROUP BY", "GROUP ALL", "ORDER BY", "LIMIT", "START", "OFFSET", "FETCH"})
		if wend < 0 {
			wend = len(where)
		}
		b.WriteString(" WHERE " + pred + " AND (" + strings.TrimSpace(where[:wend]) + ") ")
		b.WriteString(where[wend:])
	} else {
		b.WriteString(" WHERE " + pred + " ")
		b.WriteString(tail)
	}
	return strings.TrimSpace(b.String())
}

// splitTopLevelAnd splits s at the AND keywords outside quotes and brackets.
func splitTopLevelAnd(s string) []string {
	var parts []string
	depth, start := 0, 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\'', '"', '`':
			i = skipQuoted(s, i) - 1
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			depth--
		default:
			if depth == 0 && wordAt(s, i, "AND") {
				parts = append(parts, s[start:i])
				start = i + 3
				i += 2
			}
		}
	}
	return append(parts, s[start:])
}

// subqueryIDRe matches `col IN (SELECT VALUE id FROM table` (after
// rewriteInSubqueries), capturing the outer column and the table.
var subqueryIDRe = regexp.MustCompile(`(?i)(\(?\s*(?:` + "`?" + `[A-Za-z_][A-Za-z0-9_]*` + "`?" + `\.)?` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\s*\)?)(\s+IN\s+\(\s*SELECT\s+VALUE\s+)` + "`?id`?" + `(\s+FROM\s+` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?)")

// unwrapSubqueryKeys makes `user_id IN (SELECT VALUE id FROM users …)` compare
// plain keys: for a table with integer or string keys (gorm.Model) the
// subquery selects record::id(id), the key the foreign key column holds. A
// comparison of `id` itself with the subquery keeps the record ids.
//
// The other way round, `id IN (SELECT VALUE company_id FROM users …)` on a
// table with plain keys (table being the statement's table) turns the
// selected foreign keys into record ids: type::record('companies', company_id).
func unwrapSubqueryKeys(sql string, d *Dialector, table string) string {
	if !strings.Contains(strings.ToUpper(sql), "SELECT VALUE") {
		return sql
	}
	sql = subqueryIDRe.ReplaceAllStringFunc(sql, func(m string) string {
		sub := subqueryIDRe.FindStringSubmatch(m)
		if strings.EqualFold(sub[2], "id") {
			return m
		}
		if k := d.tableKeyKind(sub[5]); k != keyInteger && k != keyString {
			return m
		}
		return sub[1] + sub[3] + "record::id(id)" + sub[4]
	})
	locs := subqueryFKRe.FindAllStringSubmatchIndex(sql, -1)
	for i := len(locs) - 1; i >= 0; i-- {
		l := locs[i]
		colStart, colEnd := l[6], l[7]
		if !idBoundaryOK(sql, l[2]) || strings.EqualFold(strings.Trim(sql[colStart:colEnd], "`"), "id") {
			continue
		}
		var outer string
		if l[4] >= 0 {
			outer = sql[l[4]:l[5]]
		} else {
			outer = tableAt(sql, l[0], table)
		}
		if k := d.tableKeyKind(outer); k != keyInteger && k != keyString {
			continue
		}
		col := sql[colStart:colEnd]
		sql = sql[:colStart] + "type::record(" + surrealString(outer) + ", " + col + ")" + sql[colEnd:]
	}
	return sql
}

// subqueryFKRe matches `[(][table.]id[)] IN (SELECT VALUE col` — group 1 the
// id reference, group 2 the selected column, group 3 an optional qualifier.
var subqueryFKRe = regexp.MustCompile(`(?i)(\(?\s*(?:` + "`?" + `([A-Za-z_][A-Za-z0-9_]*)` + "`?" + `\.)?` + "`?id`?" + `\s*\)?)\s+IN\s+\(\s*SELECT\s+VALUE\s+(` + "`?[A-Za-z_][A-Za-z0-9_]*`?" + `)\s+FROM\b`)
