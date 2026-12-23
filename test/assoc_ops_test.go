package surrealdb_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
)

// Association operations that GORM expresses with SQL SurrealDB does not have
// (EXISTS subqueries, row-value IN, composite keys) or that rely on SQL
// semantics (NULL columns, lock waits). See exists_rewrite.go,
// assoc_rewrite.go and tx_retry.go.

type AOUser struct {
	gorm.Model
	Name      string
	CompanyID *uint
	Company   *AOCompany
	Langs     []AOLang `gorm:"many2many:ao_user_langs"`
	Toys      []AOToy  `gorm:"polymorphic:Owner"`
}

type AOCompany struct {
	ID   uint
	Name string
}

type AOLang struct {
	Code string `gorm:"primaryKey"`
	Name string
}

type AOToy struct {
	gorm.Model
	Name      string
	OwnerID   string
	OwnerType string
}

// AOUserLang is the join table of AOUser.Langs.
type AOUserLang struct {
	AOUserID   uint   `gorm:"primaryKey"`
	AOLangCode string `gorm:"primaryKey"`
}

func (AOUserLang) TableName() string { return "ao_user_langs" }

// AOBlog / AOTag: composite primary keys that include `id` (record ids
// ao_blogs:[1, 'ZH']), with an auto-increment id part.
type AOBlog struct {
	ID     uint   `gorm:"primaryKey"`
	Locale string `gorm:"primaryKey"`
	Title  string
	Tags   []AOTag `gorm:"many2many:ao_blog_tags"`
}

type AOTag struct {
	ID     uint   `gorm:"primaryKey"`
	Locale string `gorm:"primaryKey"`
	Value  string
}

// AOPerson / AOAddress with a custom join model that soft-deletes.
type AOPerson struct {
	ID        uint
	Name      string
	Addresses []AOAddress `gorm:"many2many:ao_person_addresses"`
}

type AOAddress struct {
	ID   uint
	Name string
}

type AOPersonAddress struct {
	AOPersonID  uint `gorm:"primaryKey"`
	AOAddressID uint `gorm:"primaryKey"`
	DeletedAt   gorm.DeletedAt
}

var aoModels = []interface{}{&AOUser{}, &AOCompany{}, &AOLang{}, &AOToy{}, &AOBlog{}, &AOTag{}, &AOPerson{}, &AOAddress{}}
var aoJoinTables = []interface{}{"ao_user_langs", "ao_blog_tags", "ao_person_addresses"}

func setupAODB(t *testing.T, withTx bool) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(surrealdb.Open(testDSN()), &gorm.Config{
		SkipDefaultTransaction: !withTx,
		Logger:                 logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	all := append(append([]interface{}{}, aoJoinTables...), aoModels...)
	m := db.Migrator()
	if err := m.DropTable(all...); err != nil {
		t.Fatalf("drop: %v", err)
	}
	if err := db.SetupJoinTable(&AOPerson{}, "Addresses", &AOPersonAddress{}); err != nil {
		t.Fatalf("setup join table: %v", err)
	}
	if err := db.AutoMigrate(aoModels...); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = m.DropTable(all...) })
	return db
}

// EXISTS (correlated subquery) in an UPDATE and a DELETE, nested, and NOT
// EXISTS — the SQL GORM's generics association API (Set + clause.Association)
// builds for many2many relationships.
func TestAssocExistsSubquery(t *testing.T) {
	db := setupAODB(t, false)
	u := AOUser{Name: "u", Langs: []AOLang{{Code: "es", Name: "es"}, {Code: "de", Name: "de"}}}
	other := AOUser{Name: "o", Langs: []AOLang{{Code: "fr", Name: "fr"}}}
	if err := db.Create(&u).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.Create(&other).Error; err != nil {
		t.Fatalf("create: %v", err)
	}

	res := db.Model(&AOLang{}).
		Where("code = ? AND EXISTS (SELECT 1 FROM ao_user_langs WHERE ao_user_langs.ao_lang_code = ao_langs.code AND EXISTS (SELECT 1 FROM ao_users WHERE ao_users.id = ao_user_langs.ao_user_id AND ao_users.name = ?))", "es", "u").
		Update("name", "Espanol")
	if res.Error != nil || res.RowsAffected != 1 {
		t.Fatalf("update with EXISTS: rows %d, %v", res.RowsAffected, res.Error)
	}
	var es AOLang
	if err := db.First(&es, "code = ?", "es").Error; err != nil || es.Name != "Espanol" {
		t.Fatalf("es = %+v, %v", es, err)
	}

	var without []AOLang
	if err := db.Where("NOT EXISTS (SELECT 1 FROM ao_user_langs WHERE ao_user_langs.ao_lang_code = ao_langs.code AND ao_user_langs.ao_user_id = ?)", u.ID).Order("code").Find(&without).Error; err != nil {
		t.Fatalf("NOT EXISTS: %v", err)
	}
	if len(without) != 1 || without[0].Code != "fr" {
		t.Errorf("NOT EXISTS = %+v", without)
	}

	// Two correlations: falls back to $parent.
	var both []AOLang
	if err := db.Where("EXISTS (SELECT 1 FROM ao_user_langs WHERE ao_user_langs.ao_lang_code = ao_langs.code AND ao_user_langs.ao_lang_code = ao_langs.name)").Order("code").Find(&both).Error; err != nil {
		t.Fatalf("EXISTS with two correlations: %v", err)
	}
	if len(both) != 2 { // de and fr (code = name); es is now named Espanol
		t.Errorf("EXISTS with two correlations = %+v", both)
	}

	// The join-table DELETE of OpUnlink / OpDelete.
	if err := db.Where("EXISTS (SELECT 1 FROM ao_users WHERE ao_users.id = ao_user_langs.ao_user_id AND ao_users.name = ?)", "u").Delete(&AOUserLang{}).Error; err != nil {
		t.Fatalf("delete with EXISTS: %v", err)
	}
	if n := db.Model(&u).Association("Langs").Count(); n != 0 {
		t.Errorf("u langs after delete = %d, want 0", n)
	}
	if n := db.Model(&other).Association("Langs").Count(); n != 1 {
		t.Errorf("other langs after delete = %d, want 1", n)
	}
}

// A foreign key cleared by an unlink is unset (NONE) in SurrealDB; reloading
// into the same struct must clear the field, as a SQL NULL would. A Find with
// no rows empties a non-empty slice.
func TestAssocReloadClearsUnsetFields(t *testing.T) {
	db := setupAODB(t, false)
	u := AOUser{Name: "u", Company: &AOCompany{Name: "c"}}
	if err := db.Create(&u).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if u.CompanyID == nil {
		t.Fatalf("company id not set")
	}
	if err := db.Model(&AOUser{}).Where("id = ?", u.ID).Update("company_id", nil).Error; err != nil {
		t.Fatalf("unlink: %v", err)
	}
	if err := db.First(&u, u.ID).Error; err != nil {
		t.Fatalf("reload: %v", err)
	}
	if u.CompanyID != nil {
		t.Errorf("CompanyID after reload = %v, want nil", *u.CompanyID)
	}

	users := []AOUser{{Name: "stale"}}
	if err := db.Where("name = ?", "nobody").Find(&users).Error; err != nil {
		t.Fatalf("find: %v", err)
	}
	if len(users) != 0 {
		t.Errorf("Find with no rows left %d stale element(s)", len(users))
	}
}

// A polymorphic owner id is a Go string ("7"): `owner_id IN (SELECT id FROM
// owners …)` must compare it with the owners' keys as strings.
func TestAssocStringKeyInSubquery(t *testing.T) {
	db := setupAODB(t, false)
	u := AOUser{Name: "u", Toys: []AOToy{{Name: "a"}, {Name: "b"}}}
	if err := db.Create(&u).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	res := db.Model(&AOToy{}).Where("owner_id IN (?)", db.Model(&AOUser{}).Select("id").Where("name = ?", "u")).Update("name", "renamed")
	if res.Error != nil || res.RowsAffected != 2 {
		t.Fatalf("update toys: rows %d, %v", res.RowsAffected, res.Error)
	}
}

// A custom join model with soft delete (SetupJoinTable): the join model's
// deleted_at filter belongs to the join-table subquery.
func TestAssocCustomJoinTableSoftDelete(t *testing.T) {
	db := setupAODB(t, false)
	p := AOPerson{Name: "p", Addresses: []AOAddress{{Name: "a1"}, {Name: "a2"}}}
	if err := db.Create(&p).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := db.Model(&p).Association("Addresses").Delete(&p.Addresses[0]); err != nil {
		t.Fatalf("delete: %v", err)
	}
	var left []AOAddress
	if err := db.Model(&p).Association("Addresses").Find(&left); err != nil || len(left) != 1 {
		t.Fatalf("find after soft delete = %d, %v", len(left), err)
	}
	if n := db.Unscoped().Model(&p).Association("Addresses").Count(); n != 2 {
		t.Errorf("unscoped count = %d, want 2", n)
	}
}

// Composite primary key that includes `id`: the id part is allocated from the
// table's sequence, `id` reads back as that part, and many2many association
// queries compare both key columns.
func TestAssocCompositeKeyWithID(t *testing.T) {
	db := setupAODB(t, false)
	blog := AOBlog{Locale: "ZH", Title: "zh", Tags: []AOTag{{Locale: "ZH", Value: "t1"}, {Locale: "ZH", Value: "t2"}}}
	if err := db.Create(&blog).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if blog.ID == 0 || blog.Tags[0].ID == 0 || blog.Tags[0].ID == blog.Tags[1].ID {
		t.Fatalf("ids not allocated: blog %d, tags %d %d", blog.ID, blog.Tags[0].ID, blog.Tags[1].ID)
	}
	en := AOBlog{ID: blog.ID, Locale: "EN", Title: "en"}
	if err := db.Create(&en).Error; err != nil {
		t.Fatalf("create same id, other locale: %v", err)
	}

	var got AOBlog
	if err := db.Where("id = ? AND locale = ?", blog.ID, "EN").First(&got).Error; err != nil || got.ID != blog.ID || got.Title != "en" {
		t.Fatalf("first by composite key = %+v, %v", got, err)
	}

	if err := db.Model(&blog).Association("Tags").Append(&AOTag{Locale: "ZH", Value: "t3"}); err != nil {
		t.Fatalf("append: %v", err)
	}
	if n := db.Model(&blog).Association("Tags").Count(); n != 3 {
		t.Errorf("zh tags = %d, want 3", n)
	}
	if n := db.Model(&en).Association("Tags").Count(); n != 0 {
		t.Errorf("en tags = %d, want 0", n)
	}
	var tags []AOTag
	if err := db.Model(&blog).Association("Tags").Find(&tags); err != nil || len(tags) != 3 {
		t.Fatalf("find tags = %d, %v", len(tags), err)
	}
	var pre AOBlog
	if err := db.Preload("Tags").Where("id = ? AND locale = ?", blog.ID, "ZH").First(&pre).Error; err != nil || len(pre.Tags) != 3 {
		t.Fatalf("preload = %d tags, %v", len(pre.Tags), err)
	}
	if err := db.Model(&blog).Association("Tags").Delete(&tags[0]); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if n := db.Model(&blog).Association("Tags").Count(); n != 2 {
		t.Errorf("zh tags after delete = %d, want 2", n)
	}
}

// Concurrent appends to one owner: each runs in the driver's default
// transaction and they all write the owner's updated_at, so SurrealDB rejects
// all but one at commit ("can be retried"); the driver retries them.
func TestAssocConcurrentAppendRetried(t *testing.T) {
	db := setupAODB(t, true)
	u := AOUser{Name: "u"}
	if err := db.Create(&u).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	const n = 5
	var wg sync.WaitGroup
	errs := make(chan error, n)
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			owner := u
			errs <- db.Model(&owner).Association("Langs").Append(&AOLang{Code: fmt.Sprintf("c%d", i), Name: "x"})
		}(i)
	}
	time.Sleep(10 * time.Millisecond)
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("append: %v", err)
		}
	}
	if got := db.Model(&u).Association("Langs").Count(); got != n {
		t.Errorf("langs = %d, want %d", got, n)
	}
}
