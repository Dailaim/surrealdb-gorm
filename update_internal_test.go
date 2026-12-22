package surrealdb

import (
	"context"
	"reflect"
	"sync"
	"testing"

	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"

	"github.com/dailaim/surrealdb-gorm/v2/models"
	"github.com/dailaim/surrealdb-gorm/v2/types"
)

func parseSchema(t *testing.T, v interface{}) *schema.Schema {
	t.Helper()
	s, err := schema.Parse(v, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		t.Fatalf("parse schema: %v", err)
	}
	return s
}

type pkCountry struct {
	ID   int
	Name string
}

type pkAddress struct {
	ID        int
	CountryID int
	Country   pkCountry
}

type pkPet struct {
	ID      int
	OwnerID int
	Toy     *pkToy
	ToyID   int
}

type pkToy struct {
	ID   int
	Name string
}

type pkOwner struct {
	ID        int
	Pets      []pkPet `gorm:"foreignKey:OwnerID"`
	AddressID int
	Address   pkAddress
	Postal    pkAddress `gorm:"embedded;embeddedPrefix:postal_"`
}

func TestExpandPreloadNamesAssociations(t *testing.T) {
	s := parseSchema(t, &pkOwner{})

	got := expandPreloadNames(s, map[string][]interface{}{clause.Associations: nil})
	want := []string{"Address", "Pets", "Postal.Country"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Preload(clause.Associations) = %v, want %v", got, want)
	}

	got = expandPreloadNames(s, map[string][]interface{}{"Pets." + clause.Associations: nil, "Address": nil})
	want = []string{"Address", "Pets.Toy"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("nested associations = %v, want %v", got, want)
	}

	got = expandPreloadNames(s, map[string][]interface{}{"Pets.Toy": nil})
	if want := []string{"Pets.Toy"}; !reflect.DeepEqual(got, want) {
		t.Errorf("plain nested preload = %v, want %v", got, want)
	}
}

type pkLang struct {
	Code string `gorm:"primaryKey"`
	Name string
}

type pkPair struct {
	Owner string `gorm:"primaryKey"`
	Slot  uint   `gorm:"primaryKey"`
}

type pkCustomID uint

type pkCustom struct {
	ID   pkCustomID
	Name string
}

type pkNode struct {
	models.BaseModel
	Name string
}

func TestPrimaryKeyRecordIDMapping(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		value interface{}
		want  *sdkModels.RecordID
	}{
		{"string key", &pkLang{Code: "en"}, &sdkModels.RecordID{Table: "pk_langs", ID: "en"}},
		{"zero string key", &pkLang{}, nil},
		{"composite key", &pkPair{Owner: "a", Slot: 2}, &sdkModels.RecordID{Table: "pk_pairs", ID: []any{"a", int64(2)}}},
		{"composite with a zero part", &pkPair{Owner: "a"}, nil},
		{"custom uint id", &pkCustom{ID: 7}, &sdkModels.RecordID{Table: "pk_customs", ID: int64(7)}},
		{"zero uint id", &pkCustom{}, nil},
		{"record id", &pkNode{BaseModel: models.BaseModel{ID: types.NewRecordID("pk_nodes", "x")}}, &sdkModels.RecordID{Table: "pk_nodes", ID: "x"}},
		{"nil record id", &pkNode{}, nil},
	}
	for _, c := range cases {
		s := parseSchema(t, c.value)
		got := primaryKeyRecordID(ctx, s, "", reflect.ValueOf(c.value))
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %#v, want %#v", c.name, got, c.want)
		}
	}
}

func TestRecordKeyValue(t *testing.T) {
	cases := []struct {
		in   interface{}
		want interface{}
	}{
		{"abc", "abc"},
		{int8(-3), int64(-3)},
		{uint64(9), int64(9)},
		{uint64(1 << 63), "9223372036854775808"},
		{[]byte("raw"), "raw"},
		{float64(4), int64(4)},
	}
	for _, c := range cases {
		if got := recordKeyValue(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("recordKeyValue(%#v) = %#v, want %#v", c.in, got, c.want)
		}
	}
}

func TestConflictAssignments(t *testing.T) {
	s := parseSchema(t, &pkLang{})
	params := map[string]interface{}{}

	set, err := conflictAssignments(s, clause.OnConflict{UpdateAll: true}, params)
	if err != nil || !reflect.DeepEqual(set, []string{"`name` = $input.`name`"}) {
		t.Errorf("UpdateAll = %v, %v", set, err)
	}

	set, err = conflictAssignments(s, clause.OnConflict{DoUpdates: clause.AssignmentColumns([]string{"name"})}, params)
	if err != nil || !reflect.DeepEqual(set, []string{"`name` = $input.`name`"}) {
		t.Errorf("AssignmentColumns = %v, %v", set, err)
	}

	set, err = conflictAssignments(s, clause.OnConflict{DoUpdates: clause.Assignments(map[string]interface{}{"name": "x"})}, params)
	if err != nil || !reflect.DeepEqual(set, []string{"`name` = $u1"}) || params["u1"] != "x" {
		t.Errorf("Assignments = %v, %v, params %v", set, err, params)
	}
}

func TestRowSQLToSurrealQL(t *testing.T) {
	cases := []struct{ in, want string }{
		{
			"SELECT `name` FROM `users` WHERE `users`.`age` <> $p1 AND `users`.`deleted_at` IS NULL ORDER BY `users`.`name` LIMIT $p2 OFFSET $p3",
			"SELECT `name` FROM `users` WHERE `age` != $p1 AND (`deleted_at` IS NULL OR `deleted_at` IS NONE) ORDER BY `name` LIMIT $p2 START $p3",
		},
		{"SELECT count(*) FROM `users` WHERE `age` > $p1", "SELECT count() FROM `users` WHERE `age` > $p1 GROUP ALL"},
		{"SELECT count(1) FROM `users` ORDER BY `age` LIMIT 1", "SELECT count() FROM `users` GROUP ALL ORDER BY `age` LIMIT 1"},
		{"SELECT `age`, count(*) FROM `users` GROUP BY `age`", "SELECT `age`, count() FROM `users` GROUP BY `age`"},
	}
	for _, c := range cases {
		if got := rowSQLToSurrealQL(c.in, "users"); got != c.want {
			t.Errorf("rowSQLToSurrealQL(%q)\n got  %q\n want %q", c.in, got, c.want)
		}
	}
}
