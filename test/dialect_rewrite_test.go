package surrealdb_test

import (
	"errors"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
)

// SQL dialect features translated to SurrealQL (dialect_rewrite.go): table
// aliases, FROM (subquery) aliases, CASE WHEN, COALESCE, schema-qualified
// tables, raw INSERT into an integer-keyed table.

type DRUser struct {
	gorm.Model
	Name string
	Age  int
	Toys []DRToy
}

type DRToy struct {
	gorm.Model
	Name     string
	DRUserID uint
}

func setupDRUsers(t *testing.T) (*gorm.DB, []DRUser) {
	t.Helper()
	db := setupDB(t)
	require.NoError(t, db.Migrator().DropTable(&DRUser{}, &DRToy{}))
	require.NoError(t, db.AutoMigrate(&DRUser{}, &DRToy{}))
	users := []DRUser{
		{Name: "dr1", Age: 10, Toys: []DRToy{{Name: "t1"}}},
		{Name: "dr2", Age: 20},
		{Name: "dr3", Age: 30, Toys: []DRToy{{Name: "t3"}}},
	}
	require.NoError(t, db.Create(&users).Error)
	return db, users
}

func TestDialectTableAlias(t *testing.T) {
	db, users := setupDRUsers(t)

	var u DRUser
	require.NoError(t, db.Table("dr_users as u").Where("u.name = ?", "dr2").First(&u).Error)
	require.Equal(t, users[1].ID, u.ID)

	// The alias must not leak into record ids: u.id = 3 is dr_users:3.
	u = DRUser{}
	require.NoError(t, db.Table("dr_users AS u").Where("u.id = ?", users[2].ID).Select("u.*").Find(&u).Error)
	require.Equal(t, "dr3", u.Name)

	var age int
	require.NoError(t, db.Table("dr_users u").Where("u.name = ?", "dr3").Select("age").Row().Scan(&age))
	require.Equal(t, 30, age)

	// FindInBatches + Save through the aliased table.
	var batch []DRUser
	total := 0
	require.NoError(t, db.Table("dr_users as u").Where("u.age >= ?", 10).FindInBatches(&batch, 2, func(tx *gorm.DB, _ int) error {
		total += len(batch)
		for i := range batch {
			batch[i].Age++
		}
		return tx.Save(batch).Error
	}).Error)
	require.Equal(t, 3, total)
	var n int64
	require.NoError(t, db.Model(&DRUser{}).Where("age IN ?", []int{11, 21, 31}).Count(&n).Error)
	require.EqualValues(t, 3, n)

	// Preload with an aliased table.
	var withToys []DRUser
	require.NoError(t, db.Preload("Toys", func(tx *gorm.DB) *gorm.DB {
		return tx.Table("dr_toys AS a").Select("a.*")
	}).Order("id").Find(&withToys).Error)
	require.Len(t, withToys, 3)
	require.Len(t, withToys[0].Toys, 1)
	require.Equal(t, "t1", withToys[0].Toys[0].Name)

	// Last by id (direct record access drops ORDER BY id DESC).
	var last DRUser
	require.NoError(t, db.Where("id = ?", users[0].ID).Last(&last).Error)
	require.Equal(t, "dr1", last.Name)
}

func TestDialectFromSubquery(t *testing.T) {
	db, _ := setupDRUsers(t)

	var count int64
	require.NoError(t, db.Raw("select count(*) from (?) tmp where 1 = ?",
		db.Raw("select name from dr_users where age >= ?", 20), 1).Scan(&count).Error)
	require.EqualValues(t, 2, count)

	require.NoError(t, db.Raw("select count(*) from (?) tmp",
		db.Table("dr_users").Select("name").Where("age >= ?", 10).Group("name")).Count(&count).Error)
	require.EqualValues(t, 3, count)

	var names []string
	require.NoError(t, db.Table("(?) as u", db.Model(&DRUser{}).Select("name", "age")).
		Where("u.age > ?", 15).Order("u.name").Pluck("name", &names).Error)
	require.Equal(t, []string{"dr2", "dr3"}, names)

	// A FROM list of several aliased sources is an SQL cross join.
	err := db.Table("(?) as u, (?) as p", db.Model(&DRUser{}).Select("name"), db.Model(&DRToy{}).Select("name")).
		Find(&[]DRUser{}).Error
	require.True(t, errors.Is(err, surrealdb.ErrUnsupportedSQL), "got %v", err)
}

func TestDialectCaseAndCoalesce(t *testing.T) {
	db, _ := setupDRUsers(t)

	var users []DRUser
	var n int64
	require.NoError(t, db.Model(&DRUser{}).Where("name IN ?", []string{"dr1", "dr2", "dr3"}).
		Select("(CASE WHEN name = ? THEN ? WHEN age > ? THEN ? ELSE ? END) as name, age", "dr1", "first", 25, "old", "other").
		Count(&n).Find(&users).Error)
	require.EqualValues(t, 3, n)
	got := []string{users[0].Name, users[1].Name, users[2].Name}
	sort.Strings(got)
	require.Equal(t, []string{"first", "old", "other"}, got)

	var buckets []struct{ Bucket int }
	require.NoError(t, db.Model(&DRUser{}).Select("CASE age WHEN 10 THEN 1 ELSE 2 END AS bucket").Order("bucket").Scan(&buckets).Error)
	require.Len(t, buckets, 3)
	require.Equal(t, 1, buckets[0].Bucket)

	var vals []struct{ V int }
	require.NoError(t, db.Table("dr_users").Select("COALESCE(missing, age, ?) AS v", 7).Order("v").Scan(&vals).Error)
	require.Equal(t, []struct{ V int }{{10}, {20}, {30}}, vals)
	require.NoError(t, db.Table("dr_users").Select("IFNULL(missing, ?) AS v", 7).Limit(1).Scan(&vals).Error)
	require.Equal(t, []struct{ V int }{{7}}, vals)

	rows, err := db.Table("dr_users").Select("COALESCE(age, ?) AS age", 42).Rows()
	require.NoError(t, err)
	defer rows.Close()
	c := 0
	for rows.Next() {
		c++
	}
	require.Equal(t, 3, c)
}

func TestDialectSchemaQualifiedTable(t *testing.T) {
	db, _ := setupDRUsers(t)

	// The DSN's database is `test`: test.dr_users is dr_users.
	var u DRUser
	require.NoError(t, db.Table("test.dr_users").Where("name = ?", "dr1").First(&u).Error)
	require.Equal(t, "dr1", u.Name)

	err := db.Table("other.dr_users").Where("name = ?", "dr1").First(&DRUser{}).Error
	require.True(t, errors.Is(err, surrealdb.ErrUnsupportedSQL), "got %v", err)
}

func TestDialectRawInsertIntegerKey(t *testing.T) {
	db, users := setupDRUsers(t)

	require.NoError(t, db.Exec("INSERT INTO dr_users(name, age) VALUES(?, ?)", "raw", 5).Error)
	var u DRUser
	require.NoError(t, db.Where("name = ?", "raw").First(&u).Error)
	require.Greater(t, u.ID, users[2].ID, "the raw INSERT takes an id from the table's sequence")

	res := db.Model(&DRUser{}).Where("id = ?", u.ID).Update("age", 6)
	require.NoError(t, res.Error)
	require.EqualValues(t, 1, res.RowsAffected)
}

func TestDialectPreloadWithoutModel(t *testing.T) {
	db, _ := setupDRUsers(t)

	var n int64
	err := db.Table("dr_users").Preload("Toys").Count(&n).Error
	require.ErrorIs(t, err, gorm.ErrModelValueRequired)
}
