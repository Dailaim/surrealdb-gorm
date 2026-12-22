package surrealdb_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dailaim/surrealdb-gorm/v2/models"
	"github.com/dailaim/surrealdb-gorm/v2/types"
)

type PricedItem struct {
	models.BaseModel
	Name  string        `json:"name"`
	Qty   int           `json:"qty"`
	Price types.Decimal `json:"price"`
}

// SCHEMAFULL so `price` is a strict `decimal` field: a decimal sent as a plain
// string used to be rejected with "Expected `none | decimal` but found '1.5'".
func (PricedItem) SchemaFull() bool { return true }

func setupPricedItems(t *testing.T) []PricedItem {
	t.Helper()
	db := setupDB(t)
	db.Exec("REMOVE TABLE IF EXISTS priced_items")
	require.NoError(t, db.AutoMigrate(&PricedItem{}))
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS priced_items") })

	items := []PricedItem{
		{Name: "a", Qty: 1, Price: mustDecimal(t, "1.50")},
		{Name: "b", Qty: 2, Price: mustDecimal(t, "20.25")},
		{Name: "c", Qty: 3, Price: mustDecimal(t, "300.125")},
	}
	for i := range items {
		require.NoError(t, db.Create(&items[i]).Error)
	}
	return items
}

func mustDecimal(t *testing.T, s string) types.Decimal {
	t.Helper()
	d, err := types.NewDecimal(s)
	require.NoError(t, err)
	return d
}

func TestDecimalSchemaFull(t *testing.T) {
	setupPricedItems(t)
	db := setupDB(t)

	var got PricedItem
	require.NoError(t, db.Where("name = ?", "c").First(&got).Error)
	require.Equal(t, "300.125", got.Price.String())

	// Decimal as a query parameter is compared as a decimal, not a string.
	var cheap []PricedItem
	require.NoError(t, db.Where("price < ?", mustDecimal(t, "25")).Order("name").Find(&cheap).Error)
	require.Len(t, cheap, 2)

	// Update path.
	require.NoError(t, db.Model(&PricedItem{}).Where("name = ?", "a").Update("price", mustDecimal(t, "9.99")).Error)
	// A fresh struct: First(&got) with got.ID set would also filter by that ID.
	var updated PricedItem
	require.NoError(t, db.Where("name = ?", "a").First(&updated).Error)
	require.Equal(t, "9.99", updated.Price.String())
}

func TestWhereInList(t *testing.T) {
	setupPricedItems(t)
	db := setupDB(t)

	var out []PricedItem
	require.NoError(t, db.Where("name IN ?", []string{"a", "c"}).Order("name").Find(&out).Error)
	require.Len(t, out, 2)
	require.Equal(t, "a", out[0].Name)
	require.Equal(t, "c", out[1].Name)

	out = nil
	require.NoError(t, db.Where("qty IN ?", []int{2}).Find(&out).Error)
	require.Len(t, out, 1)
	require.Equal(t, "b", out[0].Name)

	out = nil
	require.NoError(t, db.Where("name NOT IN ?", []string{"a", "b"}).Find(&out).Error)
	require.Len(t, out, 1)
	require.Equal(t, "c", out[0].Name)

	// Map conditions with a slice also produce IN.
	out = nil
	require.NoError(t, db.Where(map[string]any{"name": []string{"b", "c"}}).Find(&out).Error)
	require.Len(t, out, 2)

	// Empty slice matches nothing instead of failing.
	out = nil
	require.NoError(t, db.Where("name IN ?", []string{}).Find(&out).Error)
	require.Len(t, out, 0)

	// Count, Update and Delete go through the same rewrite.
	var n int64
	require.NoError(t, db.Model(&PricedItem{}).Where("name IN ?", []string{"a", "b"}).Count(&n).Error)
	require.EqualValues(t, 2, n)

	require.NoError(t, db.Model(&PricedItem{}).Where("name IN ?", []string{"a", "b"}).Update("qty", 10).Error)
	require.NoError(t, db.Model(&PricedItem{}).Where("qty = ?", 10).Count(&n).Error)
	require.EqualValues(t, 2, n)

	require.NoError(t, db.Where("name IN ?", []string{"a"}).Delete(&PricedItem{}).Error)
	require.NoError(t, db.Model(&PricedItem{}).Count(&n).Error)
	require.EqualValues(t, 2, n)

	// Raw query with a slice.
	var names []string
	require.NoError(t, db.Raw("SELECT VALUE name FROM priced_items WHERE name IN ?", []string{"b", "c"}).Scan(&names).Error)
	require.Len(t, names, 2)
}
