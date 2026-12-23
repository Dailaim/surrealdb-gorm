package surrealdb_test

import (
	"errors"
	"strings"
	"testing"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type FkCompany struct {
	ID   uint
	Name string
}

type FkEmployee struct {
	ID        uint
	Name      string
	CompanyID *uint
	Company   *FkCompany
}

type FkParent struct {
	ID       uint
	Code     uint         `gorm:"uniqueIndex"`
	Children []FkChild    `gorm:"foreignKey:ParentCode;references:Code;constraint:OnUpdate:CASCADE,OnDelete:CASCADE"`
	Nullable []FkNullable `gorm:"foreignKey:ParentID;constraint:OnDelete:SET NULL"`
	Guarded  []FkGuarded  `gorm:"foreignKey:ParentID;constraint:OnDelete:RESTRICT"`
}

type FkChild struct {
	ID         uint
	ParentCode uint
}

type FkNullable struct {
	ID       uint
	ParentID *uint
}

type FkGuarded struct {
	ID       uint
	ParentID uint
}

func dropFkTables(db *gorm.DB) {
	_ = db.Migrator().DropTable(&FkEmployee{}, &FkCompany{}, &FkChild{}, &FkNullable{}, &FkGuarded{}, &FkParent{}, "fk_employees_renamed")
}

// TestForeignKeyBelongsTo: a belongs-to foreign key must reference an existing
// row (ErrForeignKeyViolation / gorm.ErrForeignKeyViolated); NULL skips the
// check, like SQL.
func TestForeignKeyBelongsTo(t *testing.T) {
	db := setupDB(t)
	dropFkTables(db)
	t.Cleanup(func() { dropFkTables(db) })
	require.NoError(t, db.AutoMigrate(&FkEmployee{}))

	m := db.Migrator()
	require.True(t, m.HasConstraint(&FkEmployee{}, "Company"))
	require.True(t, m.HasConstraint(&FkEmployee{}, "fk_fk_employees_company"))
	require.True(t, m.HasConstraint("fk_employees", "fk_fk_employees_company"))

	c := FkCompany{Name: "acme"}
	require.NoError(t, db.Create(&c).Error)
	require.NoError(t, db.Create(&FkEmployee{Name: "ok", CompanyID: &c.ID}).Error)
	require.NoError(t, db.Create(&FkEmployee{Name: "no company"}).Error)

	missing := c.ID + 1000
	err := db.Create(&FkEmployee{Name: "bad", CompanyID: &missing}).Error
	require.Error(t, err)
	require.True(t, errors.Is(err, surrealdb.ErrForeignKeyViolation), "%v", err)
	require.True(t, errors.Is(err, gorm.ErrForeignKeyViolated), "%v", err)

	// Changing the key to a missing row fails too; the row stays unchanged.
	var e FkEmployee
	require.NoError(t, db.First(&e, "name = ?", "ok").Error)
	require.Error(t, db.Model(&e).Update("company_id", missing).Error)
	require.NoError(t, db.First(&e, e.ID).Error)
	require.Equal(t, c.ID, *e.CompanyID)
	// Other columns can still change.
	require.NoError(t, db.Model(&e).Update("name", "renamed").Error)

	// Drop / create / has by relationship name.
	require.NoError(t, m.DropConstraint(&FkEmployee{}, "Company"))
	require.False(t, m.HasConstraint(&FkEmployee{}, "Company"))
	require.NoError(t, db.Create(&FkEmployee{Name: "unchecked", CompanyID: &missing}).Error)
	require.NoError(t, m.CreateConstraint(&FkEmployee{}, "Company"))
	require.True(t, m.HasConstraint(&FkEmployee{}, "Company"))

	// Disabled by the GORM option.
	require.NoError(t, m.DropTable(&FkEmployee{}))
	tx := db.Session(&gorm.Session{})
	tx.Config.DisableForeignKeyConstraintWhenMigrating = true
	defer func() { tx.Config.DisableForeignKeyConstraintWhenMigrating = false }()
	require.NoError(t, tx.AutoMigrate(&FkEmployee{}))
	require.False(t, m.HasConstraint(&FkEmployee{}, "Company"))
}

// TestForeignKeyActions: OnDelete CASCADE / SET NULL / RESTRICT and OnUpdate
// CASCADE of a non-id referenced column.
func TestForeignKeyActions(t *testing.T) {
	db := setupDB(t)
	dropFkTables(db)
	t.Cleanup(func() { dropFkTables(db) })
	require.NoError(t, db.AutoMigrate(&FkParent{}, &FkChild{}, &FkNullable{}, &FkGuarded{}))

	p := FkParent{Code: 1, Children: []FkChild{{}, {}}, Nullable: []FkNullable{{}}}
	require.NoError(t, db.Create(&p).Error)

	// ON UPDATE CASCADE follows the referenced column.
	require.NoError(t, db.Model(&p).Update("code", 7).Error)
	var codes []uint
	require.NoError(t, db.Model(&FkChild{}).Order("id").Pluck("parent_code", &codes).Error)
	require.Equal(t, []uint{7, 7}, codes)

	// RESTRICT refuses to delete a referenced row.
	g := FkGuarded{ParentID: p.ID}
	require.NoError(t, db.Create(&g).Error)
	err := db.Delete(&p).Error
	require.Error(t, err)
	require.True(t, errors.Is(err, surrealdb.ErrForeignKeyViolation), "%v", err)
	require.NoError(t, db.Delete(&g).Error)

	// CASCADE deletes the children, SET NULL clears the key.
	require.NoError(t, db.Delete(&p).Error)
	var n int64
	require.NoError(t, db.Model(&FkChild{}).Count(&n).Error)
	require.Zero(t, n)
	var nul FkNullable
	require.NoError(t, db.First(&nul).Error)
	require.Nil(t, nul.ParentID)

	// Dropping the child table removes the action event on the parent, so
	// deleting parents keeps working.
	require.NoError(t, db.Migrator().DropTable(&FkChild{}))
	p2 := FkParent{Code: 2}
	require.NoError(t, db.Create(&p2).Error)
	require.NoError(t, db.Delete(&p2).Error)
}

// TestRenameTable: records keep their ids, the id sequence continues, and a
// foreign key that refers to the table follows it.
func TestRenameTable(t *testing.T) {
	db := setupDB(t)
	dropFkTables(db)
	t.Cleanup(func() { dropFkTables(db) })
	require.NoError(t, db.AutoMigrate(&FkEmployee{}))

	c := FkCompany{Name: "acme"}
	require.NoError(t, db.Create(&c).Error)
	e1 := FkEmployee{Name: "a", CompanyID: &c.ID}
	require.NoError(t, db.Create(&e1).Error)

	m := db.Migrator()
	require.NoError(t, m.RenameTable(&FkEmployee{}, "fk_employees_renamed"))
	require.False(t, m.HasTable(&FkEmployee{}))
	require.True(t, m.HasTable("fk_employees_renamed"))
	require.True(t, m.HasConstraint("fk_employees_renamed", "fk_fk_employees_company"))

	var got FkEmployee
	require.NoError(t, db.Table("fk_employees_renamed").First(&got, e1.ID).Error)
	require.Equal(t, "a", got.Name)

	e2 := FkEmployee{Name: "b", CompanyID: &c.ID}
	require.NoError(t, db.Table("fk_employees_renamed").Create(&e2).Error)
	require.Greater(t, e2.ID, e1.ID)
	missing := c.ID + 1000
	require.Error(t, db.Table("fk_employees_renamed").Create(&FkEmployee{Name: "x", CompanyID: &missing}).Error)

	require.Error(t, m.RenameTable("no_such_table", "whatever"))
}

type ViewUser struct {
	gorm.Model
	Name string
	Age  int
}

// TestCreateView: a view over one table (soft-deleted rows excluded) is
// filled at definition and kept up to date; JOINs are refused.
func TestCreateView(t *testing.T) {
	db := setupDB(t)
	m := db.Migrator()
	_ = m.DropView("view_adults")
	require.NoError(t, m.DropTable(&ViewUser{}))
	t.Cleanup(func() { _ = m.DropView("view_adults"); _ = m.DropTable(&ViewUser{}) })
	require.NoError(t, db.AutoMigrate(&ViewUser{}))

	users := []ViewUser{{Name: "a", Age: 30}, {Name: "b", Age: 10}, {Name: "c", Age: 40}}
	require.NoError(t, db.Create(&users).Error)
	require.NoError(t, db.Delete(&users[2]).Error)

	require.ErrorIs(t, m.CreateView("view_adults", gorm.ViewOption{}), gorm.ErrSubQueryRequired)
	q := db.Model(&ViewUser{}).Select("name", "age").Where("age > ?", 20)
	require.NoError(t, m.CreateView("view_adults", gorm.ViewOption{Query: q}))
	require.Error(t, m.CreateView("view_adults", gorm.ViewOption{Query: q}), "exists already")
	require.NoError(t, m.CreateView("view_adults", gorm.ViewOption{Query: q, Replace: true}))

	var names []string
	require.NoError(t, db.Table("view_adults").Order("name").Pluck("name", &names).Error)
	require.Equal(t, []string{"a"}, names)
	require.NoError(t, db.Create(&ViewUser{Name: "d", Age: 50}).Error)
	require.NoError(t, db.Table("view_adults").Order("name").Pluck("name", &names).Error)
	require.Equal(t, []string{"a", "d"}, names)

	join := db.Model(&ViewUser{}).Joins("JOIN pets ON pets.user_id = view_users.id")
	require.Error(t, m.CreateView("view_join", gorm.ViewOption{Query: join}))

	require.Error(t, m.DropView("view_users"), "a table is not a view")
	require.NoError(t, m.DropView("view_adults"))
	require.False(t, m.HasTable("view_adults"))
	require.NoError(t, m.DropView("view_adults"), "missing view")
}

type SizedColumn struct {
	ID     uint
	Name   string `gorm:"size:5"`
	Code   string `gorm:"type:varchar(3);not null"`
	Tag    string `gorm:"uniqueIndex"`
	Serial string `gorm:"unique"`
}

// TestColumnLengthAndUnique: `size:` / varchar(n) are enforced and reported
// as the column length; Unique() is true for a `unique` constraint only.
func TestColumnLengthAndUnique(t *testing.T) {
	db := setupDB(t)
	m := db.Migrator()
	require.NoError(t, m.DropTable(&SizedColumn{}))
	t.Cleanup(func() { _ = m.DropTable(&SizedColumn{}) })
	require.NoError(t, db.AutoMigrate(&SizedColumn{}))

	cols, err := m.ColumnTypes(&SizedColumn{})
	require.NoError(t, err)
	byName := map[string]gorm.ColumnType{}
	for _, c := range cols {
		byName[c.Name()] = c
	}
	n, ok := byName["name"].Length()
	require.True(t, ok)
	require.EqualValues(t, 5, n)
	n, ok = byName["code"].Length()
	require.True(t, ok)
	require.EqualValues(t, 3, n)
	_, ok = byName["tag"].Length()
	require.False(t, ok)
	u, _ := byName["tag"].Unique()
	require.False(t, u, "a unique index is not a unique constraint")
	u, _ = byName["serial"].Unique()
	require.True(t, u)

	require.NoError(t, db.Create(&SizedColumn{Name: "abcde", Code: "abc", Tag: "t1", Serial: "s1"}).Error)
	require.NoError(t, db.Create(&SizedColumn{Code: "x", Tag: "t2", Serial: "s2"}).Error)
	err = db.Create(&SizedColumn{Name: "abcdef", Code: "abc", Tag: "t3", Serial: "s3"}).Error
	require.ErrorIs(t, err, surrealdb.ErrSchemaViolation)
	require.Error(t, db.Create(&SizedColumn{Code: "abcd", Tag: "t4", Serial: "s4"}).Error)

	idxs, err := m.GetIndexes(&SizedColumn{})
	require.NoError(t, err)
	var names []string
	for _, idx := range idxs {
		names = append(names, idx.Name())
		if strings.HasPrefix(idx.Name(), "idx_") || strings.HasPrefix(idx.Name(), "uni_") {
			require.Empty(t, idx.Option())
		}
	}
	require.ElementsMatch(t, []string{"idx_sized_columns_tag", "uni_sized_columns_serial"}, names)

	// Dropping `unique` from the model drops the constraint index.
	type SizedColumn2 struct {
		ID     uint
		Serial string
	}
	require.NoError(t, db.Table("sized_columns").AutoMigrate(&SizedColumn2{}))
	require.False(t, m.HasIndex(&SizedColumn{}, "uni_sized_columns_serial"))
	require.False(t, m.HasConstraint(&SizedColumn{}, "uni_sized_columns_serial"))
}
