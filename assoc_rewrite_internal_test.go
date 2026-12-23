package surrealdb

import (
	"reflect"
	"testing"

	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
)

func TestRewriteExists(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{
			"no exists",
			"SELECT * FROM `users` WHERE `name` = $p1",
			"SELECT * FROM `users` WHERE `name` = $p1",
		},
		{
			"if not exists is not a subquery",
			"DEFINE TABLE IF NOT EXISTS `users`",
			"DEFINE TABLE IF NOT EXISTS `users`",
		},
		{
			"nested many2many update (GORM generics OpUpdate)",
			"UPDATE `languages` SET `name`=$p1 WHERE `code` = $p2 AND EXISTS (SELECT 1 FROM `user_speaks` WHERE `user_speaks`.`language_code` = `languages`.`code` AND EXISTS (SELECT 1 FROM `users` WHERE `users`.`id` = `user_speaks`.`user_id`))",
			"UPDATE `languages` SET `name`=$p1 WHERE `code` = $p2 AND (`languages`.`code` IN (SELECT VALUE `language_code` FROM `user_speaks` WHERE (`user_id` IN (SELECT VALUE `id` FROM `users`))))",
		},
		{
			"join-table delete with filter on the related table",
			"DELETE FROM `user_speaks` WHERE EXISTS (SELECT 1 FROM `languages` WHERE `languages`.`code` = `user_speaks`.`language_code` AND name = $p1)",
			"DELETE FROM `user_speaks` WHERE (`user_speaks`.`language_code` IN (SELECT VALUE `code` FROM `languages` WHERE name = $p1))",
		},
		{
			"NOT EXISTS keeps the NOT",
			"SELECT * FROM a WHERE NOT EXISTS (SELECT 1 FROM b WHERE b.a_id = a.id)",
			"SELECT * FROM a WHERE NOT (a.id IN (SELECT VALUE a_id FROM b))",
		},
		{
			"two correlations fall back to $parent",
			"SELECT * FROM a WHERE EXISTS (SELECT 1 FROM b WHERE b.x = a.x AND b.y > a.y)",
			"SELECT * FROM a WHERE (array::len((SELECT VALUE 1 FROM b WHERE x = $parent.x AND y > $parent.y LIMIT 1)) > 0)",
		},
		{
			"uncorrelated",
			"SELECT * FROM a WHERE EXISTS (SELECT * FROM b WHERE b.flag = true)",
			"SELECT * FROM a WHERE (array::len((SELECT VALUE 1 FROM b WHERE flag = true LIMIT 1)) > 0)",
		},
		{
			"string literal is not a reference",
			"SELECT * FROM a WHERE EXISTS (SELECT 1 FROM b WHERE b.a_id = a.id AND b.note = 'x.y')",
			"SELECT * FROM a WHERE (a.id IN (SELECT VALUE a_id FROM b WHERE note = 'x.y'))",
		},
	}
	for _, c := range cases {
		if got := rewriteExists(c.in); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestRewriteTupleIn(t *testing.T) {
	d := &Dialector{}
	d.keyTables.Store("blogs", keyCompositeID)
	cases := []struct{ in, want string }{
		{"SELECT * FROM `t` WHERE (`a`,`b`) IN (($p1,$p2),($p3,$p4))", "SELECT * FROM `t` WHERE [`a`, `b`] IN [[$p1,$p2],[$p3,$p4]]"},
		{"DELETE `t` WHERE (`a`, `b`) NOT IN (($p1,$p2))", "DELETE `t` WHERE !([`a`, `b`] IN [[$p1,$p2]])"},
		{"SELECT * FROM `blogs` WHERE (`id`,`locale`) IN (($p1,$p2))", "SELECT * FROM `blogs` WHERE [record::id(`id`)[0], `locale`] IN [[$p1,$p2]]"},
		{"SELECT * FROM `t` WHERE `a` IN ($p1,$p2)", "SELECT * FROM `t` WHERE `a` IN ($p1,$p2)"},
	}
	for _, c := range cases {
		if got := rewriteTupleIn(c.in, d, "t"); got != c.want {
			t.Errorf("rewriteTupleIn(%s)\n got %s\nwant %s", c.in, got, c.want)
		}
	}
}

func TestCompositeIDRefs(t *testing.T) {
	d := &Dialector{}
	d.keyTables.Store("blogs", keyCompositeID)  // [id, locale]
	d.keyTables.Store("tags", keyCompositeID+1) // [locale, id]
	d.keyTables.Store("users", keyInteger)
	cases := []struct{ table, in, want string }{
		{"blogs", "SELECT * FROM `blogs` WHERE `id` = $p1 AND `locale` = $p2", "SELECT * FROM `blogs` WHERE record::id(`id`)[0] = $p1 AND `locale` = $p2"},
		{"blogs", "SELECT * FROM `blogs` WHERE `blogs`.`id` IN [$p1]", "SELECT * FROM `blogs` WHERE record::id(`blogs`.`id`)[0] IN [$p1]"},
		{"users", "SELECT * FROM `users` WHERE id = $p1", "SELECT * FROM `users` WHERE id = $p1"},
		{"x", "SELECT * FROM x WHERE tag_id IN (SELECT VALUE id FROM tags)", "SELECT * FROM x WHERE tag_id IN (SELECT VALUE record::id(id)[1] FROM tags)"},
		{"blogs", "SELECT * FROM `blogs` WHERE `blog_id` = $p1 ORDER BY `id`", "SELECT * FROM `blogs` WHERE `blog_id` = $p1 ORDER BY `id`"},
	}
	for _, c := range cases {
		if got := compositeIDRefs(c.in, d, c.table); got != c.want {
			t.Errorf("compositeIDRefs(%s)\n got %s\nwant %s", c.in, got, c.want)
		}
	}
}

func TestRewriteMultiKeyJoin(t *testing.T) {
	d := &Dialector{}
	d.keyTables.Store("tags", keyCompositeID)
	in := "SELECT count(*) FROM `tags` JOIN `blog_tags` ON `blog_tags`.`tag_id` = `tags`.`id` AND `blog_tags`.`tag_locale` = `tags`.`locale` AND [`blog_tags`.`blog_id`, `blog_tags`.`blog_locale`] IN [[$p1,$p2]] WHERE `tags`.`value` = $p3"
	want := "SELECT count(*) FROM `tags` WHERE [record::id(`tags`.`id`)[0], `tags`.`locale`] IN (SELECT VALUE [`tag_id`, `tag_locale`] FROM `blog_tags` WHERE [`blog_id`, `blog_locale`] IN [[$p1,$p2]]) AND (`tags`.`value` = $p3)"
	if got := rewriteMultiKeyJoin(in, d); got != want {
		t.Errorf("multi-key join\n got %s\nwant %s", got, want)
	}
	// One link with a plain join filter stays rewriteJoinTable's.
	single := "SELECT * FROM `langs` JOIN `user_langs` ON `user_langs`.`lang_code` = `langs`.`code` AND `user_langs`.`user_id` = $p1"
	if got := rewriteMultiKeyJoin(single, d); got != single {
		t.Errorf("single link rewritten: %s", got)
	}
}

func TestCompositeKeyRecordIDs(t *testing.T) {
	type blog struct {
		ID     uint   `gorm:"primaryKey"`
		Locale string `gorm:"primaryKey"`
	}
	s := parseSchema(t, &blog{})
	if got := compositeRecordKey(s, "id"); got != "[$sg_free[$sg_slot[$i]], $r.`locale`]" {
		t.Errorf("compositeRecordKey = %s", got)
	}
	d := &Dialector{}
	d.noteSchema(s, "blogs")
	rows := []interface{}{map[string]interface{}{"id": sdkModels.RecordID{Table: "blogs", ID: []interface{}{uint64(3), "ZH"}}}}
	got := d.unwrapRecordKeys(rows, keyInteger)
	if want := []interface{}{map[string]interface{}{"id": int64(3)}}; !reflect.DeepEqual(got, want) {
		t.Errorf("unwrap composite id = %#v", got)
	}
	if rid := keyRecordID(d, "blogs", 3); rid != nil {
		t.Errorf("keyRecordID on a composite-key table = %v, want nil", rid)
	}
}
