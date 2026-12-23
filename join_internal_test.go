package surrealdb

import (
	"errors"
	"strings"
	"testing"
)

func TestParseRawJoins(t *testing.T) {
	js, err := parseRawJoins("inner join pets on pets.user_id = users.id AND pets.name = $p1 LEFT OUTER JOIN `accounts` AS a ON a.user_id = users.id")
	if err != nil || len(js) != 2 {
		t.Fatalf("parse = %+v, %v", js, err)
	}
	if js[0].alias != "pets" || js[0].left || js[0].on != "pets.user_id = users.id AND pets.name = $p1" {
		t.Errorf("join 0 = %+v", js[0])
	}
	if js[1].alias != "a" || js[1].table != "accounts" || !js[1].left || js[1].on != "a.user_id = users.id" {
		t.Errorf("join 1 = %+v", js[1])
	}
	sub, err := parseRawJoins("LEFT JOIN (SELECT seller FROM invoices GROUP BY seller) AS iv ON iv.seller = users.id")
	if err != nil || sub[0].src != "(SELECT seller FROM invoices GROUP BY seller)" || sub[0].alias != "iv" {
		t.Errorf("subquery join = %+v, %v", sub, err)
	}
	for _, bad := range []string{
		"RIGHT JOIN pets ON pets.user_id = users.id",
		"FULL OUTER JOIN pets ON pets.user_id = users.id",
		"CROSS JOIN pets",
		"JOIN pets USING (user_id)",
		"pets ON x = y",
	} {
		if _, err := parseRawJoins(bad); !errors.Is(err, errJoin) {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

func TestRawJoinTranslate(t *testing.T) {
	d := &Dialector{}
	d.keyTables.Store("users", keyInteger)
	d.keyTables.Store("pets", keyInteger)
	base := map[string]bool{"users": true}

	js, _ := parseRawJoins("JOIN pets ON pets.user_id = users.id AND pets.name = $p1 JOIN toys ON toys.id = pets.toy_id")
	if err := js[0].translate(d, "users", base, nil, nil); err != nil {
		t.Fatal(err)
	}
	if want := "`user_id` = record::id($sg_r.`id`) AND `name` = $p1"; js[0].on != want {
		t.Errorf("on = %s, want %s", js[0].on, want)
	}
	d.keyTables.Store("toys", keyInteger)
	if err := js[1].translate(d, "users", base, js[:1], nil); err != nil {
		t.Fatal(err)
	}
	if want := "`id` = type::record('toys', $sg_r.`pets`.`toy_id`)"; js[1].on != want {
		t.Errorf("on = %s, want %s", js[1].on, want)
	}

	// A plain-key id of an earlier (left) join may be NONE.
	js, _ = parseRawJoins("LEFT JOIN pets ON pets.user_id = users.id LEFT JOIN toys ON toys.pet_id = pets.id")
	_ = js[0].translate(d, "users", base, nil, nil)
	if err := js[1].translate(d, "users", base, js[:1], nil); err != nil {
		t.Fatal(err)
	}
	if want := "($sg_r.`pets`.`id` != NONE AND `pet_id` = record::id($sg_r.`pets`.`id`))"; js[1].on != want {
		t.Errorf("on = %s, want %s", js[1].on, want)
	}

	js, _ = parseRawJoins("JOIN pets ON pets.user_id = owners.id")
	if err := js[0].translate(d, "users", base, nil, nil); !errors.Is(err, errJoin) || !strings.Contains(err.Error(), "owners") {
		t.Errorf("unknown table: %v", err)
	}
}

func TestJoinQualifiers(t *testing.T) {
	paths := map[string]string{"Company": "`Company`", "Manager__Company": "`Manager`.`Company`", "t": "`Pet`"}
	got := rewriteJoinQualifiers("`Manager__Company`.`name` = $p1 AND t.name = 'Company.x' AND users.id = Company.id", paths)
	want := "`Manager`.`Company`.`name` = $p1 AND `Pet`.`name` = 'Company.x' AND users.id = `Company`.`id`"
	if got != want {
		t.Errorf("rewrite = %s\nwant      %s", got, want)
	}
	if !referencesAlias("(`pets`.`name` = $p1)", map[string]bool{"pets": true}) || referencesAlias("`users`.`name` = 'pets.x'", map[string]bool{"pets": true}) {
		t.Error("referencesAlias")
	}
	if got := stripQualifier("`NamedPet`.`name` = $p1 AND NamedPet.age > 2 AND x.NamedPet.y = 1", "NamedPet"); got != "`name` = $p1 AND age > 2 AND x.NamedPet.y = 1" {
		t.Errorf("stripQualifier = %s", got)
	}
}

func TestJoinProjectionSegments(t *testing.T) {
	plan := &joinPlan{dropKeys: map[string]bool{"pets": true}, raws: []*rawJoin{{alias: "pets", table: "pets"}}}
	kinds := func(q string) keyKind {
		if q == "pets" || q == "users" || q == "" {
			return keyInteger
		}
		return keyUnknown
	}
	segs, sqls, err := projectionSegments("users.*, `pets`.`id` AS pet_id, pets.name, count(x) AS c", map[string]bool{"users": true}, plan, nil, kinds, false)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"$this", "{`pet_id`: (IF `pets`.`id` != NONE { record::id(`pets`.`id`) })}", "{`name`: pets.name}", "{`c`: count(x)}"}
	if len(segs) != 4 || !segs[0].base || strings.Join(sqls, " | ") != strings.Join(want, " | ") {
		t.Errorf("segments = %v / %q", segs, sqls)
	}
	if _, _, err := projectionSegments("count(x)", nil, plan, nil, kinds, false); !errors.Is(err, errJoin) {
		t.Errorf("unaliased expression: %v", err)
	}
	_, sqls, _ = projectionSegments("users.name, pets.name AS pet", map[string]bool{"users": true}, plan, nil, kinds, true)
	if strings.Join(sqls, ", ") != "users.name AS `name`, pets.name AS `pet`" {
		t.Errorf("grouped = %q", sqls)
	}
}
