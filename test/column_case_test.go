package surrealdb_test

import (
	"testing"

	"gorm.io/gorm"
)

type CaseProduct struct {
	gorm.Model
	Code  string
	Price int
}

// Raw conditions written with the Go spelling of a column (Code for `code`)
// match it, as unquoted identifiers do in SQL databases.
func TestRawConditionColumnCase(t *testing.T) {
	db := setupDB(t)
	m := db.Migrator()
	_ = m.DropTable(&CaseProduct{})
	if err := db.AutoMigrate(&CaseProduct{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = m.DropTable(&CaseProduct{}) })

	if err := db.Create(&[]CaseProduct{{Code: "a", Price: 1}, {Code: "b", Price: 2}}).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	var p CaseProduct
	if err := db.Where("Code = ?", "b").First(&p).Error; err != nil || p.Price != 2 {
		t.Fatalf("First Code = b: %+v, %v", p, err)
	}
	var ps []CaseProduct
	if err := db.Where("CODE IN ?", []string{"a", "b"}).Order("Price DESC").Find(&ps).Error; err != nil || len(ps) != 2 || ps[0].Code != "b" {
		t.Fatalf("Find CODE IN, Order Price: %+v, %v", ps, err)
	}
	if err := db.Model(&CaseProduct{}).Where("Code = ?", "a").UpdateColumn("price", gorm.Expr("Price + ?", 10)).Error; err != nil {
		t.Fatalf("update: %v", err)
	}
	var n int64
	if err := db.Model(&CaseProduct{}).Where("Price > ?", 10).Count(&n).Error; err != nil || n != 1 {
		t.Fatalf("Count Price > 10 = %d, %v", n, err)
	}
	var codes []string
	if err := db.Model(&CaseProduct{}).Where("Price = ?", 11).Pluck("code", &codes).Error; err != nil || len(codes) != 1 || codes[0] != "a" {
		t.Fatalf("Pluck: %v, %v", codes, err)
	}
	rows, err := db.Model(&CaseProduct{}).Where("Code = ?", "a").Rows()
	if err != nil {
		t.Fatalf("rows: %v", err)
	}
	count := 0
	for rows.Next() {
		count++
	}
	rows.Close()
	if count != 1 {
		t.Fatalf("Rows Code = a: %d rows", count)
	}
	if res := db.Where("Code = ?", "a").Delete(&CaseProduct{}); res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("delete: %d, %v", res.RowsAffected, res.Error)
	}
	if err := db.Where("Code = ?", "a").First(&CaseProduct{}).Error; err != gorm.ErrRecordNotFound {
		t.Fatalf("after delete: %v", err)
	}
}
