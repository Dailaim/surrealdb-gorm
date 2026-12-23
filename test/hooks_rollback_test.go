package surrealdb_test

import (
	"errors"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/dailaim/surrealdb-gorm/v2"
)

// HookItem has lifecycle hooks but no relationships.
type HookItem struct {
	gorm.Model
	Code string
	Hits int
}

func (h *HookItem) AfterCreate(tx *gorm.DB) error {
	// A write made by the hook, rolled back with the create below.
	return tx.Model(h).UpdateColumn("hits", 1).Error
}

func (h *HookItem) AfterSave(*gorm.DB) error {
	if h.Code == "after_save_error" {
		return errors.New("can't save")
	}
	return nil
}

func (h *HookItem) AfterDelete(*gorm.DB) error {
	if h.Code == "after_delete_error" {
		return errors.New("can't delete")
	}
	return nil
}

// A hook error rolls back the statement (GORM's default transaction), also
// for a model without relationships.
func TestHookErrorRollsBack(t *testing.T) {
	db, err := gorm.Open(surrealdb.Open(testDSN()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	m := db.Migrator()
	_ = m.DropTable(&HookItem{})
	if err := db.AutoMigrate(&HookItem{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = m.DropTable(&HookItem{}) })

	if err := db.Save(&HookItem{Code: "after_save_error"}).Error; err == nil {
		t.Fatalf("AfterSave error not returned")
	}
	var n int64
	if err := db.Model(&HookItem{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("after AfterSave error: %d records, %v", n, err)
	}

	item := HookItem{Code: "after_delete_error"}
	if err := db.Create(&item).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.Delete(&item).Error; err == nil {
		t.Fatalf("AfterDelete error not returned")
	}
	if err := db.First(&HookItem{}, "code = ?", "after_delete_error").Error; err != nil {
		t.Fatalf("record deleted despite AfterDelete error: %v", err)
	}
}
