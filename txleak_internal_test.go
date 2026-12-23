package surrealdb

import (
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/surrealdb/surrealdb.go/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// openTxLeakDB opens a gorm DB for the transaction-leak tests. They need a
// server: they are skipped unless SURREALDB_DSN is set.
func openTxLeakDB(t *testing.T) (*gorm.DB, *Dialector) {
	t.Helper()
	dsn := os.Getenv("SURREALDB_DSN")
	if dsn == "" {
		t.Skip("set SURREALDB_DSN to run against a SurrealDB server")
	}
	d := Open(dsn).(*Dialector)
	db, err := gorm.Open(d, &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return db, d
}

// beginAndAbandon begins a transaction, writes in it and drops it without
// Commit/Rollback (like a test that fails before committing). It returns the
// SDK transaction only, so nothing keeps the gorm transaction reachable.
func beginAndAbandon(t *testing.T, db *gorm.DB, d *Dialector) *surrealdb.Transaction {
	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("Begin: %v", tx.Error)
	}
	if err := tx.Exec("CREATE txleak_items SET name = 'abandoned'").Error; err != nil {
		t.Fatalf("Exec in tx: %v", err)
	}
	return tx.Statement.ConnPool.(*surrealTx).sdkTx
}

func openTxCount(d *Dialector) int {
	n := 0
	d.openTxs.Range(func(_, _ any) bool { n++; return true })
	return n
}

// TestAbandonedTransactionIsCancelled checks that a transaction dropped
// without Commit/Rollback is cancelled on the server once collected, so it
// does not hold server resources (on SurrealDB v4 a leaked transaction makes
// every later DEFINE INDEX wait for it).
func TestAbandonedTransactionIsCancelled(t *testing.T) {
	db, d := openTxLeakDB(t)
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS txleak_items") })

	sdkTx := beginAndAbandon(t, db, d)
	deadline := time.Now().Add(5 * time.Second)
	for !sdkTx.IsClosed() && time.Now().Before(deadline) {
		runtime.GC()
		time.Sleep(20 * time.Millisecond)
	}
	if !sdkTx.IsClosed() {
		t.Fatal("abandoned transaction was not cancelled after garbage collection")
	}
	for openTxCount(d) != 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := openTxCount(d); n != 0 {
		t.Errorf("%d transactions still registered as open", n)
	}

	var n int64
	if err := db.Raw("SELECT count() FROM txleak_items GROUP ALL").Row().Scan(&n); err == nil && n != 0 {
		t.Errorf("abandoned transaction's write is visible (%d)", n)
	}

	start := time.Now()
	if err := db.Exec("DEFINE INDEX IF NOT EXISTS txleak_name ON txleak_items FIELDS name").Error; err != nil {
		t.Fatalf("DEFINE INDEX: %v", err)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("DEFINE INDEX took %v: a transaction is still open", took)
	}
}

// TestCloseCancelsOpenTransactions checks that db.DB().Close() rolls back the
// transactions still open on the connection before closing it.
func TestCloseCancelsOpenTransactions(t *testing.T) {
	db, _ := openTxLeakDB(t)

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("Begin: %v", tx.Error)
	}
	sdkTx := tx.Statement.ConnPool.(*surrealTx).sdkTx

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !sdkTx.IsClosed() {
		t.Error("open transaction was not cancelled by Close")
	}
	runtime.KeepAlive(tx)
}
