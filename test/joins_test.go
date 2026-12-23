package surrealdb_test

import (
	"sort"
	"strings"
	"testing"

	"gorm.io/gorm"
)

// JOIN emulation (join_emulate.go): association joins load the related row in
// the same query; raw SQL joins combine rows as SQL does.

type JNCompany struct {
	ID   uint
	Name string
}

type JNToy struct {
	gorm.Model
	Name      string
	OwnerID   string
	OwnerType string
}

type JNPet struct {
	gorm.Model
	Name   string
	UserID *uint
	Toy    JNToy `gorm:"polymorphic:Owner"`
}

type JNUser struct {
	gorm.Model
	Name      string
	CompanyID *uint
	Company   JNCompany
	ManagerID *uint
	Manager   *JNUser
	Pet       *JNPet  `gorm:"foreignKey:UserID"`
	Pets      []JNPet `gorm:"foreignKey:UserID"`
}

func setupJoinDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupDB(t)
	m := db.Migrator()
	_ = m.DropTable(&JNUser{}, &JNPet{}, &JNToy{}, &JNCompany{})
	if err := db.AutoMigrate(&JNCompany{}, &JNUser{}, &JNPet{}, &JNToy{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = m.DropTable(&JNUser{}, &JNPet{}, &JNToy{}, &JNCompany{}) })
	return db
}

// seedJoins: alice (company acme, manager bob of company corp, two pets, the
// first with a toy), bob (company corp, no pets), carol (nothing).
func seedJoins(t *testing.T, db *gorm.DB) (alice, bob, carol JNUser) {
	t.Helper()
	bob = JNUser{Name: "bob", Company: JNCompany{Name: "corp"}}
	if err := db.Create(&bob).Error; err != nil {
		t.Fatalf("create bob: %v", err)
	}
	alice = JNUser{Name: "alice", Company: JNCompany{Name: "acme"}, ManagerID: &bob.ID}
	if err := db.Create(&alice).Error; err != nil {
		t.Fatalf("create alice: %v", err)
	}
	pets := []JNPet{{Name: "rex", UserID: &alice.ID, Toy: JNToy{Name: "ball"}}, {Name: "tom", UserID: &alice.ID}}
	if err := db.Create(&pets).Error; err != nil {
		t.Fatalf("create pets: %v", err)
	}
	alice.Pets = pets
	carol = JNUser{Name: "carol"}
	if err := db.Create(&carol).Error; err != nil {
		t.Fatalf("create carol: %v", err)
	}
	return alice, bob, carol
}

func TestJoinsAssociation(t *testing.T) {
	db := setupJoinDB(t)
	alice, bob, _ := seedJoins(t, db)

	var got JNUser
	err := db.Joins("Company").Joins("Manager").Joins("Manager.Company").Joins("Pet", db.Where(&JNPet{Name: "rex"})).Joins("Pet.Toy").
		First(&got, "jn_users.name = ?", "alice").Error
	if err != nil {
		t.Fatalf("joins: %v", err)
	}
	if got.ID != alice.ID || got.Company.Name != "acme" || got.Company.ID != *alice.CompanyID {
		t.Errorf("company = %+v (user %d)", got.Company, got.ID)
	}
	if got.Manager == nil || got.Manager.ID != bob.ID || got.Manager.Company.Name != "corp" {
		t.Fatalf("manager = %+v", got.Manager)
	}
	if got.Pet == nil || got.Pet.Name != "rex" || got.Pet.Toy.Name != "ball" {
		t.Fatalf("pet = %+v", got.Pet)
	}

	// Left join without a match: nil pointer / zero struct; the row stays.
	var users []JNUser
	if err := db.Joins("Manager").Joins("Company").Order("jn_users.name").Find(&users).Error; err != nil || len(users) != 3 {
		t.Fatalf("left joins = %d users, %v", len(users), err)
	}
	if users[1].Name != "bob" || users[1].Manager != nil || users[2].Name != "carol" || users[2].Company.ID != 0 {
		t.Errorf("left joins: %+v / %+v", users[1], users[2])
	}

	// Inner join drops rows without the related record.
	var managed []JNUser
	if err := db.InnerJoins("Manager").Find(&managed).Error; err != nil || len(managed) != 1 || managed[0].Name != "alice" {
		t.Errorf("inner join = %+v, %v", managed, err)
	}
	var n int64
	if err := db.Model(&JNUser{}).InnerJoins("Company").Count(&n).Error; err != nil || n != 2 {
		t.Errorf("count with inner join = %d, %v", n, err)
	}

	// Conditions on the joined table, by its name.
	var byCompany JNUser
	if err := db.Joins("Company").Where("Company.name = ?", "corp").First(&byCompany).Error; err != nil || byCompany.Name != "bob" {
		t.Errorf("where on joined table = %+v, %v", byCompany, err)
	}

	// A soft-deleted related row is not joined.
	if err := db.Delete(&alice.Pets[0]).Error; err != nil {
		t.Fatal(err)
	}
	var again JNUser
	if err := db.Joins("Pet", db.Where(&JNPet{Name: "rex"})).First(&again, alice.ID).Error; err != nil || again.Pet != nil {
		t.Errorf("soft-deleted join = %+v, %v", again.Pet, err)
	}
}

func TestJoinsRawSQL(t *testing.T) {
	db := setupJoinDB(t)
	alice, _, _ := seedJoins(t, db)

	// INNER JOIN repeats the user once per pet, LEFT JOIN keeps users without.
	var inner []JNUser
	if err := db.Joins("INNER JOIN jn_pets ON jn_pets.user_id = jn_users.id").Find(&inner).Error; err != nil || len(inner) != 2 {
		t.Fatalf("inner join = %d rows, %v", len(inner), err)
	}
	var left []JNUser
	if err := db.Joins("LEFT JOIN jn_pets ON jn_pets.user_id = jn_users.id").Find(&left).Error; err != nil || len(left) != 4 {
		t.Fatalf("left join = %d rows, %v", len(left), err)
	}
	var filtered []JNUser
	if err := db.Joins("JOIN jn_pets p ON p.user_id = jn_users.id AND p.name = ?", "tom").Find(&filtered).Error; err != nil || len(filtered) != 1 || filtered[0].ID != alice.ID {
		t.Fatalf("join with condition = %+v, %v", filtered, err)
	}

	// Selected columns of both tables, scanned and found.
	type row struct {
		ID    uint
		PetID uint
		Name  string
	}
	var rows []row
	if err := db.Table("jn_users").Select("jn_users.id, jn_pets.id AS pet_id, jn_pets.name").
		Joins("LEFT JOIN jn_pets ON jn_pets.user_id = jn_users.id").Where("jn_users.name = ?", "alice").Scan(&rows).Error; err != nil || len(rows) != 2 {
		t.Fatalf("scan = %+v, %v", rows, err)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].PetID < rows[j].PetID })
	if rows[0].ID != alice.ID || rows[0].PetID != alice.Pets[0].ID || rows[0].Name != "rex" || rows[1].Name != "tom" {
		t.Errorf("scan rows = %+v", rows)
	}
	var found []row
	if err := db.Table("jn_users").Select("jn_users.id, jn_pets.id AS pet_id, jn_pets.name").
		Joins("JOIN jn_pets ON jn_pets.user_id = jn_users.id").Order("jn_pets.name DESC").Limit(1).Find(&found).Error; err != nil || len(found) != 1 || found[0].Name != "tom" {
		t.Errorf("find with order/limit = %+v, %v", found, err)
	}

	// The same column in two tables: the n-th one goes to the n-th field.
	type both struct {
		JNUser
		JNPet
	}
	var bs []both
	if err := db.Table("jn_users").Select("jn_users.*, jn_pets.*").Joins("JOIN jn_pets ON jn_pets.user_id = jn_users.id").Find(&bs).Error; err != nil || len(bs) != 2 {
		t.Fatalf("users.*, pets.* = %d, %v", len(bs), err)
	}
	for _, b := range bs {
		if b.JNUser.Name != "alice" || (b.JNPet.Name != "rex" && b.JNPet.Name != "tom") {
			t.Errorf("same column names: user %q pet %q", b.JNUser.Name, b.JNPet.Name)
		}
	}

	var count int64
	if err := db.Model(&JNUser{}).Joins("JOIN jn_pets ON jn_pets.user_id = jn_users.id").Count(&count).Error; err != nil || count != 2 {
		t.Errorf("count = %d, %v", count, err)
	}
}

func TestJoinsUnsupportedAndDryRun(t *testing.T) {
	db := setupJoinDB(t)
	var users []JNUser
	err := db.Joins("RIGHT JOIN jn_pets ON jn_pets.user_id = jn_users.id").Find(&users).Error
	if err == nil || !strings.Contains(err.Error(), "unsupported JOIN") {
		t.Errorf("RIGHT JOIN: err = %v", err)
	}
	err = db.Joins("LEFT JOIN jn_pets ON other.x = jn_users.id").Find(&users).Error
	if err == nil || !strings.Contains(err.Error(), "unknown table") {
		t.Errorf("unknown table: err = %v", err)
	}
	sql := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
		return tx.Joins("Company").Joins("LEFT JOIN jn_pets ON jn_pets.user_id = jn_users.id").Find(&users)
	})
	if !strings.Contains(sql, "LEFT JOIN `jn_companies` `Company`") || !strings.Contains(sql, "LEFT JOIN jn_pets ON") {
		t.Errorf("ToSQL = %s", sql)
	}
}
