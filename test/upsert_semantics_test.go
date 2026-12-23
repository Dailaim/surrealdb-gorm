package surrealdb_test

import (
	"database/sql"
	"testing"

	"gorm.io/gorm/clause"
)

// The keyed-create and OnConflict (upsert) paths build their rows exactly like
// a plain Create: serializer fields, driver.Valuers, embedded structs,
// `default:` tags (written back) and Omit all apply there too.

type rcUpsert struct {
	Code   string  `gorm:"primaryKey"`
	Prefs  csPrefs `gorm:"serializer:json"`
	Nick   sql.NullString
	Author csAuthor `gorm:"embedded;embeddedPrefix:author_"`
	Rank   int      `gorm:"default:7"`
	Note   string
}

func (rcUpsert) TableName() string { return "rc_upserts" }

func TestUpsertUsesCreateValueSemantics(t *testing.T) {
	db := setupDB(t)
	if err := csReset(db, &rcUpsert{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	in := rcUpsert{
		Code:   "a",
		Prefs:  csPrefs{Theme: "dark", Tags: []string{"x"}},
		Nick:   sql.NullString{String: "nick", Valid: true},
		Author: csAuthor{AuthorName: "ann"},
	}
	if err := db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&in).Error; err != nil {
		t.Fatalf("upsert (new): %v", err)
	}
	if in.Rank != 7 || in.Code != "a" {
		t.Errorf("default not written back / key changed: %+v", in)
	}
	var ids []map[string]interface{}
	if err := db.Raw("SELECT id FROM rc_upserts:⟨a⟩").Scan(&ids).Error; err != nil || len(ids) != 1 {
		t.Fatalf("record rc_upserts:⟨a⟩ not found: %v %v", ids, err)
	}
	var got rcUpsert
	if err := db.First(&got, "code = ?", "a").Error; err != nil {
		t.Fatalf("first: %v", err)
	}
	if got.Prefs.Theme != "dark" || len(got.Prefs.Tags) != 1 || got.Author.AuthorName != "ann" || got.Rank != 7 {
		t.Errorf("stored values: %+v", got)
	}

	// Upsert on the existing key: UpdateAll takes the incoming values.
	in2 := rcUpsert{Code: "a", Prefs: csPrefs{Theme: "light"}, Nick: sql.NullString{String: "n2", Valid: true}, Rank: 3}
	if err := db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&in2).Error; err != nil {
		t.Fatalf("upsert (existing): %v", err)
	}
	got = rcUpsert{}
	if err := db.First(&got, "code = ?", "a").Error; err != nil {
		t.Fatalf("first: %v", err)
	}
	if got.Prefs.Theme != "light" || got.Rank != 3 {
		t.Errorf("UpdateAll result: %+v", got)
	}
	// The Valuer is stored as its Value(), not as {String, Valid}.
	var raw []map[string]interface{}
	if err := db.Table("rc_upserts").Where("code = ?", "a").Find(&raw).Error; err != nil || len(raw) != 1 {
		t.Fatalf("find raw: %v", err)
	}
	if raw[0]["nick"] != "n2" {
		t.Errorf("sql.NullString stored as %#v", raw[0]["nick"])
	}

	// DoUpdates with a gorm.Expr argument.
	if err := db.Clauses(clause.OnConflict{DoUpdates: clause.Set{{
		Column: clause.Column{Name: "rank"}, Value: clause.Expr{SQL: "? + ?", Vars: []interface{}{6, 7}},
	}}}).Create(&rcUpsert{Code: "a"}).Error; err != nil {
		t.Fatalf("upsert with expression: %v", err)
	}
	got = rcUpsert{}
	if err := db.First(&got, "code = ?", "a").Error; err != nil || got.Rank != 13 {
		t.Errorf("DoUpdates expression: rank=%d, %v", got.Rank, err)
	}

	// A keyed slice honours Omit and writes defaults back.
	batch := []rcUpsert{{Code: "b", Note: "omitted"}, {Code: "c", Note: "omitted"}}
	if err := db.Omit("Note").Create(&batch).Error; err != nil {
		t.Fatalf("keyed slice create: %v", err)
	}
	if batch[0].Rank != 7 || batch[1].Rank != 7 || batch[0].Code != "b" || batch[1].Code != "c" {
		t.Errorf("slice write-back: %+v", batch)
	}
	var notes []string
	if err := db.Model(&rcUpsert{}).Where("code IN ?", []string{"b", "c"}).Pluck("note", &notes).Error; err != nil {
		t.Fatalf("pluck: %v", err)
	}
	for _, n := range notes {
		if n != "" {
			t.Errorf("omitted note was written: %q", n)
		}
	}
	// The keyed slice is a plain INSERT: a duplicate key fails.
	if err := db.Create(&[]rcUpsert{{Code: "c"}, {Code: "d"}}).Error; err == nil {
		t.Errorf("keyed slice with a duplicate key should fail")
	}
}
