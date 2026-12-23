package surrealdb_test

import (
	"errors"
	"sort"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/models"
	"github.com/dailaim/surrealdb-gorm/v2/types"
)

// gorm.Model (`ID uint` auto-increment) models: the record id is the integer
// (ui_users:1), allocated from the table's sequence.

type UIUser struct {
	gorm.Model
	Name      string
	Age       int
	Pets      []UIPet `gorm:"foreignKey:OwnerID"`
	Profile   *UIProfile
	CompanyID *uint
	Company   *UICompany
	Languages []UILanguage `gorm:"many2many:ui_user_languages"`
}

type UIPet struct {
	gorm.Model
	Name    string
	OwnerID uint
	Toy     *UIToy `gorm:"foreignKey:PetID"`
}

type UIToy struct {
	ID    int64 `gorm:"primaryKey;autoIncrement"`
	Name  string
	PetID uint
}

type UIProfile struct {
	ID       int64 `gorm:"primaryKey;autoIncrement"`
	Bio      string
	UIUserID uint
}

type UICompany struct {
	ID   int
	Name string
}

type UILanguage struct {
	Code string `gorm:"primaryKey"`
	Name string
}

// A RecordID parent with gorm.Model children (mixed keys).
type UIDoc struct {
	models.BaseModel
	Title string
	Notes []UINote `gorm:"foreignKey:DocID"`
}

type UINote struct {
	gorm.Model
	Text  string
	DocID *types.RecordID
}

var uiModels = []interface{}{&UIUser{}, &UIPet{}, &UIToy{}, &UIProfile{}, &UICompany{}, &UILanguage{}, &UIDoc{}, &UINote{}}

// setupUIDB drops and re-creates the gorm.Model tables (and their sequences),
// so ids start at 1. withTx keeps GORM's default transaction on.
func setupUIDB(t *testing.T, withTx bool) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(surrealdb.Open(testDSN()), &gorm.Config{
		SkipDefaultTransaction: !withTx,
		Logger:                 logger.Default.LogMode(logger.Warn),
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	m := db.Migrator()
	if err := m.DropTable(append([]interface{}{"ui_user_languages"}, uiModels...)...); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if err := db.AutoMigrate(uiModels...); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = m.DropTable(append([]interface{}{"ui_user_languages"}, uiModels...)...) })
	return db
}

func TestUintIDCreateWriteBack(t *testing.T) {
	db := setupUIDB(t, false)

	u1 := UIUser{Name: "a"}
	if err := db.Create(&u1).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	u2 := UIUser{Name: "b"}
	if err := db.Create(&u2).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if u1.ID != 1 || u2.ID != 2 {
		t.Fatalf("ids = %d, %d, want 1, 2", u1.ID, u2.ID)
	}
	if u1.CreatedAt.IsZero() {
		t.Errorf("CreatedAt not written back")
	}

	// The record id is the integer.
	var rid []string
	if err := db.Raw("SELECT VALUE <string> id FROM ui_users ORDER BY id").Scan(&rid).Error; err != nil || len(rid) != 2 || rid[0] != "ui_users:1" {
		t.Errorf("record ids = %v, %v", rid, err)
	}

	batch := []UIUser{{Name: "c"}, {Name: "d"}, {Name: "e"}}
	if err := db.Create(&batch).Error; err != nil {
		t.Fatalf("create slice: %v", err)
	}
	ptrs := []*UIUser{{Name: "f"}, {Name: "g"}}
	if err := db.Create(&ptrs).Error; err != nil {
		t.Fatalf("create pointer slice: %v", err)
	}
	inBatches := []UIUser{{Name: "h"}, {Name: "i"}, {Name: "j"}}
	if err := db.CreateInBatches(&inBatches, 2).Error; err != nil {
		t.Fatalf("CreateInBatches: %v", err)
	}
	many := []UIUser{{Name: "k"}, {Name: "l"}}
	if err := surrealdb.CreateMany(db, &many); err != nil {
		t.Fatalf("CreateMany: %v", err)
	}
	var inTx UIUser
	if err := db.Transaction(func(tx *gorm.DB) error {
		inTx = UIUser{Name: "m"}
		return tx.Create(&inTx).Error
	}); err != nil {
		t.Fatalf("create in tx: %v", err)
	}
	asMap := map[string]interface{}{"name": "n", "age": 3}
	if err := db.Model(&UIUser{}).Create(asMap).Error; err != nil {
		t.Fatalf("create map: %v", err)
	}

	seen := map[uint]string{u1.ID: u1.Name, u2.ID: u2.Name}
	all := []UIUser{}
	all = append(all, batch...)
	for _, p := range ptrs {
		all = append(all, *p)
	}
	all = append(all, inBatches...)
	all = append(all, many...)
	all = append(all, inTx)
	for _, u := range all {
		if u.ID == 0 {
			t.Errorf("%s: ID not written back", u.Name)
			continue
		}
		if prev, dup := seen[u.ID]; dup {
			t.Errorf("%s and %s share id %d", prev, u.Name, u.ID)
		}
		seen[u.ID] = u.Name
		var got UIUser
		if err := db.First(&got, u.ID).Error; err != nil || got.Name != u.Name {
			t.Errorf("First(%d) = %+v, %v; want %s", u.ID, got.Name, err, u.Name)
		}
	}
	if id, ok := asMap["id"].(int64); !ok || id == 0 {
		t.Errorf("map create: id = %#v", asMap["id"])
	}
	if n := countRows(t, db, &UIUser{}); n != 14 {
		t.Errorf("count = %d, want 14", n)
	}
}

func TestUintIDExplicitIDsAreKeptAndSkipped(t *testing.T) {
	db := setupUIDB(t, false)
	// Explicit ids 1..3 and 5 before the sequence is used.
	for _, id := range []uint{1, 2, 3, 5} {
		u := UIUser{Model: gorm.Model{ID: id}, Name: "explicit"}
		if err := db.Create(&u).Error; err != nil {
			t.Fatalf("create id %d: %v", id, err)
		}
		if u.ID != id {
			t.Fatalf("explicit id changed: %d → %d", id, u.ID)
		}
	}
	// Generated ids skip the taken ones, for single and batch creates.
	a := UIUser{Name: "gen"}
	if err := db.Create(&a).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if a.ID != 4 {
		t.Errorf("first generated id = %d, want 4", a.ID)
	}
	b := []UIUser{{Name: "gen"}, {Model: gorm.Model{ID: 7}, Name: "explicit"}, {Name: "gen"}}
	if err := db.Create(&b).Error; err != nil {
		t.Fatalf("create mixed batch: %v", err)
	}
	got := []uint{b[0].ID, b[1].ID, b[2].ID}
	if got[1] != 7 || got[0] == 0 || got[2] == 0 || got[0] == 5 || got[2] == 5 || got[0] == got[2] || got[0] == 7 || got[2] == 7 {
		t.Errorf("mixed batch ids = %v", got)
	}
	// A long run of taken ids is skipped too.
	for id := uint(10); id < 60; id++ {
		if err := db.Create(&UIUser{Model: gorm.Model{ID: id}, Name: "run"}).Error; err != nil {
			t.Fatalf("create id %d: %v", id, err)
		}
	}
	for i := 0; i < 5; i++ {
		u := UIUser{Name: "after-run"}
		if err := db.Create(&u).Error; err != nil {
			t.Fatalf("create after run: %v", err)
		}
		if u.ID >= 10 && u.ID < 60 {
			t.Errorf("generated id %d collides with the explicit run", u.ID)
		}
	}
	// A duplicate explicit id is still an error.
	if err := db.Create(&UIUser{Model: gorm.Model{ID: 1}, Name: "dup"}).Error; !errors.Is(err, surrealdb.ErrRecordExists) {
		t.Errorf("duplicate explicit id: want ErrRecordExists, got %v", err)
	}
}

func uiSeed(t *testing.T, db *gorm.DB, n int) []UIUser {
	t.Helper()
	users := make([]UIUser, n)
	for i := range users {
		users[i] = UIUser{Name: string(rune('a' + i)), Age: i + 1}
	}
	if err := db.Create(&users).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	return users
}

func TestUintIDQueries(t *testing.T) {
	db := setupUIDB(t, false)
	users := uiSeed(t, db, 12) // ids 1..12: 10, 11, 12 sort before 2 as strings

	var u UIUser
	if err := db.First(&u, 5).Error; err != nil || u.ID != 5 || u.Name != "e" {
		t.Errorf("First(&u, 5) = %d %q, %v", u.ID, u.Name, err)
	}
	u = UIUser{}
	if err := db.First(&u, "id = ?", 6).Error; err != nil || u.ID != 6 {
		t.Errorf(`First(&u, "id = ?", 6) = %d, %v`, u.ID, err)
	}
	u = UIUser{Model: gorm.Model{ID: 7}}
	if err := db.First(&u).Error; err != nil || u.Name != "g" {
		t.Errorf("First with ID set = %+v, %v", u.Name, err)
	}
	var list []UIUser
	if err := db.Find(&list, []int{1, 2, 11}).Error; err != nil || len(list) != 3 {
		t.Errorf("Find(ids) = %d rows, %v", len(list), err)
	}
	if err := db.Where("id IN ?", []uint{3, 4}).Find(&list).Error; err != nil || len(list) != 2 {
		t.Errorf("id IN ? = %d rows, %v", len(list), err)
	}
	if err := db.Where("id = ?", uint(8)).Find(&list).Error; err != nil || len(list) != 1 || list[0].Name != "h" {
		t.Errorf("id = ? = %+v, %v", list, err)
	}
	if err := db.Where(&UIUser{Model: gorm.Model{ID: 9}}).Find(&list).Error; err != nil || len(list) != 1 || list[0].ID != 9 {
		t.Errorf("struct condition = %+v, %v", list, err)
	}
	if err := db.Where(map[string]interface{}{"id": 10}).Find(&list).Error; err != nil || len(list) != 1 || list[0].ID != 10 {
		t.Errorf("map condition = %+v, %v", list, err)
	}
	if err := db.Where("id > ? AND id <= ?", 9, 11).Order("id").Find(&list).Error; err != nil || len(list) != 2 || list[0].ID != 10 {
		t.Errorf("range = %+v, %v", list, err)
	}
	if err := db.Not("id = ?", 1).Find(&list).Error; err != nil || len(list) != 11 {
		t.Errorf("Not id = %d rows, %v", len(list), err)
	}
	// Order by id is numeric.
	if err := db.Order("id desc").Limit(3).Find(&list).Error; err != nil || len(list) != 3 || list[0].ID != 12 || list[2].ID != 10 {
		t.Errorf("order by id desc = %v, %v", ids(list), err)
	}
	var last UIUser
	if err := db.Last(&last).Error; err != nil || last.ID != 12 {
		t.Errorf("Last = %d, %v", last.ID, err)
	}

	// Pluck / Scan / aggregates.
	var plucked []uint
	if err := db.Model(&UIUser{}).Order("id").Pluck("id", &plucked).Error; err != nil || len(plucked) != 12 || plucked[11] != 12 {
		t.Errorf("Pluck(id) = %v, %v", plucked, err)
	}
	var maxID uint
	if err := db.Model(&UIUser{}).Select("max(id)").Scan(&maxID).Error; err != nil || maxID != 12 {
		t.Errorf("max(id) Scan = %d, %v", maxID, err)
	}
	var minID int
	if err := db.Model(&UIUser{}).Select("min(id)").Row().Scan(&minID); err != nil || minID != 1 {
		t.Errorf("min(id) Row = %d, %v", minID, err)
	}
	type small struct {
		ID   uint
		Name string
	}
	var smalls []small
	if err := db.Model(&UIUser{}).Where("id < ?", 3).Order("id").Find(&smalls).Error; err != nil || len(smalls) != 2 || smalls[1].ID != 2 {
		t.Errorf("smaller struct = %+v, %v", smalls, err)
	}
	var count int64
	if err := db.Model(&UIUser{}).Where("id >= ?", 5).Count(&count).Error; err != nil || count != 8 {
		t.Errorf("count = %d, %v", count, err)
	}

	// Rows / ScanRows and raw SQL.
	rows, err := db.Model(&UIUser{}).Where("id IN ?", []int{2, 3}).Order("id").Rows()
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	var scanned []UIUser
	for rows.Next() {
		var r UIUser
		if err := db.ScanRows(rows, &r); err != nil {
			t.Fatalf("ScanRows: %v", err)
		}
		scanned = append(scanned, r)
	}
	rows.Close()
	if len(scanned) != 2 || scanned[0].ID != 2 || scanned[1].Name != "c" {
		t.Errorf("ScanRows = %+v", scanned)
	}
	var raw UIUser
	if err := db.Raw("SELECT * FROM ui_users WHERE id = ?", 4).Scan(&raw).Error; err != nil || raw.ID != 4 || raw.Name != "d" {
		t.Errorf("Raw Scan = %d %q, %v", raw.ID, raw.Name, err)
	}
	var rawID uint
	if err := db.Raw("SELECT id FROM ui_users WHERE name = ?", "k").Row().Scan(&rawID); err != nil || rawID != users[10].ID {
		t.Errorf("raw Row id = %d, %v", rawID, err)
	}
}

func ids(us []UIUser) []uint {
	out := make([]uint, len(us))
	for i, u := range us {
		out[i] = u.ID
	}
	return out
}

func TestUintIDUpdateDelete(t *testing.T) {
	db := setupUIDB(t, false)
	users := uiSeed(t, db, 5)

	if err := db.Model(&users[0]).Update("age", 100).Error; err != nil {
		t.Fatalf("Update: %v", err)
	}
	if err := db.Model(&UIUser{}).Where("id = ?", users[1].ID).Updates(map[string]interface{}{"name": "bb"}).Error; err != nil {
		t.Fatalf("Updates by id: %v", err)
	}
	users[2].Name = "cc"
	if err := db.Save(&users[2]).Error; err != nil {
		t.Fatalf("Save: %v", err)
	}
	var got []UIUser
	db.Order("id").Find(&got)
	if len(got) != 5 || got[0].Age != 100 || got[1].Name != "bb" || got[2].Name != "cc" {
		t.Errorf("after updates: %+v", got)
	}

	// Save of a new value (ID 0) creates it with a generated id.
	fresh := UIUser{Name: "fresh"}
	if err := db.Save(&fresh).Error; err != nil || fresh.ID != 6 {
		t.Errorf("Save new = %d, %v", fresh.ID, err)
	}

	// Upsert without an id allocates one.
	up := UIUser{Name: "upsert"}
	if err := db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&up).Error; err != nil || up.ID == 0 {
		t.Errorf("OnConflict create = %d, %v", up.ID, err)
	}
	up.Name = "upsert2"
	if err := db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&up).Error; err != nil {
		t.Errorf("OnConflict update: %v", err)
	}
	var check UIUser
	if err := db.First(&check, up.ID).Error; err != nil || check.Name != "upsert2" {
		t.Errorf("after upsert = %q, %v", check.Name, err)
	}

	// Soft delete by primary key value, then by struct.
	if res := db.Delete(&UIUser{}, users[3].ID); res.Error != nil || res.RowsAffected != 1 {
		t.Errorf("Delete(&UIUser{}, id): %v (rows %d)", res.Error, res.RowsAffected)
	}
	if res := db.Delete(&users[4]); res.Error != nil || res.RowsAffected != 1 {
		t.Errorf("Delete(&u): %v (rows %d)", res.Error, res.RowsAffected)
	}
	if err := db.First(&UIUser{}, users[3].ID).Error; !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Errorf("soft-deleted row still visible: %v", err)
	}
	check = UIUser{}
	if err := db.Unscoped().First(&check, users[3].ID).Error; err != nil || !check.DeletedAt.Valid {
		t.Errorf("Unscoped First: %+v, %v", check.DeletedAt, err)
	}
	if res := db.Unscoped().Delete(&UIUser{}, []uint{users[3].ID, users[4].ID}); res.Error != nil || res.RowsAffected != 2 {
		t.Errorf("hard delete ids: %v (rows %d)", res.Error, res.RowsAffected)
	}
	if n := countRows(t, db.Unscoped(), &UIUser{}); n != 5 {
		t.Errorf("rows left = %d, want 5", n)
	}
}

func TestUintIDAssociations(t *testing.T) {
	db := setupUIDB(t, true)
	user := UIUser{
		Name:      "owner",
		Pets:      []UIPet{{Name: "rex", Toy: &UIToy{Name: "ball"}}, {Name: "tom"}},
		Profile:   &UIProfile{Bio: "hi"},
		Company:   &UICompany{Name: "acme"},
		Languages: []UILanguage{{Code: "en", Name: "English"}, {Code: "es", Name: "Spanish"}},
	}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("create with associations: %v", err)
	}
	if user.ID == 0 || user.Pets[0].ID == 0 || user.Pets[0].OwnerID != user.ID || user.Profile.UIUserID != user.ID ||
		user.Company.ID == 0 || user.CompanyID == nil || *user.CompanyID != uint(user.Company.ID) || user.Pets[0].Toy.PetID != user.Pets[0].ID {
		t.Fatalf("associations not linked: %+v", user)
	}
	other := UIUser{Name: "other", Pets: []UIPet{{Name: "solo"}}}
	if err := db.Create(&other).Error; err != nil {
		t.Fatalf("create other: %v", err)
	}

	var got UIUser
	if err := db.Preload("Pets", func(tx *gorm.DB) *gorm.DB { return tx.Order("id") }).Preload("Pets.Toy").
		Preload("Profile").Preload("Company").Preload("Languages").First(&got, user.ID).Error; err != nil {
		t.Fatalf("preload: %v", err)
	}
	if len(got.Pets) != 2 || got.Pets[0].Name != "rex" || got.Pets[0].Toy == nil || got.Pets[0].Toy.Name != "ball" {
		t.Errorf("has-many / nested has-one preload = %+v", got.Pets)
	}
	if got.Profile == nil || got.Profile.Bio != "hi" {
		t.Errorf("has-one preload = %+v", got.Profile)
	}
	if got.Company == nil || got.Company.Name != "acme" {
		t.Errorf("belongs-to preload = %+v", got.Company)
	}
	if len(got.Languages) != 2 {
		t.Errorf("many2many preload = %+v", got.Languages)
	}

	var all []UIUser
	if err := db.Preload(clause.Associations).Order("id").Find(&all).Error; err != nil {
		t.Fatalf("Preload(clause.Associations): %v", err)
	}
	if len(all) != 2 || len(all[0].Pets) != 2 || len(all[1].Pets) != 1 || all[1].Pets[0].Name != "solo" || all[0].Company == nil {
		t.Errorf("Preload(clause.Associations) for a slice = %+v", all)
	}

	// Association mode.
	if n := db.Model(&user).Association("Pets").Count(); n != 2 {
		t.Errorf("Association(Pets).Count = %d", n)
	}
	if err := db.Model(&user).Association("Pets").Append(&UIPet{Name: "new"}); err != nil {
		t.Errorf("Append: %v", err)
	}
	var pets []UIPet
	if err := db.Model(&user).Association("Pets").Find(&pets); err != nil || len(pets) != 3 {
		t.Errorf("Association Find = %d, %v", len(pets), err)
	}
	if n := db.Model(&user).Association("Languages").Count(); n != 2 {
		t.Errorf("Association(Languages).Count = %d", n)
	}

	// Select(...).Delete removes the associations too.
	if err := db.Select("Pets").Delete(&other).Error; err != nil {
		t.Errorf("Select(Pets).Delete: %v", err)
	}
	var left int64
	db.Model(&UIPet{}).Where("owner_id = ?", other.ID).Count(&left)
	if left != 0 {
		t.Errorf("pets of deleted owner left: %d", left)
	}
}

func TestUintIDAssociationRollback(t *testing.T) {
	db := setupUIDB(t, true)
	// Saving a nested association fails (UIToy's BeforeCreate): the user and
	// the pet are rolled back with it (GORM's default transaction).
	u := UIUser{Name: "rolled-back", Pets: []UIPet{{Name: "p", Toy: &UIToy{Name: "fail"}}}}
	if err := db.Create(&u).Error; err == nil {
		t.Fatalf("create should fail")
	}
	if n := countRows(t, db, &UIUser{}); n != 0 {
		t.Errorf("users after rollback = %d, want 0", n)
	}
	if n := countRows(t, db, &UIPet{}); n != 0 {
		t.Errorf("pets after rollback = %d, want 0", n)
	}
	// Without associations to save there is no transaction, and it works.
	if err := db.Create(&UIUser{Name: "plain"}).Error; err != nil {
		t.Errorf("plain create: %v", err)
	}
}

func (toy *UIToy) BeforeCreate(*gorm.DB) error {
	if toy.Name == "fail" {
		return errors.New("toy refused")
	}
	return nil
}

func TestUintIDMixedWithRecordIDParent(t *testing.T) {
	db := setupUIDB(t, false)
	doc := UIDoc{Title: "doc", Notes: []UINote{{Text: "n1"}, {Text: "n2"}}}
	if err := db.Create(&doc).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if doc.ID == nil || len(doc.Notes) != 2 || doc.Notes[0].ID == 0 || doc.Notes[0].DocID == nil {
		t.Fatalf("not linked: %+v", doc)
	}
	var got UIDoc
	if err := db.Preload("Notes").First(&got, "id = ?", doc.ID).Error; err != nil {
		t.Fatalf("preload: %v", err)
	}
	texts := []string{}
	for _, n := range got.Notes {
		texts = append(texts, n.Text)
	}
	sort.Strings(texts)
	if len(texts) != 2 || texts[0] != "n1" {
		t.Errorf("notes = %v", texts)
	}
	var note UINote
	if err := db.First(&note, doc.Notes[1].ID).Error; err != nil || note.Text != "n2" {
		t.Errorf("First note = %+v, %v", note, err)
	}
}
