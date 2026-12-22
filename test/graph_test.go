package surrealdb_test

import (
	"context"
	"testing"

	surrealdb "github.com/surrealdb/surrealdb.go/v2"

	driver "github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/models"
	"gorm.io/gorm"
)

type Buyer struct {
	models.BaseModel
	Name     string
	Wishlist []Wishlist `gorm:"-"`
	Products []Product  `gorm:"many2many:wishlists;joinForeignKey:in;joinReferences:out"`
}

// Wishlist is the edge type for the Buyer→Product many-to-many relation.
// Extra fields (Name, Year) can only be set via db.Create(&Wishlist{...}).
// Association.Append creates edges without extra fields.
type Wishlist struct {
	models.Edge[Buyer, Product]
	Name string
	Year int
}

// SoftEdge is used to test soft-delete on edges.
type SoftEdge struct {
	models.EdgeBaseModel[Buyer, Product]
	Note string
}

type Product struct {
	models.BaseModel
	Name     string
	Wishlist []Wishlist `gorm:"-"`
	Buyers   []Buyer    `gorm:"many2many:wishlists;joinForeignKey:out;joinReferences:in"`
}

// cleanupGraph removes all rows from buyers, products and wishlists tables.
// Call at the start of each graph test to ensure a clean state between runs.
func cleanupGraph(t *testing.T, db *gorm.DB) {
	t.Helper()
	for _, q := range []string{
		"DELETE FROM wishlists",
		"DELETE FROM buyers",
		"DELETE FROM products",
	} {
		if err := db.Exec(q).Error; err != nil {
			t.Logf("cleanupGraph warning: %v", err)
		}
	}
}

func TestGraphManyToMany(t *testing.T) {
	db := setupDB(t)
	db.AutoMigrate(&Buyer{}, &Product{}, &Wishlist{})
	cleanupGraph(t, db)
	t.Cleanup(func() { cleanupGraph(t, db) })

	buyer := Buyer{Name: "Alice"}
	product := Product{Name: "Product 1"}

	if err := db.Create(&buyer).Error; err != nil {
		t.Fatalf("Failed to create buyer: %v", err)
	}
	if err := db.Create(&product).Error; err != nil {
		t.Fatalf("Failed to create product: %v", err)
	}

	// --- 1. Manual edge creation (with extra fields) ---
	wishlist := Wishlist{
		Edge: models.NewEdge[Buyer, Product](buyer.ID, product.ID),
		Name: "Alice's Wishlist",
		Year: 2024,
	}
	if err := db.Create(&wishlist).Error; err != nil {
		t.Fatalf("Failed to create wishlist edge: %v", err)
	}
	if wishlist.ID == nil {
		t.Fatal("Wishlist edge ID not populated after create")
	}
	t.Logf("[manual] created edge: %v  (in=%v -> out=%v)", wishlist.ID, buyer.ID, product.ID)

	// --- 2. Association.Append (GORM many2many API) ---
	buyer2 := Buyer{Name: "Bob"}
	product2 := Product{Name: "Product 2"}
	if err := db.Create(&buyer2).Error; err != nil {
		t.Fatalf("Failed to create buyer2: %v", err)
	}
	if err := db.Create(&product2).Error; err != nil {
		t.Fatalf("Failed to create product2: %v", err)
	}
	if err := db.Model(&buyer2).Association("Products").Append(&product2); err != nil {
		t.Fatalf("Association.Append failed: %v", err)
	}
	if err := db.Where("in = ?", buyer2.ID).Find(&buyer2.Wishlist).Error; err != nil {
		t.Fatalf("GORM query of buyer2 wishlists failed: %v", err)
	}
	if len(buyer2.Wishlist) == 0 {
		t.Error("expected at least 1 wishlist edge for buyer2, got 0")
	}
	t.Logf("[association] buyer2=%v appended product2=%v Wishlist=%v", buyer2.ID, product2.ID, buyer2.Wishlist)

	// --- 3. Preload via graph traversal ---
	var loadedBuyer Buyer
	if err := db.Preload("Products").First(&loadedBuyer, "id = ?", buyer.ID).Error; err != nil {
		t.Fatalf("Preload failed: %v", err)
	}
	if len(loadedBuyer.Products) == 0 {
		t.Error("Expected at least one product via Preload, got 0")
	}
	t.Logf("[preload] buyer loaded %d product(s)", len(loadedBuyer.Products))
}

// TestGraphManualEdgeNative verifica via SDK nativo que un edge creado con db.Create
// realmente existe en SurrealDB con los campos correctos.
func TestGraphManualEdgeNative(t *testing.T) {
	db := setupDB(t)
	db.AutoMigrate(&Buyer{}, &Product{}, &Wishlist{})
	cleanupGraph(t, db)
	t.Cleanup(func() { cleanupGraph(t, db) })

	buyer := Buyer{Name: "NativeAlice"}
	product := Product{Name: "NativeProduct"}
	if err := db.Create(&buyer).Error; err != nil {
		t.Fatalf("create buyer: %v", err)
	}
	if err := db.Create(&product).Error; err != nil {
		t.Fatalf("create product: %v", err)
	}

	edge := Wishlist{
		Edge: models.NewEdge[Buyer, Product](buyer.ID, product.ID),
		Name: "Native Wishlist",
		Year: 2025,
	}
	if err := db.Create(&edge).Error; err != nil {
		t.Fatalf("create edge: %v", err)
	}
	if edge.ID == nil {
		t.Fatal("edge ID not populated after create")
	}

	// Verificación nativa: el edge debe existir con in, out y name correctos.
	ctx := context.Background()
	results, err := surrealdb.Query[[]map[string]interface{}](ctx, driver.DialectorOf(db).Conn,
		"SELECT * FROM wishlists WHERE id = $id",
		map[string]interface{}{"id": &edge.ID.RecordID},
	)
	if err != nil {
		t.Fatalf("native query: %v", err)
	}
	if len(*results) == 0 || len((*results)[0].Result) == 0 {
		t.Fatal("edge not found in SurrealDB via native query")
	}
	row := (*results)[0].Result[0]
	if row["in"] == nil {
		t.Error("edge 'in' is nil")
	}
	if row["out"] == nil {
		t.Error("edge 'out' is nil")
	}
	if row["name"] != "Native Wishlist" {
		t.Errorf("name: expected 'Native Wishlist', got %v", row["name"])
	}
	t.Logf("[native manual] row: %v", row)
}

// TestGraphAssociationEdgeNative verifica via SDK nativo que Association.Append
// escribe correctamente el edge en SurrealDB.
func TestGraphAssociationEdgeNative(t *testing.T) {
	db := setupDB(t)
	db.AutoMigrate(&Buyer{}, &Product{}, &Wishlist{})
	cleanupGraph(t, db)
	t.Cleanup(func() { cleanupGraph(t, db) })

	buyer := Buyer{Name: "NativeBob"}
	product := Product{Name: "NativeProduct2"}
	if err := db.Create(&buyer).Error; err != nil {
		t.Fatalf("create buyer: %v", err)
	}
	if err := db.Create(&product).Error; err != nil {
		t.Fatalf("create product: %v", err)
	}

	if err := db.Debug().Model(&buyer).Association("Products").Append(&product); err != nil {
		t.Fatalf("Association.Append: %v", err)
	}

	// Verificación nativa: debe existir un edge wishlist con in=buyer, out=product.
	ctx := context.Background()
	results, err := surrealdb.Query[[]map[string]interface{}](ctx, driver.DialectorOf(db).Conn,
		"SELECT * FROM wishlists WHERE in = $in AND out = $out",
		map[string]interface{}{
			"in":  &buyer.ID.RecordID,
			"out": &product.ID.RecordID,
		},
	)
	if err != nil {
		t.Fatalf("native query: %v", err)
	}
	if len(*results) == 0 || len((*results)[0].Result) == 0 {
		t.Fatal("association edge not found in SurrealDB via native query")
	}
	row := (*results)[0].Result[0]
	if row["in"] == nil || row["out"] == nil {
		t.Errorf("edge missing in/out: %v", row)
	}
	t.Logf("[native association] row: %v", row)

	// También verificar via GORM
	var wishlist []Wishlist
	if err := db.Where("in = ?", buyer.ID).Find(&wishlist).Error; err != nil {
		t.Fatalf("GORM find wishlists: %v", err)
	}
	if len(wishlist) == 0 {
		t.Error("GORM: expected at least 1 wishlist edge, got 0")
	}
	t.Logf("[gorm association] wishlists: %v", wishlist)
}

// TestAssociationDelete verifies Association("Products").Delete removes the edge.
func TestAssociationDelete(t *testing.T) {
	db := setupDB(t)
	db.AutoMigrate(&Buyer{}, &Product{}, &Wishlist{})
	cleanupGraph(t, db)
	t.Cleanup(func() { cleanupGraph(t, db) })

	buyer := Buyer{Name: "DeleteBuyer"}
	product := Product{Name: "DeleteProduct"}
	if err := db.Create(&buyer).Error; err != nil {
		t.Fatalf("create buyer: %v", err)
	}
	if err := db.Create(&product).Error; err != nil {
		t.Fatalf("create product: %v", err)
	}
	if err := db.Debug().Model(&buyer).Association("Products").Append(&product); err != nil {
		t.Fatalf("append: %v", err)
	}

	var before []Wishlist
	db.Where("in = ?", buyer.ID).Find(&before)
	if len(before) == 0 {
		t.Fatal("expected edge before delete")
	}

	if err := db.Debug().Model(&buyer).Association("Products").Delete(&product); err != nil {
		t.Fatalf("Association.Delete: %v", err)
	}

	var after []Wishlist
	db.Where("in = ?", buyer.ID).Find(&after)
	if len(after) != 0 {
		t.Errorf("expected 0 edges after delete, got %d", len(after))
	}
	t.Log("[assoc delete] edge removed successfully")
}

// TestAssociationReplace verifies Association("Products").Replace swaps edges.
func TestAssociationReplace(t *testing.T) {
	db := setupDB(t)
	db.AutoMigrate(&Buyer{}, &Product{}, &Wishlist{})
	cleanupGraph(t, db)
	t.Cleanup(func() { cleanupGraph(t, db) })

	buyer := Buyer{Name: "ReplaceBuyer"}
	product1 := Product{Name: "ReplaceProduct1"}
	product2 := Product{Name: "ReplaceProduct2"}
	if err := db.Create(&buyer).Error; err != nil {
		t.Fatalf("create buyer: %v", err)
	}
	if err := db.Create(&product1).Error; err != nil {
		t.Fatalf("create product1: %v", err)
	}
	if err := db.Create(&product2).Error; err != nil {
		t.Fatalf("create product2: %v", err)
	}
	if err := db.Debug().Model(&buyer).Association("Products").Append(&product1); err != nil {
		t.Fatalf("append product1: %v", err)
	}

	if err := db.Debug().Model(&buyer).Association("Products").Replace(&product2); err != nil {
		t.Fatalf("Association.Replace: %v", err)
	}

	var edges []Wishlist
	db.Where("in = ?", buyer.ID).Find(&edges)
	if len(edges) != 1 {
		t.Errorf("expected 1 edge after replace, got %d", len(edges))
	}
	t.Logf("[assoc replace] edges after replace: %v", edges)
}

// TestAssociationCount verifies Association("Products").Count() returns correct count.
func TestAssociationCount(t *testing.T) {
	db := setupDB(t)
	db.AutoMigrate(&Buyer{}, &Product{}, &Wishlist{})
	cleanupGraph(t, db)
	t.Cleanup(func() { cleanupGraph(t, db) })

	buyer := Buyer{Name: "CountBuyer"}
	p1 := Product{Name: "CountProduct1"}
	p2 := Product{Name: "CountProduct2"}
	if err := db.Create(&buyer).Error; err != nil {
		t.Fatalf("create buyer: %v", err)
	}
	if err := db.Create(&p1).Error; err != nil {
		t.Fatalf("create p1: %v", err)
	}
	if err := db.Create(&p2).Error; err != nil {
		t.Fatalf("create p2: %v", err)
	}
	if err := db.Debug().Model(&buyer).Association("Products").Append(&p1, &p2); err != nil {
		t.Fatalf("append: %v", err)
	}

	count := db.Debug().Model(&buyer).Association("Products").Count()
	if count != 2 {
		t.Errorf("expected count=2, got %d", count)
	}
	t.Logf("[assoc count] count=%d", count)
}

// TestPreloadFromOut verifies Preload("Buyers") on a Product traverses the edge in reverse.
func TestPreloadFromOut(t *testing.T) {
	db := setupDB(t)
	db.AutoMigrate(&Buyer{}, &Product{}, &Wishlist{})
	cleanupGraph(t, db)
	t.Cleanup(func() { cleanupGraph(t, db) })

	buyer := Buyer{Name: "OutBuyer"}
	product := Product{Name: "OutProduct"}
	if err := db.Create(&buyer).Error; err != nil {
		t.Fatalf("create buyer: %v", err)
	}
	if err := db.Create(&product).Error; err != nil {
		t.Fatalf("create product: %v", err)
	}
	if err := db.Debug().Model(&buyer).Association("Products").Append(&product); err != nil {
		t.Fatalf("append: %v", err)
	}

	var loadedProduct Product
	if err := db.Preload("Buyers").First(&loadedProduct, "id = ?", product.ID).Error; err != nil {
		t.Fatalf("Preload Buyers: %v", err)
	}
	if len(loadedProduct.Buyers) == 0 {
		t.Error("expected at least 1 buyer via reverse Preload, got 0")
	}
	t.Logf("[preload from out] product loaded %d buyer(s)", len(loadedProduct.Buyers))
}

// TestDeleteEdgeDirect verifies db.Delete(&wishlist) removes the edge record by ID.
func TestDeleteEdgeDirect(t *testing.T) {
	db := setupDB(t)
	db.AutoMigrate(&Buyer{}, &Product{}, &Wishlist{})
	cleanupGraph(t, db)
	t.Cleanup(func() { cleanupGraph(t, db) })

	buyer := Buyer{Name: "DirectDeleteBuyer"}
	product := Product{Name: "DirectDeleteProduct"}
	if err := db.Create(&buyer).Error; err != nil {
		t.Fatalf("create buyer: %v", err)
	}
	if err := db.Create(&product).Error; err != nil {
		t.Fatalf("create product: %v", err)
	}

	edge := Wishlist{
		Edge: models.NewEdge[Buyer, Product](buyer.ID, product.ID),
		Name: "Direct Delete Edge",
	}
	if err := db.Create(&edge).Error; err != nil {
		t.Fatalf("create edge: %v", err)
	}
	if edge.ID == nil {
		t.Fatal("edge ID not populated")
	}

	if err := db.Delete(&edge).Error; err != nil {
		t.Fatalf("db.Delete edge: %v", err)
	}

	ctx := context.Background()
	results, err := surrealdb.Query[[]map[string]interface{}](ctx, driver.DialectorOf(db).Conn,
		"SELECT * FROM wishlists WHERE id = $id",
		map[string]interface{}{"id": &edge.ID.RecordID},
	)
	if err != nil {
		t.Fatalf("native query after delete: %v", err)
	}
	if len(*results) > 0 && len((*results)[0].Result) > 0 {
		t.Errorf("edge still exists after db.Delete: %v", (*results)[0].Result[0])
	}
	t.Log("[delete edge direct] edge deleted successfully")
}

// TestSoftDeleteEdge verifies that soft-deleting an edge makes it invisible
// to normal (non-unscoped) queries, but still retrievable with Unscoped.
func TestSoftDeleteEdge(t *testing.T) {
	db := setupDB(t)
	db.AutoMigrate(&Buyer{}, &Product{}, &SoftEdge{})
	cleanupGraph(t, db)
	t.Cleanup(func() { cleanupGraph(t, db) })

	buyer := Buyer{Name: "SoftDeleteBuyer"}
	product := Product{Name: "SoftDeleteProduct"}
	if err := db.Create(&buyer).Error; err != nil {
		t.Fatalf("create buyer: %v", err)
	}
	if err := db.Create(&product).Error; err != nil {
		t.Fatalf("create product: %v", err)
	}

	edge := SoftEdge{}
	edge.Edge = models.NewEdge[Buyer, Product](buyer.ID, product.ID)
	edge.Note = "before delete"
	if err := db.Create(&edge).Error; err != nil {
		t.Fatalf("create edge: %v", err)
	}
	if edge.ID == nil {
		t.Fatal("edge ID is nil after create")
	}
	t.Logf("edge created with id=%v", edge.ID)

	// Normal query should find the edge
	var foundNormal []SoftEdge
	if err := db.Where("in = ?", buyer.ID).Find(&foundNormal).Error; err != nil {
		t.Fatalf("normal find: %v", err)
	}
	if len(foundNormal) != 1 {
		t.Fatalf("expected 1 edge normally, got %d", len(foundNormal))
	}
	t.Logf("normal find: %d edges", len(foundNormal))

	// Soft-delete the edge
	if err := db.Delete(&edge).Error; err != nil {
		t.Fatalf("soft delete edge: %v", err)
	}

	// Normal query should now find nothing (deleted_at is set)
	var foundAfter []SoftEdge
	if err := db.Where("in = ?", buyer.ID).Find(&foundAfter).Error; err != nil {
		t.Fatalf("find after soft delete: %v", err)
	}
	if len(foundAfter) != 0 {
		t.Fatalf("expected 0 edges after soft delete (normal query), got %d", len(foundAfter))
	}
	t.Logf("after soft-delete normal find: %d edges", len(foundAfter))

	// Unscoped query should still find it
	var foundUnscoped []SoftEdge
	if err := db.Unscoped().Where("in = ?", buyer.ID).Find(&foundUnscoped).Error; err != nil {
		t.Fatalf("unscoped find after soft delete: %v", err)
	}
	t.Logf("unscoped find: %d edges", len(foundUnscoped))
	for i, e := range foundUnscoped {
		t.Logf("unscoped edge %d: id=%v deleted_at=%v", i, e.ID, e.DeletedAt)
	}
	if len(foundUnscoped) != 1 {
		t.Fatalf("expected 1 edge with Unscoped, got %d", len(foundUnscoped))
	}
	if foundUnscoped[0].DeletedAt == nil {
		t.Fatal("expected DeletedAt to be set on unscoped edge")
	}

	t.Log("[soft-delete-edge] passed")
}
