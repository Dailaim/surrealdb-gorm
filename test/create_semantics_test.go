package surrealdb_test

import (
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/dailaim/surrealdb-gorm/v2/models"
	"github.com/dailaim/surrealdb-gorm/v2/types"
)

// Regression tests for the create path (GORM conformance causes SERIALIZER,
// EMBED, MAP, VALUER, TIME, DEFAULT and the create-side ERRSEM items).

type csPrefs struct {
	Theme string   `json:"theme"`
	Tags  []string `json:"tags"`
}

type csSerialized struct {
	models.BaseModel
	Name  string
	Prefs csPrefs  `gorm:"serializer:json"`
	Roles []string `gorm:"serializer:json"`
}

func TestCreateSerializerJSONRoundTrip(t *testing.T) {
	db := setupDB(t)
	if err := csReset(db, &csSerialized{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	in := csSerialized{Name: "ser", Prefs: csPrefs{Theme: "dark", Tags: []string{"a", "b"}}, Roles: []string{"admin"}}
	if err := db.Create(&in).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if in.ID == nil {
		t.Fatal("id not written back")
	}
	var out csSerialized
	if err := db.First(&out, "name = ?", "ser").Error; err != nil {
		t.Fatalf("first: %v", err)
	}
	if out.Prefs.Theme != "dark" || len(out.Prefs.Tags) != 2 || len(out.Roles) != 1 || out.Roles[0] != "admin" {
		t.Fatalf("serialized fields did not round-trip: %+v", out)
	}
}

type csAuthor struct {
	AuthorName  string
	AuthorEmail string
}

type csPost struct {
	models.BaseModel
	Title   string
	Author  csAuthor  `gorm:"embedded;embeddedPrefix:author_"`
	Editor  *csAuthor `gorm:"embedded;embeddedPrefix:editor_"`
	CsStats `gorm:"embedded"`
}

type CsStats struct {
	Views int
}

func TestCreateEmbeddedStructs(t *testing.T) {
	db := setupDB(t)
	if err := csReset(db, &csPost{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	in := csPost{
		Title:   "embedded",
		Author:  csAuthor{AuthorName: "ann", AuthorEmail: "ann@x"},
		Editor:  &csAuthor{AuthorName: "ed"},
		CsStats: CsStats{Views: 7},
	}
	if err := db.Create(&in).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if in.ID == nil {
		t.Fatal("id not written back")
	}
	var raw []map[string]interface{}
	if err := db.Table("cs_posts").Where("title = ?", "embedded").Find(&raw).Error; err != nil || len(raw) != 1 {
		t.Fatalf("find raw: %v (%d rows)", err, len(raw))
	}
	if raw[0]["author_author_name"] != "ann" || raw[0]["editor_author_name"] != "ed" {
		t.Fatalf("embedded prefixed columns missing: %v", raw[0])
	}
	var out csPost
	if err := db.First(&out, "title = ?", "embedded").Error; err != nil {
		t.Fatalf("first: %v", err)
	}
	if out.Author.AuthorEmail != "ann@x" || out.Editor == nil || out.Editor.AuthorName != "ed" || out.Views != 7 {
		t.Fatalf("embedded fields did not round-trip: %+v editor=%+v", out, out.Editor)
	}

	// A nil pointer-embedded struct is just left unset.
	if err := db.Create(&csPost{Title: "no-editor"}).Error; err != nil {
		t.Fatalf("create without pointer-embedded struct: %v", err)
	}
}

type csAccount struct {
	models.BaseModel
	Name    string
	Balance int
	Active  bool
	Note    string
	Level   int `gorm:"default:3"`
}

func TestCreateFromMapAndSliceOfMaps(t *testing.T) {
	db := setupDB(t)
	if err := csReset(db, &csAccount{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := db.Model(&csAccount{}).Create(map[string]interface{}{"Name": "map1", "Balance": 5}).Error; err != nil {
		t.Fatalf("create from map (field names): %v", err)
	}
	rows := []map[string]interface{}{{"name": "map2", "balance": 6}, {"Name": "map3", "Balance": 7}}
	if err := db.Model(&csAccount{}).Create(&rows).Error; err != nil {
		t.Fatalf("create from []map: %v", err)
	}
	if err := db.Table("cs_accounts").Create(map[string]interface{}{"name": "map4", "balance": 8, "level": 1}).Error; err != nil {
		t.Fatalf("create from map with Table: %v", err)
	}
	for name, want := range map[string]int{"map1": 5, "map2": 6, "map3": 7, "map4": 8} {
		var a csAccount
		if err := db.First(&a, "name = ?", name).Error; err != nil || a.Balance != want {
			t.Errorf("%s: err=%v balance=%d, want %d", name, err, a.Balance, want)
		}
	}
}

type csNullable struct {
	models.BaseModel
	Name  string
	Nick  sql.NullString
	Score sql.NullInt64
	Seen  sql.NullTime
}

func TestCreateSQLNullValuers(t *testing.T) {
	db := setupDB(t)
	if err := csReset(db, &csNullable{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	seen := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	valid := csNullable{
		Name:  "valid",
		Nick:  sql.NullString{String: "nick", Valid: true},
		Score: sql.NullInt64{Int64: 18, Valid: true},
		Seen:  sql.NullTime{Time: seen, Valid: true},
	}
	if err := db.Create(&valid).Error; err != nil {
		t.Fatalf("create valid: %v", err)
	}
	if err := db.Create(&csNullable{Name: "invalid"}).Error; err != nil {
		t.Fatalf("create invalid (NULL) values: %v", err)
	}
	var raw []map[string]interface{}
	if err := db.Table("cs_nullables").Where("name = ?", "valid").Find(&raw).Error; err != nil || len(raw) != 1 {
		t.Fatalf("find raw: %v", err)
	}
	// Valid values are stored as their driver.Value (not as {String, Valid}).
	if raw[0]["nick"] != "nick" || fmt.Sprint(raw[0]["score"]) != "18" {
		t.Fatalf("sql.Null* stored as nick=%#v score=%#v", raw[0]["nick"], raw[0]["score"])
	}
	if _, isMap := raw[0]["seen"].(map[string]interface{}); isMap || raw[0]["seen"] == nil {
		t.Fatalf("sql.NullTime stored as %#v, want a datetime", raw[0]["seen"])
	}
	var n int64
	if err := db.Model(&csNullable{}).Where("name = ? AND seen = ?", "valid", seen).Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("sql.NullTime not stored as datetime: err=%v count=%d", err, n)
	}
	// Invalid values are left unset (NONE).
	raw = nil
	if err := db.Table("cs_nullables").Where("name = ?", "invalid").Find(&raw).Error; err != nil || len(raw) != 1 {
		t.Fatalf("find raw: %v", err)
	}
	if raw[0]["nick"] != nil || raw[0]["score"] != nil || raw[0]["seen"] != nil {
		t.Fatalf("invalid sql.Null* values were stored: %v", raw[0])
	}
}

func TestCreateOmitZeroAndDefault(t *testing.T) {
	db := setupDB(t)
	if err := csReset(db, &csAccount{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// Zero values are written (not left as NONE).
	if err := db.Create(&csAccount{Name: "zero", Balance: 0}).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	var n int64
	if err := db.Model(&csAccount{}).Where("name = ? AND balance = ? AND active = ?", "zero", 0, false).Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("zero balance/active not stored: err=%v count=%d", err, n)
	}
	// default: tag is applied to a zero field and written back.
	acc := csAccount{Name: "dflt"}
	if err := db.Create(&acc).Error; err != nil {
		t.Fatalf("create default: %v", err)
	}
	if acc.Level != 3 {
		t.Fatalf("default not written back, Level=%d", acc.Level)
	}
	var got csAccount
	if err := db.First(&got, "name = ?", "dflt").Error; err != nil || got.Level != 3 {
		t.Fatalf("default not stored: err=%v level=%d", err, got.Level)
	}
	// Omit leaves the field out.
	if err := db.Omit("Note").Create(&csAccount{Name: "omit", Note: "secret", Balance: 1}).Error; err != nil {
		t.Fatalf("create omit: %v", err)
	}
	var raw []map[string]interface{}
	if err := db.Table("cs_accounts").Where("name = ?", "omit").Find(&raw).Error; err != nil || len(raw) != 1 {
		t.Fatalf("find raw: %v", err)
	}
	if v, ok := raw[0]["note"]; ok && v != nil {
		t.Fatalf("omitted field was written: note=%v", v)
	}
}

func TestCreateWithPresetRecordID(t *testing.T) {
	db := setupDB(t)
	if err := csReset(db, &csAccount{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	id := types.NewRecordID("cs_accounts", "john-doe")
	acc := csAccount{Name: "preset", Balance: 2}
	acc.ID = id
	if err := db.Create(&acc).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	var got csAccount
	if err := db.First(&got, "name = ?", "preset").Error; err != nil {
		t.Fatalf("record with preset id not stored: %v", err)
	}
	if got.ID == nil || got.ID.String() != id.String() {
		t.Fatalf("stored id = %v, want %v", got.ID, id)
	}
	// A second plain create of the same id is a duplicate.
	dup := csAccount{Name: "dup"}
	dup.ID = id
	if err := db.Create(&dup).Error; err == nil {
		t.Fatal("expected an error creating a duplicate record id")
	}
	// ON CONFLICT DO NOTHING ignores it; UpdateAll upserts.
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&dup).Error; err != nil {
		t.Fatalf("on conflict do nothing: %v", err)
	}
	up := csAccount{Name: "preset", Balance: 99}
	up.ID = id
	if err := db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&up).Error; err != nil {
		t.Fatalf("on conflict update all: %v", err)
	}
	if err := db.First(&got, "name = ?", "preset").Error; err != nil || got.Balance != 99 {
		t.Fatalf("upsert not applied: err=%v balance=%d", err, got.Balance)
	}
}

func TestCreateTimestamps(t *testing.T) {
	db := setupDB(t)
	if err := csReset(db, &csAccount{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	fixed := time.Date(2016, 1, 1, 0, 0, 0, 0, time.UTC)

	explicit := csAccount{Name: "ts-explicit"}
	explicit.CreatedAt = fixed
	if err := db.Create(&explicit).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	var got csAccount
	if err := db.First(&got, "name = ?", "ts-explicit").Error; err != nil || !got.CreatedAt.Equal(fixed) {
		t.Fatalf("explicit CreatedAt not kept: err=%v got=%v", err, got.CreatedAt)
	}

	nowDB := db.Session(&gorm.Session{NowFunc: func() time.Time { return fixed }})
	nf := csAccount{Name: "ts-nowfunc"}
	if err := nowDB.Create(&nf).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if !nf.CreatedAt.Equal(fixed) || !nf.UpdatedAt.Equal(fixed) {
		t.Fatalf("NowFunc not used: %v / %v", nf.CreatedAt, nf.UpdatedAt)
	}
	got = csAccount{}
	if err := db.First(&got, "name = ?", "ts-nowfunc").Error; err != nil || !got.CreatedAt.Equal(fixed) || !got.UpdatedAt.Equal(fixed) {
		t.Fatalf("NowFunc timestamps not stored: err=%v %v / %v", err, got.CreatedAt, got.UpdatedAt)
	}
}

func TestCreateEmptyAndInvalidSlices(t *testing.T) {
	db := setupDB(t)
	if err := csReset(db, &csAccount{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := db.Create(&[]csAccount{}).Error; !errors.Is(err, gorm.ErrEmptySlice) {
		t.Fatalf("empty slice: got %v, want ErrEmptySlice", err)
	}
	empty := []map[string]interface{}{}
	if err := db.Model(&csAccount{}).Create(&empty).Error; !errors.Is(err, gorm.ErrEmptySlice) {
		t.Fatalf("empty []map: got %v, want ErrEmptySlice", err)
	}
	withNil := []*csAccount{{Name: "ok"}, nil}
	if err := db.Create(&withNil).Error; !errors.Is(err, gorm.ErrInvalidData) {
		t.Fatalf("slice with nil: got %v, want ErrInvalidData", err)
	}
}

// csReset drops the model's table (tests run against a shared database) and
// migrates it again.
func csReset(db *gorm.DB, model interface{}) error {
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(model); err != nil {
		return err
	}
	if err := db.Exec("REMOVE TABLE IF EXISTS `" + stmt.Schema.Table + "`").Error; err != nil {
		return err
	}
	return db.AutoMigrate(model)
}
