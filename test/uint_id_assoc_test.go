package surrealdb_test

import (
	"context"
	"testing"

	"gorm.io/gorm"
)

// Polymorphic has-many with a string owner id (GORM's `polymorphic:Owner`):
// the owner id is stored as the string GORM sets ("7") and looked up with the
// owner's integer id.
type UIShelf struct {
	gorm.Model
	Name  string
	Items []UIItem `gorm:"polymorphic:Owner"`
}

type UIItem struct {
	gorm.Model
	Name      string
	OwnerID   string
	OwnerType string
}

func TestUintIDPolymorphicStringOwner(t *testing.T) {
	db := setupUIDB(t, true)
	m := db.Migrator()
	_ = m.DropTable(&UIShelf{}, &UIItem{})
	if err := db.AutoMigrate(&UIShelf{}, &UIItem{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = m.DropTable(&UIShelf{}, &UIItem{}) })

	shelf := UIShelf{Name: "s", Items: []UIItem{{Name: "a"}, {Name: "b"}}}
	if err := db.Create(&shelf).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if shelf.Items[0].OwnerID == "" || shelf.Items[0].OwnerType != "ui_shelves" {
		t.Fatalf("owner not set: %+v", shelf.Items[0])
	}
	var got UIShelf
	if err := db.Preload("Items").First(&got, shelf.ID).Error; err != nil || len(got.Items) != 2 {
		t.Fatalf("preload = %+v, %v", got.Items, err)
	}
	if n := db.Model(&shelf).Association("Items").Count(); n != 2 {
		t.Errorf("count = %d", n)
	}
	if err := db.Model(&shelf).Association("Items").Delete(&shelf.Items[0]); err != nil {
		t.Fatalf("association delete: %v", err)
	}
	if n := db.Model(&shelf).Association("Items").Count(); n != 1 {
		t.Errorf("count after delete = %d", n)
	}
}

func TestUintIDMany2ManyAssociationMode(t *testing.T) {
	db := setupUIDB(t, false)
	u := UIUser{Name: "speaker", Languages: []UILanguage{{Code: "en", Name: "English"}}}
	if err := db.Create(&u).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	assoc := db.Model(&u).Association("Languages")
	if err := assoc.Append(&UILanguage{Code: "fr", Name: "French"}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if n := assoc.Count(); n != 2 {
		t.Errorf("count = %d, want 2", n)
	}
	// Replace with a map value: the language is stored at its key, once.
	if err := db.Model(&u).Association("Languages").Replace(map[string]interface{}{"code": "de", "name": "German"}); err != nil {
		t.Fatalf("replace: %v", err)
	}
	var langs []UILanguage
	if err := db.Model(&u).Association("Languages").Find(&langs); err != nil || len(langs) != 1 || langs[0].Code != "de" {
		t.Errorf("after replace = %+v, %v", langs, err)
	}
	var de []UILanguage
	db.Where("code = ?", "de").Find(&de)
	if len(de) != 1 {
		t.Errorf("language de stored %d times", len(de))
	}
	if err := db.Model(&u).Association("Languages").Clear(); err != nil {
		t.Fatalf("clear: %v", err)
	}
	if n := db.Model(&u).Association("Languages").Count(); n != 0 {
		t.Errorf("count after clear = %d", n)
	}
}

func TestUintIDSoftDeleteAndChainedUpdates(t *testing.T) {
	db := setupUIDB(t, false)
	u := UIUser{Name: "chain", Age: 1}
	if err := db.Create(&u).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	// Chained UpdateColumn calls each set their own column.
	if err := db.Model(&u).UpdateColumn("name", "chain2").UpdateColumn("age", 19).Error; err != nil {
		t.Fatalf("chained UpdateColumn: %v", err)
	}
	var got UIUser
	if err := db.First(&got, u.ID).Error; err != nil || got.Name != "chain2" || got.Age != 19 {
		t.Errorf("after chained updates = %q %d, %v", got.Name, got.Age, err)
	}
	// Soft delete writes DeletedAt into the value, like GORM.
	if err := db.Delete(&u).Error; err != nil {
		t.Fatalf("delete: %v", err)
	}
	if !u.DeletedAt.Valid || u.DeletedAt.Time.IsZero() {
		t.Errorf("DeletedAt not set on the value: %+v", u.DeletedAt)
	}
	// Setting a nullable column to NULL on update works (option<int> takes NONE).
	// The company must exist: company_id is a foreign key.
	company := UICompany{Name: "c"}
	if err := db.Create(&company).Error; err != nil {
		t.Fatalf("create company: %v", err)
	}
	other := UIUser{Name: "nullable", CompanyID: new(uint)}
	*other.CompanyID = uint(company.ID)
	if err := db.Create(&other).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	other.CompanyID = nil
	if err := db.Save(&other).Error; err != nil {
		t.Fatalf("save with nil pointer: %v", err)
	}
	var reloaded UIUser
	if err := db.First(&reloaded, other.ID).Error; err != nil || reloaded.CompanyID != nil {
		t.Errorf("CompanyID after save nil = %v, %v", reloaded.CompanyID, err)
	}
}

func TestUintIDGenerics(t *testing.T) {
	db := setupUIDB(t, false)
	ctx := context.Background()
	users := []UIUser{{Name: "g1"}, {Name: "g2"}}
	result := gorm.WithResult()
	if err := gorm.G[UIUser](db, result).CreateInBatches(ctx, &users, 10); err != nil {
		t.Fatalf("CreateInBatches: %v", err)
	}
	if result.RowsAffected != 2 || users[0].ID == 0 || users[1].ID == 0 {
		t.Errorf("RowsAffected = %d, ids = %d %d", result.RowsAffected, users[0].ID, users[1].ID)
	}
	u, err := gorm.G[UIUser](db).Where("id = ?", users[1].ID).First(ctx)
	if err != nil || u.Name != "g2" {
		t.Errorf("G.First = %+v, %v", u, err)
	}
	if n, err := gorm.G[UIUser](db).Where("id = ?", users[0].ID).Delete(ctx); err != nil || n != 1 {
		t.Errorf("G.Delete = %d, %v", n, err)
	}
}
