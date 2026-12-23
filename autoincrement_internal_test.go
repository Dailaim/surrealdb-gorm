package surrealdb

import (
	"database/sql"
	"reflect"
	"testing"
	"time"

	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/dailaim/surrealdb-gorm/v2/models"
)

type aiUser struct {
	gorm.Model
	Name string
}

type aiInt64 struct {
	ID   int64 `gorm:"primaryKey;autoIncrement"`
	Name string
}

type aiNoAuto struct {
	ID   int `gorm:"primaryKey;autoIncrement:false"`
	Name string
}

type aiCode struct {
	Code string `gorm:"primaryKey"`
}

type aiComposite struct {
	ID   uint   `gorm:"primaryKey"`
	Lang string `gorm:"primaryKey"`
}

type aiRecord struct {
	models.BaseModel
	Name string
}

func TestAutoIncrementField(t *testing.T) {
	cases := []struct {
		model interface{}
		auto  bool
		kind  keyKind
	}{
		{&aiUser{}, true, keyInteger},
		{&aiInt64{}, true, keyInteger},
		{&aiNoAuto{}, false, keyInteger},
		{&aiCode{}, false, keyUnknown},         // key column is not `id`
		{&aiComposite{}, true, keyCompositeID}, // ID + Lang: t:[1, 'en'], id is part 0
		{&aiRecord{}, false, keyRecord},
	}
	for _, c := range cases {
		s := parseSchema(t, c.model)
		if got := autoIncrementField(s) != nil; got != c.auto {
			t.Errorf("%T: autoIncrementField = %v, want %v", c.model, got, c.auto)
		}
		if got := schemaKeyKind(s); got != c.kind {
			t.Errorf("%T: schemaKeyKind = %v, want %v", c.model, got, c.kind)
		}
	}
	if sequenceName("users") != "users_id_seq" {
		t.Errorf("sequenceName = %q", sequenceName("users"))
	}
}

// testDB returns a *gorm.DB (no connection) whose statement holds sql and vars.
func testDB(d *Dialector, table, sqlText string, vars ...interface{}) *gorm.DB {
	db := &gorm.DB{Config: &gorm.Config{Dialector: d}}
	db.Statement = &gorm.Statement{DB: db, Table: table, Vars: vars, Clauses: map[string]clause.Clause{}}
	db.Statement.SQL.WriteString(sqlText)
	return db
}

func TestMapKeyComparisons(t *testing.T) {
	d := &Dialector{}
	d.keyTables.Store("langs", keyString)
	rid := func(tb string, id interface{}) *sdkModels.RecordID { return &sdkModels.RecordID{Table: tb, ID: id} }
	cases := []struct {
		name  string
		table string
		sql   string
		vars  []interface{}
		want  []interface{}
	}{
		{"eq", "users", "SELECT * FROM `users` WHERE `users`.`id` = $p1", []interface{}{uint(5)}, []interface{}{rid("users", int64(5))}},
		{"unqualified", "users", "SELECT * FROM `users` WHERE id = $p1 AND age > $p2", []interface{}{7, 3}, []interface{}{rid("users", int64(7)), 3}},
		{"range", "users", "SELECT * FROM `users` WHERE id > $p1 AND id <= $p2", []interface{}{int64(1), int64(9)}, []interface{}{rid("users", int64(1)), rid("users", int64(9))}},
		{"in list", "users", "SELECT * FROM `users` WHERE `users`.`id` IN ($p1,$p2)", []interface{}{1, 2}, []interface{}{rid("users", int64(1)), rid("users", int64(2))}},
		{"not in", "users", "SELECT * FROM `users` WHERE `id` NOT IN ($p1)", []interface{}{3}, []interface{}{rid("users", int64(3))}},
		{"foreign key untouched", "pets", "SELECT * FROM `pets` WHERE `pets`.`user_id` = $p1 AND `owner_id` IN ($p2)", []interface{}{1, 2}, []interface{}{1, 2}},
		{"subquery table", "pets", "UPDATE `pets` SET `x`=$p1 WHERE (`user_id`) IN (SELECT `id` FROM `users` WHERE id = $p2)", []interface{}{1, 2}, []interface{}{1, rid("users", int64(2))}},
		{"qualified other table", "pets", "SELECT * FROM `pets` WHERE `users`.`id` = $p1", []interface{}{4}, []interface{}{rid("users", int64(4))}},
		{"string key table", "langs", "SELECT * FROM `langs` WHERE id = $p1", []interface{}{"en"}, []interface{}{rid("langs", "en")}},
		{"string on unknown table", "users", "SELECT * FROM `users` WHERE id = $p1", []interface{}{"users:abc"}, []interface{}{"users:abc"}},
		{"valuer", "users", "SELECT * FROM `users` WHERE id IN ($p1)", []interface{}{sql.NullInt64{Int64: 8, Valid: true}}, []interface{}{rid("users", int64(8))}},
		{"raw table from FROM", "", "SELECT * FROM users WHERE id = $p1", []interface{}{2}, []interface{}{rid("users", int64(2))}},
		{"record id kept", "users", "SELECT * FROM `users` WHERE id = $p1", []interface{}{rid("users", "x")}, []interface{}{rid("users", "x")}},
	}
	for _, c := range cases {
		db := testDB(d, c.table, c.sql, c.vars...)
		mapKeyComparisons(db)
		if !reflect.DeepEqual(db.Statement.Vars, c.want) {
			t.Errorf("%s: vars = %#v, want %#v", c.name, db.Statement.Vars, c.want)
		}
	}
}

func TestUnwrapRecordKeys(t *testing.T) {
	d := &Dialector{}
	d.keyTables.Store("users", keyInteger)
	d.keyTables.Store("langs", keyString)
	d.keyTables.Store("docs", keyRecord)
	res := []interface{}{
		map[string]interface{}{"id": sdkModels.RecordID{Table: "users", ID: uint64(5)}, "user_id": int64(3),
			"lang": map[string]interface{}{"id": &sdkModels.RecordID{Table: "langs", ID: "en"}}},
		map[string]interface{}{"id": sdkModels.RecordID{Table: "docs", ID: "abc"}},
	}
	d.unwrapRecordKeys(res, keyUnknown)
	row := res[0].(map[string]interface{})
	if row["id"] != int64(5) || row["user_id"] != int64(3) {
		t.Errorf("row = %#v", row)
	}
	if got := row["lang"].(map[string]interface{})["id"]; got != "en" {
		t.Errorf("nested id = %#v", got)
	}
	if _, ok := res[1].(map[string]interface{})["id"].(sdkModels.RecordID); !ok {
		t.Errorf("RecordID table id changed: %#v", res[1])
	}
	// An unknown table follows the destination's id type.
	other := []interface{}{map[string]interface{}{"id": sdkModels.RecordID{Table: "things", ID: int64(9)}}}
	d.unwrapRecordKeys(other, keyInteger)
	if other[0].(map[string]interface{})["id"] != int64(9) {
		t.Errorf("dest kind not applied: %#v", other)
	}
}

func TestRewriteIDAggregates(t *testing.T) {
	cases := map[string]string{
		"SELECT max(id) FROM `users`":         "SELECT max(record::id(id)) FROM `users`",
		"SELECT MIN(`users`.`id`) FROM users": "SELECT MIN(record::id(id)) FROM users",
		"SELECT max(user_id) FROM pets":       "SELECT max(user_id) FROM pets",
		"SELECT count(id) FROM pets":          "SELECT count(id) FROM pets",
	}
	for in, want := range cases {
		if got := rewriteIDAggregates(in); got != want {
			t.Errorf("rewriteIDAggregates(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRewriteJoinTable(t *testing.T) {
	d := &Dialector{}
	d.keyTables.Store("tags", keyInteger)
	cases := []struct{ in, want string }{
		{
			"SELECT count(*) FROM `languages` JOIN `user_speaks` ON `user_speaks`.`language_code` = `languages`.`code` AND `user_speaks`.`user_id` = $p1",
			"SELECT count(*) FROM `languages` WHERE `languages`.`code` IN (SELECT VALUE `language_code` FROM `user_speaks` WHERE `user_id` = $p1)",
		},
		{
			"SELECT * FROM `tags` JOIN `blog_tags` ON `blog_tags`.`tag_id` = `tags`.`id` AND `blog_tags`.`blog_id` IN [$p1, $p2] WHERE `tags`.`deleted_at` IS NULL ORDER BY `tags`.`id`",
			"SELECT * FROM `tags` WHERE `tags`.`id` IN (SELECT VALUE type::record('tags', `tag_id`) FROM `blog_tags` WHERE `blog_id` IN [$p1, $p2]) AND (`tags`.`deleted_at` IS NULL) ORDER BY `tags`.`id`",
		},
		{"SELECT * FROM `a` JOIN `b` ON `b`.`x` = $p1", "SELECT * FROM `a` JOIN `b` ON `b`.`x` = $p1"}, // no link: left alone
	}
	for _, c := range cases {
		if got := rewriteJoinTable(c.in, d); got != c.want {
			t.Errorf("rewriteJoinTable(%q)\n got  %q\n want %q", c.in, got, c.want)
		}
	}
	d.RegisterEdgeTable("wishes")
	edge := "SELECT * FROM `products` JOIN `wishes` ON `wishes`.`out` = `products`.`id` AND `wishes`.`in` = $p1"
	if got := rewriteJoinTable(edge, d); got != edge {
		t.Errorf("edge join rewritten: %q", got)
	}
}

func TestUnwrapSubqueryKeys(t *testing.T) {
	d := &Dialector{}
	d.keyTables.Store("users", keyInteger)
	d.keyTables.Store("companies", keyInteger)
	in := "UPDATE `pets` SET `user_id`=$p1 WHERE (`user_id`) IN (SELECT VALUE `id` FROM `users` WHERE id = $p2)"
	want := "UPDATE `pets` SET `user_id`=$p1 WHERE (`user_id`) IN (SELECT VALUE record::id(id) FROM `users` WHERE id = $p2)"
	if got := unwrapSubqueryKeys(in, d, "pets"); got != want {
		t.Errorf("fk IN (SELECT id):\n got  %q\n want %q", got, want)
	}
	in = "UPDATE `companies` SET `name`=$p1 WHERE (`id`) IN (SELECT VALUE `company_id` FROM `users` WHERE id = $p2)"
	want = "UPDATE `companies` SET `name`=$p1 WHERE (`id`) IN (SELECT VALUE type::record('companies', `company_id`) FROM `users` WHERE id = $p2)"
	if got := unwrapSubqueryKeys(in, d, "companies"); got != want {
		t.Errorf("id IN (SELECT fk):\n got  %q\n want %q", got, want)
	}
	same := "SELECT * FROM `users` WHERE `id` IN (SELECT VALUE `id` FROM `users`)"
	if got := unwrapSubqueryKeys(same, d, "users"); got != same {
		t.Errorf("id IN (SELECT id) changed: %q", got)
	}
}

func TestCoerceConditionValues(t *testing.T) {
	type toy struct {
		ID        uint
		OwnerID   string
		OwnerType string
		Count     int
	}
	db := testDB(&Dialector{}, "toys", "")
	db.Statement.Schema = parseSchema(t, &toy{})
	db.Statement.AddClause(clause.Where{Exprs: []clause.Expression{
		clause.Eq{Column: clause.Column{Table: clause.CurrentTable, Name: "owner_type"}, Value: "users"},
		clause.And(clause.IN{Column: clause.Column{Name: "owner_id"}, Values: []interface{}{uint(1), 2}}, clause.Eq{Column: "count", Value: 4}),
		clause.Eq{Column: "count", Value: 3},
		clause.IN{Column: []clause.Column{{Name: "id"}, {Name: "owner_type"}}, Values: []interface{}{[]interface{}{1, "a"}, []interface{}{2, "b"}}},
	}})
	coerceConditionValues(db.Statement)
	exprs := db.Statement.Clauses["WHERE"].Expression.(clause.Where).Exprs
	in := exprs[1].(clause.AndConditions).Exprs[0].(clause.IN)
	if !reflect.DeepEqual(in.Values, []interface{}{"1", "2"}) {
		t.Errorf("owner_id IN values = %#v", in.Values)
	}
	if exprs[2].(clause.Eq).Value != 3 {
		t.Errorf("int field value changed: %#v", exprs[2])
	}
	or, ok := exprs[3].(clause.OrConditions)
	if !ok || len(or.Exprs) != 2 {
		t.Fatalf("composite IN not expanded: %#v", exprs[3])
	}
	if got := expandMultiColumnIN([]clause.Column{{Name: "a"}, {Name: "b"}}, nil); !reflect.DeepEqual(got, clause.Expr{SQL: "false"}) {
		t.Errorf("empty composite IN = %#v", got)
	}
}

func TestTableAt(t *testing.T) {
	sqlText := "SELECT * FROM `users` WHERE x IN (SELECT a FROM `pets` WHERE id = $p1) AND id = $p2"
	if got := tableAt(sqlText, len("SELECT * FROM `users` WHERE x IN (SELECT a FROM `pets` WHERE "), "fb"); got != "pets" {
		t.Errorf("inside subquery = %q", got)
	}
	if got := tableAt(sqlText, len(sqlText)-len("id = $p2"), "fb"); got != "users" {
		t.Errorf("after subquery = %q", got)
	}
	if got := tableAt("UPDATE $p1 SET a = 1 WHERE id = $p2", 27, "fb"); got != "fb" {
		t.Errorf("no FROM = %q", got)
	}
}

func TestScanIntoField(t *testing.T) {
	var n sql.NullInt64
	if !scanIntoField(reflect.ValueOf(&n).Elem(), float64(4)) || n.Int64 != 4 || !n.Valid {
		t.Errorf("NullInt64 = %+v", n)
	}
	var tm sql.NullTime
	if !scanIntoField(reflect.ValueOf(&tm).Elem(), "2026-01-02T03:04:05Z") || !tm.Valid || tm.Time.Year() != 2026 {
		t.Errorf("NullTime = %+v", tm)
	}
	var plain time.Time
	if scanIntoField(reflect.ValueOf(&plain).Elem(), "2026-01-02T03:04:05Z") {
		t.Errorf("time.Time is not a scanner")
	}
}
