package surrealdb_test

import (
	"context"
	"errors"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/dailaim/surrealdb-gorm/v2"
)

// SPItem is used only by the savepoint tests.
type SPItem struct {
	ID   uint
	Name string
	N    int
}

// SPUnique has a unique name, to make a RollbackTo fail.
type SPUnique struct {
	ID   uint
	Name string `gorm:"uniqueIndex"`
}

func openSavepointDB(t *testing.T, maxRecords int) *gorm.DB {
	t.Helper()
	d := surrealdb.Open(testDSN()).(*surrealdb.Dialector)
	d.SavePointMaxRecords = maxRecords
	db, err := gorm.Open(d, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.AutoMigrate(&SPItem{}, &SPUnique{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	cleanup := func() {
		db.Exec("DELETE FROM sp_items")
		db.Exec("DELETE FROM sp_uniques")
		db.Exec("DELETE FROM sp_node")
		db.Exec("DELETE FROM sp_link")
	}
	cleanup()
	t.Cleanup(cleanup)
	return db
}

func spNames(t *testing.T, db *gorm.DB) map[string]int {
	t.Helper()
	var items []SPItem
	if err := db.Order("name").Find(&items).Error; err != nil {
		t.Fatalf("Find: %v", err)
	}
	out := map[string]int{}
	for _, it := range items {
		out[it.Name] = it.N
	}
	return out
}

// TestSavePointRollbackTo checks that RollbackTo undoes exactly the writes
// made after the savepoint (creates, updates and deletes) and keeps the
// earlier ones, which are then committed.
func TestSavePointRollbackTo(t *testing.T) {
	db := openSavepointDB(t, 0)
	kept := SPItem{Name: "kept", N: 1}
	if err := db.Create(&kept).Error; err != nil {
		t.Fatalf("seed: %v", err)
	}

	tx := db.Begin()
	before := SPItem{Name: "before", N: 1}
	if err := tx.Create(&before).Error; err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := tx.SavePoint("sp1").Error; err != nil {
		t.Fatalf("SavePoint: %v", err)
	}
	if err := tx.Create(&SPItem{Name: "after", N: 1}).Error; err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := tx.Model(&before).Update("n", 2).Error; err != nil {
		t.Fatalf("Update: %v", err)
	}
	if err := tx.Delete(&kept).Error; err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if got := spNames(t, tx); len(got) != 2 || got["before"] != 2 || got["after"] != 1 {
		t.Fatalf("before RollbackTo: %v", got)
	}
	if err := tx.RollbackTo("sp1").Error; err != nil {
		t.Fatalf("RollbackTo: %v", err)
	}
	if got := spNames(t, tx); len(got) != 2 || got["before"] != 1 || got["kept"] != 1 {
		t.Fatalf("after RollbackTo: %v, want before=1 kept=1", got)
	}
	// The savepoint stays usable after a rollback to it.
	if err := tx.Create(&SPItem{Name: "again", N: 1}).Error; err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := tx.RollbackTo("sp1").Error; err != nil {
		t.Fatalf("second RollbackTo: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("Commit: %v", err)
	}
	other := db.Begin()
	if err := other.RollbackTo("nope").Error; err == nil {
		t.Error("RollbackTo an unknown savepoint: want error")
	}
	other.Rollback()
	if got := spNames(t, db); len(got) != 2 || got["before"] != 1 || got["kept"] != 1 {
		t.Fatalf("committed: %v, want before=1 kept=1", got)
	}
	// Restored records keep their key: the struct still addresses them.
	var k SPItem
	if err := db.First(&k, kept.ID).Error; err != nil || k.Name != "kept" {
		t.Fatalf("First(kept.ID) = %+v, %v", k, err)
	}
}

// TestNestedTransactionSavepoints checks nested db.Transaction: a failing
// inner transaction is undone, a succeeding one is kept, and the outer
// transaction commits the rest.
func TestNestedTransactionSavepoints(t *testing.T) {
	db := openSavepointDB(t, 0)
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&SPItem{Name: "outer"}).Error; err != nil {
			return err
		}
		if err := tx.Transaction(func(tx1 *gorm.DB) error {
			if err := tx1.Create(&SPItem{Name: "inner-failed"}).Error; err != nil {
				return err
			}
			return tx1.Transaction(func(tx2 *gorm.DB) error {
				return tx2.Create(&SPItem{Name: "innermost"}).Error
			})
		}); err != nil {
			return err
		}
		if err := tx.Transaction(func(tx1 *gorm.DB) error {
			tx1.Create(&SPItem{Name: "inner-rolled-back"})
			tx1.Model(&SPItem{}).Where("name = ?", "outer").Update("n", 9)
			return errors.New("rollback inner")
		}); err == nil {
			t.Error("inner transaction: want its error")
		}
		got := spNames(t, tx)
		if _, ok := got["inner-rolled-back"]; ok || got["outer"] != 0 {
			t.Errorf("inside outer after inner rollback: %v", got)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Transaction: %v", err)
	}
	got := spNames(t, db)
	want := map[string]int{"outer": 0, "inner-failed": 0, "innermost": 0}
	if len(got) != len(want) {
		t.Fatalf("committed %v, want %v", got, want)
	}
	for k := range want {
		if _, ok := got[k]; !ok {
			t.Fatalf("committed %v, want %v", got, want)
		}
	}
}

// TestSavePointRestoresEdges checks that deleting a node after a savepoint
// (which deletes its graph edges) is fully undone: node and edge come back.
func TestSavePointRestoresEdges(t *testing.T) {
	db := openSavepointDB(t, 0)
	if err := db.Exec("CREATE sp_node:a SET v = 1; CREATE sp_node:b SET v = 2; RELATE sp_node:a->sp_link->sp_node:b SET w = 1").Error; err != nil {
		t.Fatalf("seed: %v", err)
	}
	tx := db.Begin()
	if err := tx.SavePoint("sp").Error; err != nil {
		t.Fatalf("SavePoint: %v", err)
	}
	if err := tx.Exec("DELETE sp_node:a; UPDATE sp_node:b SET v = 5; RELATE sp_node:b->sp_link->sp_node:b").Error; err != nil {
		t.Fatalf("writes: %v", err)
	}
	if err := tx.RollbackTo("sp").Error; err != nil {
		t.Fatalf("RollbackTo: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("Commit: %v", err)
	}
	var outs []string
	if err := db.Raw("SELECT VALUE <string> id FROM sp_node:a->sp_link->sp_node").Scan(&outs).Error; err != nil {
		t.Fatalf("traverse: %v", err)
	}
	if len(outs) != 1 || outs[0] != "sp_node:b" {
		t.Errorf("a->sp_link->? = %v, want [sp_node:b]", outs)
	}
	var links, v int64
	db.Raw("SELECT count() FROM sp_link GROUP ALL").Row().Scan(&links)
	db.Raw("RETURN sp_node:b.v").Row().Scan(&v)
	if links != 1 || v != 2 {
		t.Errorf("links = %d (want 1), b.v = %d (want 2)", links, v)
	}
}

// TestSavePointLimit checks Dialector.SavePointMaxRecords: past the limit
// SavePoint (and so a nested transaction) fails instead of snapshotting, and
// a negative value disables savepoints; the outer transaction is unaffected.
func TestSavePointLimit(t *testing.T) {
	db := openSavepointDB(t, 1)
	db.Create(&SPItem{Name: "one"})
	db.Create(&SPItem{Name: "two"})
	err := db.Transaction(func(tx *gorm.DB) error {
		return tx.Transaction(func(*gorm.DB) error { return nil })
	})
	if !errors.Is(err, surrealdb.ErrSavePointTooLarge) {
		t.Errorf("nested transaction past the limit: err = %v, want ErrSavePointTooLarge", err)
	}

	off := openSavepointDB(t, -1)
	tx := off.Begin()
	defer tx.Rollback()
	if err := tx.SavePoint("sp").Error; !errors.Is(err, surrealdb.ErrSavePointsDisabled) {
		t.Errorf("SavePoint with savepoints disabled: err = %v", err)
	}
	// DisableNestedTransaction runs nested transactions without savepoints.
	err = off.Session(&gorm.Session{DisableNestedTransaction: true}).Transaction(func(tx *gorm.DB) error {
		return tx.Transaction(func(tx1 *gorm.DB) error { return tx1.Create(&SPItem{Name: "flat"}).Error })
	})
	if err != nil {
		t.Errorf("DisableNestedTransaction: %v", err)
	}
	if err := db.SavePoint("outside").Error; err == nil {
		t.Error("SavePoint outside a transaction: want error")
	}
}

// TestSavePointFailedRollbackAborts checks that a RollbackTo that cannot
// restore the savepoint cancels the transaction: nothing is committed.
func TestSavePointFailedRollbackAborts(t *testing.T) {
	db := openSavepointDB(t, 0)
	x, y := SPUnique{Name: "x"}, SPUnique{Name: "y"}
	db.Create(&x)
	db.Create(&y)

	tx := db.Begin()
	if err := tx.Create(&SPUnique{Name: "z"}).Error; err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := tx.SavePoint("sp").Error; err != nil {
		t.Fatalf("SavePoint: %v", err)
	}
	// Swap the unique names: restoring them one record at a time conflicts.
	tx.Model(&x).Update("name", "tmp")
	tx.Model(&y).Update("name", "x")
	tx.Model(&x).Update("name", "y")
	if err := tx.RollbackTo("sp").Error; err == nil {
		t.Skip("the server restored the swap; nothing to check")
	}
	if err := tx.Create(&SPUnique{Name: "w"}).Error; err == nil {
		t.Error("statement after a failed RollbackTo: want error")
	}
	if err := tx.Commit().Error; err == nil {
		t.Error("Commit after a failed RollbackTo: want error")
	}
	var names []string
	db.Model(&SPUnique{}).Order("name").Pluck("name", &names)
	if len(names) != 2 || names[0] != "x" || names[1] != "y" {
		t.Errorf("committed names = %v, want [x y] (nothing of the aborted transaction)", names)
	}
}

// TestPrepareStmtCache checks that PrepareStmt mode fills gorm's statement
// cache with the driver's SurrealQL and that a statement prepared outside a
// transaction and bound to one with StmtContext runs on that transaction.
func TestPrepareStmtCache(t *testing.T) {
	db := openSQLDBTestDB(t, &gorm.Config{PrepareStmt: true})
	if err := db.Create(&SQLDBItem{Name: "cached"}).Error; err != nil {
		t.Fatalf("Create: %v", err)
	}
	var got SQLDBItem
	if err := db.First(&got, "name = ?", "cached").Error; err != nil {
		t.Fatalf("First: %v", err)
	}
	pdb, ok := db.ConnPool.(*gorm.PreparedStmtDB)
	if !ok {
		t.Fatalf("ConnPool = %T, want *gorm.PreparedStmtDB", db.ConnPool)
	}
	if n := len(pdb.Stmts.Keys()); n == 0 {
		t.Fatal("statement cache is empty")
	}
	if err := db.First(&got, "name = ?", "cached").Error; err != nil {
		t.Fatalf("First (cached statement): %v", err)
	}
	pdb.Close()
	if n := len(pdb.Stmts.Keys()); n != 0 {
		t.Errorf("after Close: %d statements", n)
	}

	ctx := context.Background()
	d := db.Dialector.(*surrealdb.Dialector)
	stmt, err := d.PrepareContext(ctx, "CREATE sqldb_items SET name = $p1")
	if err != nil {
		t.Fatalf("PrepareContext: %v", err)
	}
	defer stmt.Close()
	tx := db.Begin()
	gtx, ok := tx.Statement.ConnPool.(*gorm.PreparedStmtTX)
	if !ok {
		t.Fatalf("tx ConnPool = %T", tx.Statement.ConnPool)
	}
	if _, err := gtx.Tx.StmtContext(ctx, stmt).ExecContext(ctx, "bound"); err != nil {
		t.Fatalf("Exec bound statement: %v", err)
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	var n int64
	db.Model(&SQLDBItem{}).Where("name = ?", "bound").Count(&n)
	if n != 0 {
		t.Errorf("statement bound to a rolled back transaction left %d records", n)
	}
}
