package surrealdb

import (
	"database/sql/driver"
	"strings"
	"testing"
)

func TestParseRawJoinSelect(t *testing.T) {
	if _, ok, err := parseRawJoinSelect("SELECT string::join(', ', tags) AS t, `join` FROM users WHERE x.join = 1"); ok || err != nil {
		t.Errorf("no SQL join: ok=%v err=%v", ok, err)
	}

	q, ok, err := parseRawJoinSelect("SELECT * FROM users INNER JOIN users Manager ON users.manager_id = Manager.id WHERE users.id = $p1")
	if !ok || err != nil {
		t.Fatalf("self-join: ok=%v err=%v", ok, err)
	}
	if q.proj != "*" || q.table != "users" || q.alias != "" || q.where != "users.id = $p1" || q.tail != "" || len(q.joins) != 1 {
		t.Errorf("self-join = %+v", q)
	}
	if j := q.joins[0]; j.table != "users" || j.alias != "Manager" || j.left || j.on != "users.manager_id = Manager.id" {
		t.Errorf("join = %+v", j)
	}

	q, _, err = parseRawJoinSelect("SELECT u.name, p.name AS pet FROM `users` AS u LEFT OUTER JOIN pets p ON p.user_id = u.id AND p.name != 'a JOIN b' ORDER BY u.name DESC LIMIT 10 OFFSET 5")
	if err != nil {
		t.Fatal(err)
	}
	if q.table != "users" || q.alias != "u" || q.where != "" || q.tail != "ORDER BY u.name DESC LIMIT 10 START 5" || !q.joins[0].left || q.joins[0].alias != "p" {
		t.Errorf("left join = %+v %+v", q, q.joins[0])
	}

	for _, bad := range []string{
		"SELECT * FROM users u RIGHT JOIN pets p ON p.user_id = u.id",
		"SELECT * FROM users u FULL JOIN pets p ON p.user_id = u.id",
		"SELECT * FROM users u CROSS JOIN pets p",
		"SELECT * FROM users u NATURAL JOIN pets p",
		"SELECT * FROM users u JOIN pets p USING (user_id)",
		"SELECT u.name FROM users u JOIN pets p ON p.user_id = u.id GROUP BY u.name",
		"SELECT u.name FROM users u JOIN pets p ON p.user_id = u.id HAVING u.name = 'a'",
		"SELECT COUNT(*) FROM users u JOIN pets p ON p.user_id = u.id",
		"SELECT DISTINCT u.name FROM users u JOIN pets p ON p.user_id = u.id",
		"SELECT * FROM users u, pets p JOIN toys t ON t.pet_id = p.id",
		"SELECT * FROM users u JOIN pets p ON p.user_id = u.id UNION SELECT * FROM users",
		"SELECT * FROM (SELECT * FROM users) AS u JOIN pets p ON p.user_id = u.id",
		"SELECT * FROM users u JOIN pets p ON p.user_id = u.id LIMIT 5, 10",
		"SELECT * FROM users u JOIN pets p ON p.user_id = u.id; SELECT 1",
		"UPDATE users u JOIN pets p ON p.user_id = u.id SET u.name = 'x'",
		"DELETE u FROM users u JOIN pets p ON p.user_id = u.id",
	} {
		if _, ok, err := parseRawJoinSelect(bad); !ok || err == nil {
			t.Errorf("%q: ok=%v err=%v", bad, ok, err)
		}
	}
}

func TestBuildRawJoinSQL(t *testing.T) {
	d := &Dialector{}
	d.keyTables.Store("users", keyInteger)
	d.keyTables.Store("pets", keyInteger)

	q, _, _ := parseRawJoinSelect("SELECT * FROM users INNER JOIN users Manager ON users.manager_id = Manager.id WHERE users.id = $p1")
	sql, plan, err := buildRawJoinSQL(d, q)
	if err != nil {
		t.Fatal(err)
	}
	want := "SELECT VALUE sg_row FROM (SELECT [$this, `Manager`] AS sg_row, * FROM (SELECT * FROM array::flatten((SELECT * FROM `users` AS `users` WHERE users.id = $p1)" +
		".map(|$sg_r| (SELECT * FROM `users` WHERE `id` = type::record('users', $sg_r.`manager_id`)).map(|$sg_j| object::extend($sg_r, {`Manager`: $sg_j}))))) AS `users`)"
	if sql != want {
		t.Errorf("sql =\n%s\nwant\n%s", sql, want)
	}
	if len(plan.segments) != 2 || !plan.segments[0].base || !plan.dropKeys["Manager"] || !plan.decode {
		t.Errorf("plan = %+v", plan)
	}
	// The dialect rewrite strips the base qualifiers.
	out, err := rewriteSQLDialect(sql, "")
	if err != nil || strings.Contains(out, "users.") || strings.Contains(out, "AS `users`") {
		t.Errorf("rewritten = %s, %v", out, err)
	}

	// Conditions on the joined table run over the joined rows; their ids
	// compare as plain keys.
	q, _, _ = parseRawJoinSelect("SELECT u.name, m.id FROM users u LEFT JOIN users m ON u.manager_id = m.id WHERE u.name = $p1 AND (m.id = $p2 OR id = $p3) ORDER BY m.name")
	sql, plan, err = buildRawJoinSQL(d, q)
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{
		"(SELECT * FROM `users` AS `u` WHERE u.name = $p1)",
		" || [$sg_r]",
		"[{`name`: u.name}, {`id`: (IF m.id != NONE { record::id(m.id) })}] AS sg_row",
		"WHERE ((IF `m`.`id` != NONE { record::id(`m`.`id`) }) = $p2 OR (IF `id` != NONE { record::id(`id`) }) = $p3) ORDER BY m.name)",
	} {
		if !strings.Contains(sql, part) {
			t.Errorf("sql lacks %q:\n%s", part, sql)
		}
	}
	if len(plan.segments) != 2 || plan.segments[0].base {
		t.Errorf("segments = %+v", plan.segments)
	}

	// The same name for two tables is ambiguous.
	q, _, _ = parseRawJoinSelect("SELECT * FROM users JOIN users ON users.manager_id = users.id")
	if _, _, err := buildRawJoinSQL(d, q); err == nil {
		t.Error("ambiguous self-join: no error")
	}
	q, _, _ = parseRawJoinSelect("SELECT * FROM users u JOIN pets p ON p.user_id = x.id")
	if _, _, err := buildRawJoinSQL(d, q); err == nil {
		t.Error("unknown table in ON: no error")
	}
}

func TestSegmentRows(t *testing.T) {
	plan := &joinPlan{segments: []joinSegment{{base: true}, {}}, dropKeys: map[string]bool{"m": true}}
	result := []interface{}{
		[]interface{}{map[string]interface{}{"id": 1, "name": "a", "m": map[string]interface{}{"id": 2}}, map[string]interface{}{"id": 2, "name": "b"}},
		[]interface{}{map[string]interface{}{"id": 2, "name": "b"}, nil},
	}
	r := segmentRows(plan, result)
	if got := strings.Join(r.Columns(), ","); got != "id,name,id,name" {
		t.Fatalf("columns = %s", got)
	}
	dest := make([]driver.Value, 4)
	if err := r.Next(dest); err != nil || dest[0] != int64(1) || dest[2] != int64(2) || dest[3] != "b" {
		t.Errorf("row 1 = %v, %v", dest, err)
	}
	if err := r.Next(dest); err != nil || dest[0] != int64(2) || dest[2] != nil || dest[3] != nil {
		t.Errorf("row 2 = %v, %v", dest, err)
	}
}
