package surrealdb

import (
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GORM's generics API limits a has-one/has-many preload per parent record
// with PreloadBuilder.LimitPerRecord(n). It builds a SQL window function:
//
//	SELECT * FROM (SELECT *, ROW_NUMBER() OVER (PARTITION BY `user_id` ORDER BY `id` DESC) AS `gorm_preload_rnn`
//	               FROM `pets` WHERE `user_id` IN (…)) t
//	WHERE `gorm_preload_rnn` <= 5
//
// SurrealDB has no window functions. rewritePreloadLimitPerRecord turns the
// statement into a block that reads the (ordered) related rows once and keeps
// the first n of each partition, all on the server:
//
//	SELECT * FROM {
//	  LET $gorm_rows = (SELECT * FROM `pets` WHERE `user_id` IN […] ORDER BY `id` DESC);
//	  RETURN array::flatten(array::map(array::distinct(array::map($gorm_rows, |$r| $r.`user_id`)),
//	    |$k| array::slice(array::filter($gorm_rows, |$r| $r.`user_id` = $k), 0, 5)));
//	}
//
// The rows of one parent keep the requested order.

// preloadRowNumberColumn is the alias GORM gives the ROW_NUMBER() column.
const preloadRowNumberColumn = "gorm_preload_rnn"

// preloadRowNumberSQL is the window expression GORM adds to the inner SELECT.
const preloadRowNumberSQL = "ROW_NUMBER() OVER (PARTITION BY ? ?) AS ?"

// rewritePreloadLimitPerRecord rewrites a LimitPerRecord preload statement in
// place (see above) and reports whether it did.
func rewritePreloadLimitPerRecord(db *gorm.DB) bool {
	stmt := db.Statement
	te := stmt.TableExpr
	if te == nil || strings.TrimSpace(te.SQL) != "(?) t" || len(te.Vars) != 1 {
		return false
	}
	inner, ok := te.Vars[0].(*gorm.DB)
	if !ok || inner == nil || inner.Statement == nil {
		return false
	}
	where, ok := stmt.Clauses["WHERE"].Expression.(clause.Where)
	if !ok {
		return false
	}
	limit, rest, found := splitRowNumberLimit(where.Exprs)
	if !found {
		return false
	}
	sel, ok := inner.Statement.Clauses["SELECT"].Expression.(clause.CommaExpression)
	if !ok {
		return false
	}
	var partition []string
	var order *clause.Clause
	var cols []clause.Expression
	for _, e := range sel.Exprs {
		ex, isExpr := e.(clause.Expr)
		if !isExpr || ex.SQL != preloadRowNumberSQL || len(ex.Vars) != 3 {
			cols = append(cols, e)
			continue
		}
		pb, _ := ex.Vars[0].(clause.CommaExpression)
		for _, p := range pb.Exprs {
			if pe, ok := p.(clause.Expr); ok && len(pe.Vars) == 1 {
				if c, ok := pe.Vars[0].(clause.Column); ok {
					partition = append(partition, c.Name)
				}
			}
		}
		if c, ok := ex.Vars[1].(clause.Clause); ok {
			order = &c
		}
	}
	if len(partition) == 0 {
		return false
	}

	// The inner statement without the window column, ordered by the window's
	// ORDER BY. Session + Clauses() clones the statement, so the caller's
	// builder is left as it was.
	sub := inner.Session(&gorm.Session{}).Clauses()
	if len(cols) == 1 {
		if ex, ok := cols[0].(clause.Expr); ok && strings.TrimSpace(ex.SQL) == "*" {
			cols = nil
		}
	}
	if len(cols) == 0 {
		delete(sub.Statement.Clauses, "SELECT")
	} else {
		sub.Statement.Clauses["SELECT"] = clause.Clause{Name: "SELECT", Expression: clause.CommaExpression{Exprs: cols}}
	}
	if order != nil {
		if _, has := sub.Statement.Clauses["ORDER BY"]; !has {
			sub.Statement.Clauses["ORDER BY"] = *order
		}
	}

	stmt.TableExpr = &clause.Expr{SQL: preloadLimitBlock(partition, limit), Vars: []interface{}{sub}}
	if stmt.Table == "" {
		stmt.Table = sub.Statement.Table
	}
	if len(rest) == 0 {
		delete(stmt.Clauses, "WHERE")
	} else {
		stmt.Clauses["WHERE"] = clause.Clause{Name: "WHERE", Expression: clause.Where{Exprs: rest}}
	}
	return true
}

// splitRowNumberLimit finds `gorm_preload_rnn <= n` among the outer
// conditions and returns n and the other conditions.
func splitRowNumberLimit(exprs []clause.Expression) (limit int, rest []clause.Expression, found bool) {
	for _, e := range exprs {
		if ex, ok := e.(clause.Expr); ok && !found && strings.TrimSpace(ex.SQL) == "? <= ?" && len(ex.Vars) == 2 {
			if c, ok := ex.Vars[0].(clause.Column); ok && c.Name == preloadRowNumberColumn {
				if n, ok := ex.Vars[1].(int); ok {
					limit, found = n, true
					continue
				}
			}
		}
		rest = append(rest, e)
	}
	return limit, rest, found
}

// preloadLimitBlock is the SurrealQL block expression that keeps the first
// limit rows of each partition of the inner query (the single `?`).
func preloadLimitBlock(partition []string, limit int) string {
	key := func(v string) string {
		if len(partition) == 1 {
			return v + "." + quoteIdent(partition[0])
		}
		parts := make([]string, len(partition))
		for i, p := range partition {
			parts[i] = v + "." + quoteIdent(p)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	if limit < 0 {
		limit = 0
	}
	return fmt.Sprintf("{ LET $gorm_rows = (?); RETURN array::flatten(array::map("+
		"array::distinct(array::map($gorm_rows, |$r| %s)), "+
		"|$k| array::slice(array::filter($gorm_rows, |$r| %s = $k), 0, %d))); }",
		key("$r"), key("$r"), limit)
}
