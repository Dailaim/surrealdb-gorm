package surrealdb

import "testing"

func TestRewriteScalarSubqueries(t *testing.T) {
	type company struct {
		ID   uint
		Name string
	}
	type user struct {
		ID        uint
		Name      string
		CompanyID uint
	}
	d := &Dialector{}
	d.noteSchema(parseSchema(t, &company{}), "companies")
	d.noteSchema(parseSchema(t, &user{}), "users")

	cases := []struct{ name, in, want string }{
		{
			"no subquery",
			"SELECT * FROM `users` WHERE age > $p1",
			"SELECT * FROM `users` WHERE age > $p1",
		},
		{
			"aggregate operand gets GROUP ALL",
			"SELECT * FROM `users` WHERE age >= (SELECT AVG(age) FROM `users` WHERE name = $p1)",
			"SELECT * FROM `users` WHERE age >= (SELECT AVG(age) AS __scalar FROM `users` WHERE name = $p1 GROUP ALL)[0].__scalar",
		},
		{
			"aggregate with its own alias, GROUP ALL before ORDER BY",
			"SELECT * FROM `users` WHERE age < (SELECT max(age) AS m FROM `users` ORDER BY age)",
			"SELECT * FROM `users` WHERE age < (SELECT max(age) AS __scalar FROM `users` GROUP ALL ORDER BY age)[0].__scalar",
		},
		{
			"left operand",
			"SELECT * FROM `users` WHERE (SELECT count(*) FROM `pets`) > age",
			"SELECT * FROM `users` WHERE (SELECT count(*) AS __scalar FROM `pets` GROUP ALL)[0].__scalar > age",
		},
		{
			"plain column gets LIMIT 1",
			"SELECT * FROM `users` WHERE name = (SELECT name FROM `companies` WHERE id = $p1)",
			"SELECT * FROM `users` WHERE name = (SELECT name AS __scalar FROM `companies` WHERE id = $p1 LIMIT 1)[0].__scalar",
		},
		{
			"existing LIMIT kept, LIMIT before START",
			"SELECT * FROM `a` WHERE x = (SELECT y FROM `b` LIMIT 2) AND z = (SELECT y FROM `b` ORDER BY y START 3)",
			"SELECT * FROM `a` WHERE x = (SELECT y AS __scalar FROM `b` LIMIT 2)[0].__scalar AND z = (SELECT y AS __scalar FROM `b` ORDER BY y LIMIT 1 START 3)[0].__scalar",
		},
		{
			"correlated SET with integer keys",
			"UPDATE `users` SET `name`=(SELECT `name` FROM `companies` WHERE companies.id = users.company_id) WHERE 1 = 1",
			"UPDATE `users` SET `name`=(SELECT `name` AS __scalar FROM `companies` WHERE record::id(id) = $parent.company_id LIMIT 1)[0].__scalar WHERE 1 = 1",
		},
		{
			"correlated with backticks, alias and reversed equality",
			"SELECT * FROM `users` WHERE name != (SELECT c.name FROM `companies` c WHERE `users`.`company_id` = c.id AND c.name != $p1)",
			"SELECT * FROM `users` WHERE name != (SELECT name AS __scalar FROM `companies` WHERE $parent.`company_id` = record::id(id) AND name != $p1 LIMIT 1)[0].__scalar",
		},
		{
			"enclosing id unwrapped",
			"SELECT * FROM `companies` WHERE name = (SELECT name FROM `users` WHERE users.company_id = companies.id)",
			"SELECT * FROM `companies` WHERE name = (SELECT name AS __scalar FROM `users` WHERE company_id = record::id($parent.id) LIMIT 1)[0].__scalar",
		},
		{
			"nested scalar inside a scalar",
			"SELECT * FROM `u` WHERE a > (SELECT AVG(a) FROM `u` WHERE b < (SELECT MIN(b) FROM `v`))",
			"SELECT * FROM `u` WHERE a > (SELECT AVG(a) AS __scalar FROM `u` WHERE b < (SELECT MIN(b) AS __scalar FROM `v` GROUP ALL)[0].__scalar GROUP ALL)[0].__scalar",
		},
		{
			"IN subquery is membership",
			"SELECT * FROM `users` WHERE name IN (SELECT VALUE name FROM `users` WHERE age > $p1)",
			"SELECT * FROM `users` WHERE name IN (SELECT VALUE name FROM `users` WHERE age > $p1)",
		},
		{
			"scalar nested in an IN subquery",
			"SELECT * FROM `users` WHERE name IN (SELECT name FROM `users` WHERE age > (SELECT AVG(age) FROM `users`))",
			"SELECT * FROM `users` WHERE name IN (SELECT name FROM `users` WHERE age > (SELECT AVG(age) AS __scalar FROM `users` GROUP ALL)[0].__scalar)",
		},
		{
			"FROM subquery, EXISTS translation and SELECT VALUE untouched",
			"SELECT * FROM (SELECT AVG(age) AS a FROM `users` GROUP BY name) WHERE (array::len((SELECT VALUE 1 FROM `p` LIMIT 1)) > 0) AND x = (SELECT VALUE y FROM `z`)",
			"SELECT * FROM (SELECT AVG(age) AS a FROM `users` GROUP BY name) WHERE (array::len((SELECT VALUE 1 FROM `p` LIMIT 1)) > 0) AND x = (SELECT VALUE y FROM `z`)",
		},
		{
			"several columns or * are not scalars",
			"SELECT * FROM `a` WHERE x = (SELECT y, z FROM `b`) AND w = (SELECT * FROM `b`)",
			"SELECT * FROM `a` WHERE x = (SELECT y, z FROM `b`) AND w = (SELECT * FROM `b`)",
		},
		{
			"string literal containing a subquery",
			"SELECT * FROM `a` WHERE x = '(SELECT y FROM b)'",
			"SELECT * FROM `a` WHERE x = '(SELECT y FROM b)'",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := rewriteScalarSubqueries(c.in, d); got != c.want {
				t.Errorf("\n got: %s\nwant: %s", got, c.want)
			}
		})
	}
}

func TestRewriteSQLTextScalarSubquery(t *testing.T) {
	got := rewriteSQLText("SELECT * FROM `users` WHERE age >= (SELECT AVG(age) FROM `users`)", map[string]interface{}{})
	want := "SELECT * FROM `users` WHERE age >= (SELECT math::mean(age) AS __scalar FROM `users` GROUP ALL)[0].__scalar"
	if got != want {
		t.Errorf("\n got: %s\nwant: %s", got, want)
	}
}
