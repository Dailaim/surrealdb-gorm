package surrealdb_test

import (
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
)

// Scalar subqueries (subquery_rewrite.go): a parenthesised SELECT of one
// expression used as a value reads its single value, not an array of rows.

type SQCompany struct {
	ID   uint
	Name string
}

type SQUser struct {
	gorm.Model
	Name      string
	Age       int
	CompanyID uint
}

func setupSQDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(surrealdb.Open(testDSN()), &gorm.Config{
		SkipDefaultTransaction: true,
		Logger:                 logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	m := db.Migrator()
	if err := m.DropTable(&SQUser{}, &SQCompany{}); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if err := db.AutoMigrate(&SQCompany{}, &SQUser{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = m.DropTable(&SQUser{}, &SQCompany{}) })
	return db
}

func TestScalarSubqueryOperand(t *testing.T) {
	db := setupSQDB(t)
	users := []SQUser{{Name: "a", Age: 10}, {Name: "b", Age: 20}, {Name: "c", Age: 30}, {Name: "d", Age: 40}}
	if err := db.Create(&users).Error; err != nil {
		t.Fatalf("create: %v", err)
	}

	var found []SQUser
	avg := db.Model(&SQUser{}).Select("AVG(age)")
	if err := db.Where("age >= (?)", avg).Order("age").Find(&found).Error; err != nil {
		t.Fatalf("avg operand: %v", err)
	}
	if len(found) != 2 || found[0].Name != "c" {
		t.Errorf("age >= avg: got %+v, want c and d", found)
	}

	found = nil
	if err := db.Where("(?) > age * 2", db.Model(&SQUser{}).Select("MAX(age)")).Order("age").Find(&found).Error; err != nil {
		t.Fatalf("max left operand: %v", err)
	}
	if len(found) != 1 || found[0].Name != "a" {
		t.Errorf("max > age*2: got %+v, want a", found)
	}

	found = nil
	if err := db.Where("name = (?)", db.Model(&SQUser{}).Select("name").Where("age = ?", 20)).Find(&found).Error; err != nil {
		t.Fatalf("plain column operand: %v", err)
	}
	if len(found) != 1 || found[0].Name != "b" {
		t.Errorf("name = (SELECT name …): got %+v, want b", found)
	}

	// No row: compares like NULL, nothing matches.
	found = nil
	if err := db.Where("age > (?)", db.Model(&SQUser{}).Select("AVG(age)").Where("name = ?", "zz")).Find(&found).Error; err != nil {
		t.Fatalf("empty subquery: %v", err)
	}
	if len(found) != 0 {
		t.Errorf("age > (empty): got %d rows, want 0", len(found))
	}

	// HAVING with a scalar subquery (HAVING is emulated with an outer WHERE).
	type group struct{ Name string }
	var groups []group
	if err := db.Model(&SQUser{}).Select("name, AVG(age) AS avgage").Group("name").
		Having("AVG(age) > (?)", db.Model(&SQUser{}).Select("AVG(age)")).Find(&groups).Error; err != nil {
		t.Fatalf("having: %v", err)
	}
	if len(groups) != 2 {
		t.Errorf("having avg > (avg): got %d groups, want 2", len(groups))
	}
}

func TestScalarSubqueryCorrelatedUpdate(t *testing.T) {
	db := setupSQDB(t)
	c1, c2 := SQCompany{Name: "acme"}, SQCompany{Name: "globex"}
	if err := db.Create(&c1).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.Create(&c2).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	u1 := SQUser{Name: "u1", CompanyID: c1.ID}
	u2 := SQUser{Name: "u2", CompanyID: c2.ID}
	if err := db.Create(&u1).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.Create(&u2).Error; err != nil {
		t.Fatalf("create: %v", err)
	}

	// One record, Model + Update.
	sub := db.Model(&SQCompany{}).Select("name").Where("sq_companies.id = sq_users.company_id")
	if err := db.Model(&u1).Update("name", sub).Error; err != nil {
		t.Fatalf("update one: %v", err)
	}
	var got SQUser
	if err := db.First(&got, u1.ID).Error; err != nil || got.Name != "acme" {
		t.Fatalf("u1.name = %q (%v), want acme", got.Name, err)
	}

	// Every record, each from its own company.
	sub = db.Table("sq_companies").Select("name").Where("sq_companies.id = sq_users.company_id")
	if err := db.Table("sq_users").Where("1 = 1").Update("name", sub).Error; err != nil {
		t.Fatalf("update all: %v", err)
	}
	var all []SQUser
	if err := db.Order("id").Find(&all).Error; err != nil {
		t.Fatalf("find: %v", err)
	}
	if len(all) != 2 || all[0].Name != "acme" || all[1].Name != "globex" {
		t.Errorf("after correlated update: %+v", all)
	}

	// Correlated scalar in a WHERE: users whose name is their company's name.
	var matched []SQUser
	if err := db.Where("name = (?)", db.Table("sq_companies").Select("name").Where("sq_companies.id = sq_users.company_id")).
		Find(&matched).Error; err != nil {
		t.Fatalf("correlated where: %v", err)
	}
	if len(matched) != 2 {
		t.Errorf("correlated where: got %d, want 2", len(matched))
	}
}
