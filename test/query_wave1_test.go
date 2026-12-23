package surrealdb_test

import (
	"errors"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/dailaim/surrealdb-gorm/v2/models"
)

// QPerson is the model for the query regression tests (soft-deletable).
type QPerson struct {
	models.BaseModel
	Name string `json:"name"`
	Age  int    `json:"age"`
	Role string `json:"role"`
}

func (QPerson) TableName() string { return "q_people" }

// setupQPeople creates a1(admin,10) a2(admin,20) b1(user,30) b2(user,40)
// c1(guest,50) and soft-deletes "gone"(admin,99).
func setupQPeople(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupDB(t)
	require.NoError(t, db.AutoMigrate(&QPerson{}))
	require.NoError(t, db.Exec("DELETE q_people").Error)
	for _, p := range []QPerson{
		{Name: "a1", Age: 10, Role: "admin"},
		{Name: "a2", Age: 20, Role: "admin"},
		{Name: "b1", Age: 30, Role: "user"},
		{Name: "b2", Age: 40, Role: "user"},
		{Name: "c1", Age: 50, Role: "guest"},
	} {
		p := p
		require.NoError(t, db.Create(&p).Error)
	}
	gone := QPerson{Name: "gone", Age: 99, Role: "admin"}
	require.NoError(t, db.Create(&gone).Error)
	require.NoError(t, db.Delete(&gone).Error)
	return db
}

func qNames(ps []QPerson) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Name
	}
	sort.Strings(out)
	return out
}

// SOFTDEL-OR: the soft-delete filter must apply to the whole OR group.
func TestQuerySoftDeleteFilterGroupsOr(t *testing.T) {
	db := setupQPeople(t)

	var ps []QPerson
	require.NoError(t, db.Where("name = ?", "a1").Or("name = ?", "gone").Find(&ps).Error)
	require.Equal(t, []string{"a1"}, qNames(ps))

	ps = nil
	require.NoError(t, db.Or("name = ?", "gone").Find(&ps).Error)
	require.Empty(t, ps, "a lone Or must not bypass the soft-delete filter")

	ps = nil
	require.NoError(t, db.Where("role = ?", "admin").Or("role = ?", "guest").Find(&ps).Error)
	require.Equal(t, []string{"a1", "a2", "c1"}, qNames(ps))

	var count int64
	require.NoError(t, db.Model(&QPerson{}).Where("name = ?", "a1").Or("name = ?", "gone").Count(&count).Error)
	require.EqualValues(t, 1, count)

	var p QPerson
	err := db.Where("name = ?", "nobody").Or("name = ?", "gone").First(&p).Error
	require.True(t, errors.Is(err, gorm.ErrRecordNotFound), "got %v", err)

	// Update with OR touches only the live row.
	res := db.Model(&QPerson{}).Where("name = ?", "a1").Or("name = ?", "gone").Update("age", 11)
	require.NoError(t, res.Error)
	require.EqualValues(t, 1, res.RowsAffected)
	var gone QPerson
	require.NoError(t, db.Unscoped().Where("name = ?", "gone").First(&gone).Error)
	require.Equal(t, 99, gone.Age, "soft-deleted row must not be updated")

	// Delete with OR touches only the live row.
	res = db.Where("name = ?", "a1").Or("name = ?", "gone").Delete(&QPerson{})
	require.NoError(t, res.Error)
	require.EqualValues(t, 1, res.RowsAffected)
	ps = nil
	require.NoError(t, db.Find(&ps).Error)
	require.Equal(t, []string{"a2", "b1", "b2", "c1"}, qNames(ps))
}

// NOT: SQL's prefix NOT becomes SurrealQL's !(…).
func TestQueryNot(t *testing.T) {
	db := setupQPeople(t)

	var ps []QPerson
	require.NoError(t, db.Not("role = ?", "admin").Find(&ps).Error)
	require.Equal(t, []string{"b1", "b2", "c1"}, qNames(ps))

	ps = nil
	require.NoError(t, db.Where("role = ?", "user").Not("name = ? OR age > ?", "b1", 35).Find(&ps).Error)
	require.Empty(t, ps)

	ps = nil
	require.NoError(t, db.Not(map[string]interface{}{"name": []string{"a1", "a2"}}).Find(&ps).Error)
	require.Equal(t, []string{"b1", "b2", "c1"}, qNames(ps))
}

// GROUP: Group + Count, Count + Limit, Group + Having, Row() with an aggregate.
func TestQueryGroup(t *testing.T) {
	db := setupQPeople(t)

	var groups int64
	require.NoError(t, db.Model(&QPerson{}).Group("role").Count(&groups).Error)
	require.EqualValues(t, 3, groups)

	var count int64
	require.NoError(t, db.Model(&QPerson{}).Limit(1).Count(&count).Error)
	require.EqualValues(t, 5, count)

	type roleTotal struct {
		Role  string
		Total int
	}
	var totals []roleTotal
	require.NoError(t, db.Model(&QPerson{}).Select("role, sum(age) AS total").
		Group("role").Having("sum(age) > ?", 60).Order("role").Find(&totals).Error)
	require.Equal(t, []roleTotal{{"user", 70}}, totals)

	totals = nil
	require.NoError(t, db.Model(&QPerson{}).Select("role, sum(age) AS total").
		Group("role").Having("count(id) > ?", 1).Order("role").Find(&totals).Error)
	require.Equal(t, []roleTotal{{"admin", 30}, {"user", 70}}, totals)

	var total int
	require.NoError(t, db.Model(&QPerson{}).Select("sum(age)").Where("role = ?", "user").Row().Scan(&total))
	require.Equal(t, 70, total)

	var sum int
	require.NoError(t, db.Raw("SELECT sum(age) FROM q_people WHERE role = ?", "admin").Scan(&sum).Error)
	require.Equal(t, 30+99, sum, "raw SQL has no soft-delete filter")
}

// SELECT: Select/Omit projection, Distinct + Pluck, Count(DISTINCT).
func TestQuerySelectProjection(t *testing.T) {
	db := setupQPeople(t)

	var ps []QPerson
	require.NoError(t, db.Select("name").Where("name = ?", "b1").Find(&ps).Error)
	require.Len(t, ps, 1)
	require.Equal(t, "b1", ps[0].Name)
	require.Zero(t, ps[0].Age, "unselected column must stay empty")

	ps = nil
	require.NoError(t, db.Omit("age").Where("name = ?", "b1").Find(&ps).Error)
	require.Len(t, ps, 1)
	require.Equal(t, "b1", ps[0].Name)
	require.Equal(t, "user", ps[0].Role)
	require.Zero(t, ps[0].Age, "omitted column must stay empty")

	var roles []string
	require.NoError(t, db.Model(&QPerson{}).Distinct().Order("role").Pluck("role", &roles).Error)
	require.Equal(t, []string{"admin", "guest", "user"}, roles)

	type nameOnly struct{ Name string }
	var small []nameOnly
	require.NoError(t, db.Model(&QPerson{}).Where("role = ?", "admin").Order("name").Find(&small).Error)
	require.Equal(t, []nameOnly{{"a1"}, {"a2"}}, small)

	var distinctRoles int64
	require.NoError(t, db.Model(&QPerson{}).Distinct("role").Count(&distinctRoles).Error)
	require.EqualValues(t, 3, distinctRoles)
}

// RAW: Raw(...).Find/Scan runs the SQL as written.
func TestQueryRawFind(t *testing.T) {
	db := setupQPeople(t)

	var ps []QPerson
	require.NoError(t, db.Raw("SELECT * FROM q_people WHERE role = ?", "user").Find(&ps).Error)
	require.Equal(t, []string{"b1", "b2"}, qNames(ps))

	var p QPerson
	require.NoError(t, db.Raw("SELECT * FROM q_people WHERE name = ?", "c1").Scan(&p).Error)
	require.Equal(t, 50, p.Age)
}

// LIKE: SQL LIKE / NOT LIKE / ILIKE become string::matches with a regex.
func TestQueryLike(t *testing.T) {
	db := setupQPeople(t)
	require.NoError(t, db.Create(&QPerson{Name: "x.y", Role: "dot"}).Error)
	require.NoError(t, db.Create(&QPerson{Name: "x%y", Role: "dot"}).Error)

	cases := []struct {
		where string
		arg   interface{}
		want  []string
	}{
		{"name LIKE ?", "a%", []string{"a1", "a2"}},
		{"name like ?", "_1", []string{"a1", "b1", "c1"}},
		{"name NOT LIKE ?", "%1", []string{"a2", "b2", "x%y", "x.y"}},
		{"name LIKE ?", "x.y", []string{"x.y"}},      // '.' is literal, not a regex wildcard
		{"name LIKE ?", `x\%y`, []string{"x%y"}},     // escaped %
		{"name LIKE ?", "A%", nil},                   // LIKE is case-sensitive
		{"name ILIKE ?", "A%", []string{"a1", "a2"}}, // ILIKE is not
		{"name LIKE 'b%'", nil, []string{"b1", "b2"}},
	}
	for _, c := range cases {
		var ps []QPerson
		q := db.Where(c.where)
		if c.arg != nil {
			q = db.Where(c.where, c.arg)
		}
		require.NoError(t, q.Find(&ps).Error, c.where)
		if c.want == nil {
			require.Empty(t, ps, "%s %v", c.where, c.arg)
			continue
		}
		require.Equal(t, c.want, qNames(ps), "%s %v", c.where, c.arg)
	}

	var count int64
	require.NoError(t, db.Model(&QPerson{}).Where("name LIKE ?", "b%").Count(&count).Error)
	require.EqualValues(t, 2, count)
}

// Last honours ORDER BY id DESC; FindInBatches visits every row once.
func TestQueryLastAndBatches(t *testing.T) {
	db := setupQPeople(t)

	var all []QPerson
	require.NoError(t, db.Order("id").Find(&all).Error)
	require.Len(t, all, 5)

	var first, last QPerson
	require.NoError(t, db.First(&first).Error)
	require.NoError(t, db.Last(&last).Error)
	require.Equal(t, all[0].ID.String(), first.ID.String())
	require.Equal(t, all[len(all)-1].ID.String(), last.ID.String())

	var lastAdmin QPerson
	require.NoError(t, db.Where("role = ?", "admin").Last(&lastAdmin).Error)
	require.Equal(t, "admin", lastAdmin.Role)

	var seen []string
	var batch []QPerson
	res := db.FindInBatches(&batch, 2, func(tx *gorm.DB, n int) error {
		for _, p := range batch {
			seen = append(seen, p.Name)
		}
		return nil
	})
	require.NoError(t, res.Error)
	sort.Strings(seen)
	require.Equal(t, []string{"a1", "a2", "b1", "b2", "c1"}, seen)
	require.EqualValues(t, 5, res.RowsAffected)
}
