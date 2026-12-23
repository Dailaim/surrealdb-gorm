package surrealdb_test

import (
	"errors"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/dailaim/surrealdb-gorm/v2/models"
	"github.com/dailaim/surrealdb-gorm/v2/types"
)

// Regression tests for the update/delete/upsert paths: UpdatedAt maintenance,
// Save upsert semantics, non-RecordID primary keys mapped to record ids, and
// GORM's missing-WHERE guard.

type UpdNode struct {
	models.BaseModel
	Name string
	Age  int
}

func (UpdNode) TableName() string { return "upd_nodes" }

// UpdLang has a string primary key that is not a RecordID: it is stored at
// upd_langs:⟨code⟩.
type UpdLang struct {
	Code      string `gorm:"primaryKey"`
	Name      string
	Rank      int
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (UpdLang) TableName() string { return "upd_langs" }

// UpdPair has a composite primary key: stored at upd_pairs:[owner, slot].
type UpdPair struct {
	Owner string `gorm:"primaryKey"`
	Slot  int    `gorm:"primaryKey"`
	Value string
}

func (UpdPair) TableName() string { return "upd_pairs" }

// UpdStrID has a string primary key named id: stored at upd_str_ids:⟨id⟩.
type UpdStrID struct {
	ID   string `gorm:"primaryKey"`
	Name string
}

func (UpdStrID) TableName() string { return "upd_str_ids" }

func setupUpdDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupDB(t)
	if err := db.AutoMigrate(&UpdNode{}, &UpdLang{}, &UpdPair{}, &UpdStrID{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	clean := func() {
		for _, tb := range []string{"upd_nodes", "upd_langs", "upd_pairs", "upd_str_ids"} {
			db.Exec("DELETE " + tb)
		}
	}
	clean()
	t.Cleanup(clean)
	return db
}

func countRows(t *testing.T, db *gorm.DB, model interface{}) int64 {
	t.Helper()
	var n int64
	if err := db.Model(model).Count(&n).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func TestSaveExistingRefreshesUpdatedAt(t *testing.T) {
	db := setupUpdDB(t)
	n := UpdNode{Name: "save", Age: 1}
	if err := db.Create(&n).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	created, updated := n.CreatedAt, n.UpdatedAt
	time.Sleep(20 * time.Millisecond)

	n.Name = "save2"
	n.Age = 0 // Save writes every field, zero values included
	if err := db.Save(&n).Error; err != nil {
		t.Fatalf("save: %v", err)
	}
	if !n.UpdatedAt.After(updated) {
		t.Errorf("Save did not refresh UpdatedAt in the struct: %v -> %v", updated, n.UpdatedAt)
	}

	var got UpdNode
	if err := db.First(&got, "id = ?", n.ID).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got.Name != "save2" || got.Age != 0 {
		t.Errorf("Save did not update the record: %+v", got)
	}
	if !got.UpdatedAt.After(updated) {
		t.Errorf("UpdatedAt not refreshed in the database: %v -> %v", updated, got.UpdatedAt)
	}
	if !got.CreatedAt.Equal(created) {
		t.Errorf("CreatedAt changed on Save: %v -> %v", created, got.CreatedAt)
	}
	if c := countRows(t, db, &UpdNode{}); c != 1 {
		t.Errorf("Save on an existing record must not insert, got %d rows", c)
	}
}

func TestUpdatesRefreshUpdatedAtButUpdateColumnDoesNot(t *testing.T) {
	db := setupUpdDB(t)
	n := UpdNode{Name: "u", Age: 1}
	if err := db.Create(&n).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	reload := func() UpdNode {
		var got UpdNode
		if err := db.First(&got, "id = ?", n.ID).Error; err != nil {
			t.Fatalf("reload: %v", err)
		}
		return got
	}

	before := reload().UpdatedAt
	time.Sleep(20 * time.Millisecond)
	if err := db.Model(&n).Updates(map[string]interface{}{"age": 2}).Error; err != nil {
		t.Fatalf("updates map: %v", err)
	}
	afterMap := reload()
	if afterMap.Age != 2 || !afterMap.UpdatedAt.After(before) {
		t.Errorf("Updates(map) should set age and refresh UpdatedAt: %+v (before %v)", afterMap, before)
	}

	time.Sleep(20 * time.Millisecond)
	if err := db.Model(&n).Updates(UpdNode{Name: "u2"}).Error; err != nil {
		t.Fatalf("updates struct: %v", err)
	}
	afterStruct := reload()
	if afterStruct.Name != "u2" || !afterStruct.UpdatedAt.After(afterMap.UpdatedAt) {
		t.Errorf("Updates(struct) should set name and refresh UpdatedAt: %+v", afterStruct)
	}

	time.Sleep(20 * time.Millisecond)
	if err := db.Model(&n).Select("name").Updates(map[string]interface{}{"name": "u3", "age": 9}).Error; err != nil {
		t.Fatalf("select+updates: %v", err)
	}
	afterSelect := reload()
	if afterSelect.Name != "u3" || afterSelect.Age != 2 || !afterSelect.UpdatedAt.After(afterStruct.UpdatedAt) {
		t.Errorf("Select(name).Updates should only set name and refresh UpdatedAt: %+v", afterSelect)
	}

	time.Sleep(20 * time.Millisecond)
	if err := db.Model(&n).UpdateColumn("age", 7).Error; err != nil {
		t.Fatalf("update column: %v", err)
	}
	afterColumn := reload()
	if afterColumn.Age != 7 {
		t.Errorf("UpdateColumn should set age, got %d", afterColumn.Age)
	}
	if !afterColumn.UpdatedAt.Equal(afterSelect.UpdatedAt) {
		t.Errorf("UpdateColumn must not touch UpdatedAt: %v -> %v", afterSelect.UpdatedAt, afterColumn.UpdatedAt)
	}
}

func TestSaveNewRecordWithPresetIDCreatesIt(t *testing.T) {
	db := setupUpdDB(t)
	id := types.NewRecordID("upd_nodes", "preset-1")
	n := UpdNode{BaseModel: models.BaseModel{ID: id}, Name: "preset"}
	if err := db.Save(&n).Error; err != nil {
		t.Fatalf("save new: %v", err)
	}
	var got UpdNode
	if err := db.First(&got, "id = ?", id).Error; err != nil {
		t.Fatalf("record was not created by Save: %v", err)
	}
	if got.Name != "preset" || got.CreatedAt.IsZero() {
		t.Errorf("unexpected record: %+v", got)
	}

	n.Name = "preset2"
	if err := db.Save(&n).Error; err != nil {
		t.Fatalf("save existing: %v", err)
	}
	if c := countRows(t, db, &UpdNode{}); c != 1 {
		t.Errorf("want 1 row after two Saves, got %d", c)
	}
	if err := db.First(&got, "id = ?", id).Error; err != nil || got.Name != "preset2" {
		t.Errorf("second Save did not update: %+v, %v", got, err)
	}
}

func TestCreateBaseModelWithPresetRecordID(t *testing.T) {
	db := setupUpdDB(t)
	id := types.NewRecordID("upd_nodes", "preset-create")
	if err := db.Create(&UpdNode{BaseModel: models.BaseModel{ID: id}, Name: "c"}).Error; err != nil {
		t.Fatalf("create with preset id: %v", err)
	}
	var got UpdNode
	if err := db.First(&got, "id = ?", id).Error; err != nil || got.Name != "c" {
		t.Fatalf("record not created at the preset id: %+v, %v", got, err)
	}
}

func TestStringPrimaryKeyMapsToRecordID(t *testing.T) {
	db := setupUpdDB(t)

	if err := db.Create(&UpdLang{Code: "go", Name: "Go"}).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.Create(&UpdLang{Code: "rs", Name: "Rust"}).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	// The record id is upd_langs:⟨go⟩.
	var ids []map[string]interface{}
	if err := db.Raw("SELECT id FROM upd_langs:⟨go⟩").Scan(&ids).Error; err != nil || len(ids) != 1 {
		t.Fatalf("record upd_langs:⟨go⟩ not found: %v %v", ids, err)
	}
	// A second plain Create with the same key is a duplicate.
	if err := db.Create(&UpdLang{Code: "go", Name: "dup"}).Error; err == nil {
		t.Errorf("creating a duplicate primary key should fail")
	}

	// OnConflict DoNothing: no error, no change.
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&UpdLang{Code: "go", Name: "ignored"}).Error; err != nil {
		t.Fatalf("on conflict do nothing: %v", err)
	}
	// OnConflict DoUpdates: only the listed columns change.
	if err := db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "code"}},
		DoUpdates: clause.Assignments(map[string]interface{}{"name": "Golang"}),
	}).Create(&UpdLang{Code: "go", Name: "x", Rank: 5}).Error; err != nil {
		t.Fatalf("on conflict do updates: %v", err)
	}
	var got UpdLang
	if err := db.First(&got, "code = ?", "go").Error; err != nil || got.Name != "Golang" || got.Rank != 0 {
		t.Errorf("DoUpdates result: %+v, %v", got, err)
	}
	// OnConflict UpdateAll (excluded values), on an existing and a new key.
	if err := db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&[]UpdLang{
		{Code: "go", Name: "Go!", Rank: 1}, {Code: "zig", Name: "Zig", Rank: 3},
	}).Error; err != nil {
		t.Fatalf("on conflict update all: %v", err)
	}
	if c := countRows(t, db, &UpdLang{}); c != 3 {
		t.Errorf("want 3 languages, got %d", c)
	}
	if err := db.First(&got, "code = ?", "go").Error; err != nil || got.Name != "Go!" || got.Rank != 1 {
		t.Errorf("UpdateAll result: %+v, %v", got, err)
	}

	// Save: existing key updates, new key creates.
	got.Name = "Go saved"
	if err := db.Save(&got).Error; err != nil {
		t.Fatalf("save existing: %v", err)
	}
	if err := db.Save(&UpdLang{Code: "c", Name: "C"}).Error; err != nil {
		t.Fatalf("save new: %v", err)
	}
	if c := countRows(t, db, &UpdLang{}); c != 4 {
		t.Errorf("want 4 languages after Save, got %d", c)
	}
	var reloaded UpdLang
	if err := db.First(&reloaded, "code = ?", "go").Error; err != nil || reloaded.Name != "Go saved" {
		t.Errorf("Save did not update: %+v, %v", reloaded, err)
	}

	// Update through the model targets only that record.
	rs := UpdLang{Code: "rs"}
	if res := db.Model(&rs).Update("name", "Rust!"); res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("update by string pk: %v (rows %d)", res.Error, res.RowsAffected)
	}
	if err := db.First(&reloaded, "code = ?", "go").Error; err != nil || reloaded.Name != "Go saved" {
		t.Errorf("update by pk touched another record: %+v", reloaded)
	}
	// A fresh value: First on a struct whose primary key is set also filters
	// by that key (GORM semantics).
	reloaded = UpdLang{}
	if err := db.First(&reloaded, "code = ?", "rs").Error; err != nil || reloaded.Name != "Rust!" {
		t.Errorf("update by pk did not apply: %+v", reloaded)
	}

	// Delete through the model deletes only that record.
	if res := db.Delete(&UpdLang{Code: "rs"}); res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("delete by string pk: %v (rows %d)", res.Error, res.RowsAffected)
	}
	if c := countRows(t, db, &UpdLang{}); c != 3 {
		t.Errorf("want 3 languages after delete, got %d", c)
	}
}

func TestCompositePrimaryKeyMapsToArrayRecordID(t *testing.T) {
	db := setupUpdDB(t)
	if err := db.Create(&[]UpdPair{{Owner: "a", Slot: 1, Value: "a1"}, {Owner: "a", Slot: 2, Value: "a2"}}).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	var ids []map[string]interface{}
	if err := db.Raw("SELECT id FROM upd_pairs:['a', 1]").Scan(&ids).Error; err != nil || len(ids) != 1 {
		t.Fatalf("record upd_pairs:['a', 1] not found: %v %v", ids, err)
	}
	if err := db.Save(&UpdPair{Owner: "a", Slot: 1, Value: "saved"}).Error; err != nil {
		t.Fatalf("save: %v", err)
	}
	if err := db.Model(&UpdPair{Owner: "a", Slot: 2}).Update("value", "updated").Error; err != nil {
		t.Fatalf("update: %v", err)
	}
	var got []UpdPair
	if err := db.Order("slot").Find(&got).Error; err != nil {
		t.Fatalf("find: %v", err)
	}
	if len(got) != 2 || got[0].Value != "saved" || got[1].Value != "updated" {
		t.Fatalf("unexpected pairs: %+v", got)
	}
	if err := db.Delete(&UpdPair{Owner: "a", Slot: 1}).Error; err != nil {
		t.Fatalf("delete: %v", err)
	}
	if c := countRows(t, db, &UpdPair{}); c != 1 {
		t.Errorf("want 1 pair after delete, got %d", c)
	}
}

func TestStringIDPrimaryKeyUpdateAndDelete(t *testing.T) {
	db := setupUpdDB(t)
	if err := db.Create(&[]UpdStrID{{ID: "k1", Name: "one"}, {ID: "k2", Name: "two"}}).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if res := db.Model(&UpdStrID{ID: "k1"}).Update("name", "uno"); res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("update: %v (rows %d)", res.Error, res.RowsAffected)
	}
	if err := db.Save(&UpdStrID{ID: "k3", Name: "three"}).Error; err != nil {
		t.Fatalf("save new: %v", err)
	}
	var names []string
	if err := db.Model(&UpdStrID{}).Order("name").Pluck("name", &names).Error; err != nil {
		t.Fatalf("pluck: %v", err)
	}
	if len(names) != 3 || names[0] != "three" || names[1] != "two" || names[2] != "uno" {
		t.Fatalf("unexpected names: %v", names)
	}
	if res := db.Delete(&UpdStrID{ID: "k2"}); res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("delete: %v (rows %d)", res.Error, res.RowsAffected)
	}
	if c := countRows(t, db, &UpdStrID{}); c != 2 {
		t.Errorf("want 2 rows after delete, got %d", c)
	}
}

func TestMissingWhereClauseIsBlocked(t *testing.T) {
	db := setupUpdDB(t)
	if err := db.Create(&[]UpdNode{{Name: "g1"}, {Name: "g2"}}).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.Create(&[]UpdLang{{Code: "g1"}, {Code: "g2"}}).Error; err != nil {
		t.Fatalf("create: %v", err)
	}

	if err := db.Model(&UpdNode{}).Update("age", 9).Error; !errors.Is(err, gorm.ErrMissingWhereClause) {
		t.Errorf("global update: want ErrMissingWhereClause, got %v", err)
	}
	if err := db.Delete(&UpdNode{}).Error; !errors.Is(err, gorm.ErrMissingWhereClause) {
		t.Errorf("global soft delete: want ErrMissingWhereClause, got %v", err)
	}
	if err := db.Delete(&UpdLang{}).Error; !errors.Is(err, gorm.ErrMissingWhereClause) {
		t.Errorf("global hard delete: want ErrMissingWhereClause, got %v", err)
	}
	if c := countRows(t, db, &UpdNode{}); c != 2 {
		t.Errorf("blocked operations changed data: %d nodes", c)
	}
	if c := countRows(t, db, &UpdLang{}); c != 2 {
		t.Errorf("blocked operations changed data: %d langs", c)
	}

	if res := db.Session(&gorm.Session{AllowGlobalUpdate: true}).Model(&UpdNode{}).Update("age", 9); res.Error != nil || res.RowsAffected != 2 {
		t.Errorf("allowed global update: %v (rows %d)", res.Error, res.RowsAffected)
	}
	if err := db.Where("1 = 1").Delete(&UpdLang{}).Error; err != nil {
		t.Errorf("delete with a condition: %v", err)
	}
	if c := countRows(t, db, &UpdLang{}); c != 0 {
		t.Errorf("want 0 langs, got %d", c)
	}
	if res := db.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&UpdNode{}); res.Error != nil || res.RowsAffected != 2 {
		t.Errorf("allowed global soft delete: %v (rows %d)", res.Error, res.RowsAffected)
	}
	if c := countRows(t, db, &UpdNode{}); c != 0 {
		t.Errorf("want 0 visible nodes, got %d", c)
	}
}

func TestDeleteTargetsAndConditions(t *testing.T) {
	db := setupUpdDB(t)
	nodes := []UpdNode{{Name: "d1", Age: 1}, {Name: "d2", Age: 2}, {Name: "d3", Age: 3}}
	if err := db.Create(&nodes).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	// A condition that does not match the targeted record leaves it alone.
	if res := db.Where("age > ?", 5).Delete(&nodes[0]); res.Error != nil || res.RowsAffected != 0 {
		t.Errorf("conditional delete should not match: %v (rows %d)", res.Error, res.RowsAffected)
	}
	// Deleting a slice deletes exactly those records.
	first2 := nodes[:2]
	if res := db.Unscoped().Delete(&first2); res.Error != nil || res.RowsAffected != 2 {
		t.Errorf("slice delete: %v (rows %d)", res.Error, res.RowsAffected)
	}
	var left []UpdNode
	if err := db.Unscoped().Find(&left).Error; err != nil || len(left) != 1 || left[0].Name != "d3" {
		t.Errorf("unexpected rows left: %+v, %v", left, err)
	}
}

func TestPreloadAllAssociationsIsValidSurrealQL(t *testing.T) {
	db := setupDB(t)
	if err := db.AutoMigrate(&Book{}, &Person{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	p := Person{Name: "assoc-reader"}
	if err := db.Create(&p).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Cleanup(func() { db.Unscoped().Delete(&p) })
	var got Person
	if err := db.Preload(clause.Associations).First(&got, "id = ?", p.ID).Error; err != nil {
		t.Fatalf("Preload(clause.Associations): %v", err)
	}
	if got.Name != p.Name {
		t.Errorf("got %+v", got)
	}
	var all []Person
	if err := db.Preload("Book." + clause.Associations).Find(&all).Error; err != nil {
		t.Fatalf("nested Preload(clause.Associations): %v", err)
	}
}

func TestModelRowsUseSurrealQL(t *testing.T) {
	db := setupUpdDB(t)
	if err := db.Create(&[]UpdNode{{Name: "r1", Age: 1}, {Name: "r2", Age: 2}, {Name: "r3", Age: 3}}).Error; err != nil {
		t.Fatalf("create: %v", err)
	}

	// Struct conditions are table-qualified by GORM; OFFSET is START in SurrealQL;
	// <> is !=.
	rows, err := db.Model(&UpdNode{}).Select("name").
		Where(&UpdNode{Age: 9}).Or("age <> ?", 2).
		Order("name").Offset(1).Limit(5).Rows()
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatalf("scan: %v", err)
		}
		names = append(names, n)
	}
	rows.Close()
	if len(names) != 1 || names[0] != "r3" {
		t.Errorf("Rows() = %v, want [r3]", names)
	}

	var age int
	if err := db.Model(&UpdNode{}).Select("age").Where(&UpdNode{Name: "r2"}).Row().Scan(&age); err != nil || age != 2 {
		t.Errorf("Row().Scan = %d, %v", age, err)
	}

	var n int64
	if err := db.Model(&UpdNode{}).Select("count(*)").Row().Scan(&n); err != nil || n != 3 {
		t.Errorf("count(*) row = %d, %v", n, err)
	}
}

func TestDryRunUpdateAndDeleteDoNotExecute(t *testing.T) {
	db := setupUpdDB(t)
	n := UpdNode{Name: "dry", Age: 1}
	if err := db.Create(&n).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	dry := db.Session(&gorm.Session{DryRun: true})
	stmt := dry.Model(&n).Update("age", 99).Statement
	if stmt.SQL.Len() == 0 {
		t.Errorf("DryRun update built no SQL")
	}
	if stmt = dry.Delete(&n).Statement; stmt.SQL.Len() == 0 {
		t.Errorf("DryRun delete built no SQL")
	}
	var got UpdNode
	if err := db.First(&got, "id = ?", n.ID).Error; err != nil || got.Age != 1 {
		t.Errorf("DryRun changed the record: %+v, %v", got, err)
	}
}

// UpdIntID has a plain integer primary key (like gorm.Model): with ID == 0 the
// value addresses no record, so updates and deletes through it must not run.
type UpdIntID struct {
	ID        uint
	Name      string
	DeletedAt *types.DeletedAt `gorm:"index"`
}

func (UpdIntID) TableName() string { return "upd_int_ids" }

func TestZeroPrimaryKeyNeverTouchesEveryRow(t *testing.T) {
	db := setupUpdDB(t)
	if err := db.AutoMigrate(&UpdIntID{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { db.Exec("DELETE upd_int_ids") })
	db.Exec("DELETE upd_int_ids")
	if err := db.Create(&[]UpdIntID{{ID: 1, Name: "a"}, {ID: 2, Name: "b"}}).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	zero := UpdIntID{Name: "zero"}
	node := UpdNode{Name: "no id"}
	checks := map[string]error{
		"Update":           db.Model(&zero).Update("name", "x").Error,
		"Updates map":      db.Model(&zero).Updates(map[string]interface{}{"name": "x"}).Error,
		"Updates struct":   db.Model(&zero).Updates(UpdIntID{Name: "x"}).Error,
		"UpdateColumn":     db.Model(&zero).UpdateColumn("name", "x").Error,
		"UpdateColumns":    db.Model(&zero).UpdateColumns(map[string]interface{}{"name": "x"}).Error,
		"soft Delete":      db.Delete(&zero).Error,
		"hard Delete":      db.Unscoped().Delete(&zero).Error,
		"RecordID nil Upd": db.Model(&node).Update("name", "x").Error,
		"RecordID nil Del": db.Delete(&node).Error,
	}
	for name, err := range checks {
		if !errors.Is(err, gorm.ErrMissingWhereClause) {
			t.Errorf("%s with a zero primary key: want ErrMissingWhereClause, got %v", name, err)
		}
	}
	var rows []UpdIntID
	if err := db.Order("name").Find(&rows).Error; err != nil || len(rows) != 2 || rows[0].Name != "a" || rows[1].Name != "b" {
		t.Errorf("rows changed: %+v, %v", rows, err)
	}
	// A set primary key addresses exactly its record.
	if res := db.Model(&UpdIntID{ID: 2}).UpdateColumns(map[string]interface{}{"name": "b2"}); res.Error != nil || res.RowsAffected != 1 {
		t.Errorf("UpdateColumns by id: %v (rows %d)", res.Error, res.RowsAffected)
	}
	if res := db.Delete(&UpdIntID{ID: 1}); res.Error != nil || res.RowsAffected != 1 {
		t.Errorf("Delete by id: %v (rows %d)", res.Error, res.RowsAffected)
	}
	if err := db.Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].Name != "b2" {
		t.Errorf("unexpected rows: %+v, %v", rows, err)
	}
}
