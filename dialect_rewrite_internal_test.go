package surrealdb

import (
	"errors"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func TestRewriteSQLDialect(t *testing.T) {
	cases := []struct{ in, want string }{
		// Table aliases.
		{"SELECT * FROM users as u WHERE u.name = $p1 AND `u`.`deleted_at` IS NULL ORDER BY `u`.`id` LIMIT 2",
			"SELECT * FROM users WHERE name = $p1 AND `deleted_at` IS NULL ORDER BY `id` LIMIT 2"},
		{"SELECT a.* FROM accounts AS a WHERE `user_id` IN [$p1]", "SELECT * FROM accounts WHERE `user_id` IN [$p1]"},
		{"SELECT age FROM users u WHERE u.name = 'u.name'", "SELECT age FROM users WHERE name = 'u.name'"},
		{"UPDATE users AS u SET u.age = $p1 WHERE u.id = $p2", "UPDATE users SET age = $p1 WHERE id = $p2"},
		{"DELETE FROM users u WHERE u.id = $p1", "DELETE FROM users WHERE id = $p1"},
		// FROM (subquery) [AS] alias, and a correlated reference in a subquery.
		{"select count(*) from (select name from users where age >= $p1) tmp where 1 = $p2",
			"select count(*) from (select name from users where age >= $p1) where 1 = $p2"},
		{"SELECT * FROM (SELECT `name` FROM `users` WHERE `users`.`deleted_at` IS NULL) as u WHERE `u`.`deleted_at` IS NULL",
			"SELECT * FROM (SELECT `name` FROM `users` WHERE `users`.`deleted_at` IS NULL) WHERE `deleted_at` IS NULL"},
		{"SELECT * FROM users u WHERE u.age > (SELECT math::mean(age) FROM pets p WHERE p.owner = u.id)",
			"SELECT * FROM users WHERE age > (SELECT math::mean(age) FROM pets WHERE owner = $parent.id)"},
		// Schema-qualified tables.
		{"SELECT `name` FROM `test`.`user` WHERE `user`.`deleted_at` IS NULL", "SELECT `name` FROM `user` WHERE `user`.`deleted_at` IS NULL"},
		{"SELECT * FROM test.users AS u WHERE u.x = 1", "SELECT * FROM `users` WHERE x = 1"},
		// CASE and COALESCE.
		{"SELECT (CASE WHEN name=$p1 THEN $p2 ELSE $p3 END) as name FROM `users`",
			"SELECT ((IF name=$p1 THEN $p2 ELSE $p3 END)) as name FROM `users`"},
		{"SELECT CASE WHEN a = 1 THEN 'x' WHEN a = 2 THEN 'y' END AS k FROM t",
			"SELECT (IF a = 1 THEN 'x' ELSE IF a = 2 THEN 'y' END) AS k FROM t"},
		{"SELECT CASE a WHEN 1 THEN CASE WHEN b THEN 'p' ELSE 'q' END ELSE 'z' END AS k FROM t",
			"SELECT (IF (a) = (1) THEN (IF b THEN 'p' ELSE 'q' END) ELSE 'z' END) AS k FROM t"},
		{"SELECT math::sum(CASE WHEN age > 1 THEN 1 ELSE 0 END) FROM t",
			"SELECT math::sum((IF age > 1 THEN 1 ELSE 0 END)) FROM t"},
		{"SELECT COALESCE(age,$p1) FROM `users`", "SELECT (age ?? $p1) FROM `users`"},
		{"SELECT ifnull(u.a, coalesce(b, 'CASE x END')) FROM t u", "SELECT (a ?? (b ?? 'CASE x END')) FROM t"},
		// Left alone: SurrealQL, record access, joins, keyword-looking text.
		{"SELECT * FROM $p1, $p2 WHERE x = 1", "SELECT * FROM $p1, $p2 WHERE x = 1"},
		{"SELECT * FROM ONLY users:1 FETCH x", "SELECT * FROM ONLY users:1 FETCH x"},
		{"SELECT * FROM array::flatten((SELECT * FROM t).map(|$r| $r.a)) WHERE a.b = 1",
			"SELECT * FROM array::flatten((SELECT * FROM t).map(|$r| $r.a)) WHERE a.b = 1"},
		{"SELECT * FROM users INNER JOIN users m ON users.manager_id = m.id",
			"SELECT * FROM users INNER JOIN users m ON users.manager_id = m.id"},
		{"SELECT * FROM t WHERE note = 'FROM x AS y' GROUP ALL", "SELECT * FROM t WHERE note = 'FROM x AS y' GROUP ALL"},
		{"CREATE t SET a = 1; SELECT * FROM t x WHERE x.a = 1", "CREATE t SET a = 1; SELECT * FROM t WHERE a = 1"},
	}
	for _, c := range cases {
		got, err := rewriteSQLDialect(c.in, "test")
		if err != nil {
			t.Errorf("rewriteSQLDialect(%q): %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("rewriteSQLDialect(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestRewriteSQLDialectErrors(t *testing.T) {
	for _, in := range []string{
		"SELECT * FROM (SELECT name FROM users) as u, (SELECT name FROM pets) as p WHERE u.name = p.name",
		"SELECT * FROM users u, pets p",
		"SELECT `name` FROM `gorm`.`user`",
	} {
		if _, err := rewriteSQLDialect(in, "test"); err == nil {
			t.Errorf("rewriteSQLDialect(%q): want an error", in)
		}
	}
	// Without a known database any schema qualifier is dropped.
	if got, err := rewriteSQLDialect("SELECT * FROM `gorm`.`user`", ""); err != nil || got != "SELECT * FROM `user`" {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestTranslateSQLDialectStatement(t *testing.T) {
	db := &gorm.DB{Config: &gorm.Config{}, Statement: &gorm.Statement{}}
	db.Dialector = &Dialector{DSN: "ws://h/rpc?namespace=n&database=test"}
	db.Statement.DB = db
	db.Statement.Table = "u"
	db.Statement.TableExpr = &clause.Expr{SQL: "users as u"}
	db.Statement.SQL.WriteString("SELECT * FROM users as u WHERE `u`.`id` = $p1")
	if !translateSQLDialect(db) {
		t.Fatal(db.Error)
	}
	if got := db.Statement.SQL.String(); got != "SELECT * FROM users WHERE `id` = $p1" {
		t.Errorf("SQL = %q", got)
	}
	if db.Statement.Table != "users" {
		t.Errorf("Table = %q, want the real table", db.Statement.Table)
	}

	db.Statement.SQL.Reset()
	db.Statement.SQL.WriteString("SELECT * FROM `other`.`user`")
	if translateSQLDialect(db) || !errors.Is(db.Error, ErrUnsupportedSQL) || !strings.Contains(db.Error.Error(), "other.user") {
		t.Errorf("want ErrUnsupportedSQL, got %v", db.Error)
	}
}

func TestAddRawInsertIDs(t *testing.T) {
	intKeyed := func(table string) bool { return table == "users" }
	cases := map[string]string{
		"INSERT INTO users(name) VALUES($p1)":                   "INSERT INTO users(name, id) VALUES($p1, sequence::nextval('users_id_seq'))",
		"INSERT INTO `users` (name, age) VALUES (1, 2), (3, 4)": "INSERT INTO `users` (name, age, id) VALUES (1, 2, sequence::nextval('users_id_seq')), (3, 4, sequence::nextval('users_id_seq'))",
		"INSERT INTO users (id, name) VALUES (5, 'x')":          "INSERT INTO users (id, name) VALUES (5, 'x')",
		"INSERT INTO pets (name) VALUES ('x')":                  "INSERT INTO pets (name) VALUES ('x')",
		"INSERT INTO users { name: 'x' }":                       "INSERT INTO users { name: 'x' }",
	}
	for in, want := range cases {
		if got := addRawInsertIDs(in, intKeyed); got != want {
			t.Errorf("addRawInsertIDs(%q)\n got %q\nwant %q", in, got, want)
		}
	}
}

func TestParseAliasedTable(t *testing.T) {
	cases := []struct{ in, table, alias string }{
		{"users as u", "users", "u"},
		{"users AS `u`", "users", "u"},
		{"users u", "users", "u"},
		{"`user`", "user", ""},
		{"gorm.user", "user", ""},
		{"`gorm`.`user` AS x", "user", "x"},
	}
	for _, c := range cases {
		table, alias, ok := parseAliasedTable(c.in)
		if !ok || table != c.table || alias != c.alias {
			t.Errorf("parseAliasedTable(%q) = %q, %q, %v", c.in, table, alias, ok)
		}
	}
	for _, in := range []string{"(?) as u", "a as u, b as p"} {
		if _, _, ok := parseAliasedTable(in); ok {
			t.Errorf("parseAliasedTable(%q): want !ok", in)
		}
	}
}

func TestQuoteToPaths(t *testing.T) {
	d := &Dialector{}
	cases := map[string]string{
		"users":       "`users`",
		"gorm.user":   "`gorm`.`user`",
		"`gorm`.user": "`gorm`.`user`",
		"`a.b`":       "`a.b`",
		"we`ird":      "`we\\`ird`",
	}
	for in, want := range cases {
		var b strings.Builder
		d.QuoteTo(&b, in)
		if b.String() != want {
			t.Errorf("QuoteTo(%q) = %q, want %q", in, b.String(), want)
		}
	}
}
