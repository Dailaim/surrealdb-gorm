package surrealdb_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/models"
)

// SQLDBItem is used only by the db.DB() / PrepareStmt / error-semantics tests.
type SQLDBItem struct {
	models.BaseModel
	Name string `json:"name"`
}

func openSQLDBTestDB(t *testing.T, cfg *gorm.Config) *gorm.DB {
	t.Helper()
	if cfg.Logger == nil {
		cfg.Logger = logger.Default.LogMode(logger.Silent)
	}
	db, err := gorm.Open(surrealdb.Open(testDSN()), cfg)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := db.AutoMigrate(&SQLDBItem{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	t.Cleanup(func() { db.Exec("DELETE FROM sqldb_items") })
	return db
}

// TestDBHandle checks that db.DB() returns a working *sql.DB: Ping, pool
// settings and Stats work, and Close closes the SurrealDB connection.
func TestDBHandle(t *testing.T) {
	db := openSQLDBTestDB(t, &gorm.Config{})

	sqlDB, err := db.DB()
	if err != nil || sqlDB == nil {
		t.Fatalf("db.DB(): %v", err)
	}
	if err := sqlDB.Ping(); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	sqlDB.SetConnMaxLifetime(time.Minute)
	if err := db.Create(&SQLDBItem{Name: "pooled"}).Error; err != nil {
		t.Fatalf("Create: %v", err)
	}
	var n int64
	if err := db.Raw("SELECT count() FROM sqldb_items GROUP ALL").Row().Scan(&n); err != nil || n != 1 {
		t.Fatalf("raw count = %d, %v", n, err)
	}
	if inUse := sqlDB.Stats().InUse; inUse != 0 {
		t.Errorf("Stats().InUse = %d, want 0", inUse)
	}

	db.Exec("DELETE FROM sqldb_items") // Cleanup cannot run once closed
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := sqlDB.Ping(); err == nil {
		t.Error("Ping after Close: want error")
	}
	if err := db.Transaction(func(*gorm.DB) error { return nil }); err == nil {
		t.Error("Transaction after Close: want error (connection closed)")
	}
	if err := db.Create(&SQLDBItem{Name: "after-close"}).Error; err == nil {
		t.Error("Create after Close: want error (connection closed)")
	}
}

// TestPrepareStmtMode checks that gorm's PrepareStmt mode works: operations
// run normally and, inside a transaction, on the transaction.
func TestPrepareStmtMode(t *testing.T) {
	for _, name := range []string{"config", "session"} {
		t.Run(name, func(t *testing.T) {
			var db *gorm.DB
			if name == "config" {
				db = openSQLDBTestDB(t, &gorm.Config{PrepareStmt: true})
			} else {
				db = openSQLDBTestDB(t, &gorm.Config{}).Session(&gorm.Session{PrepareStmt: true})
			}

			item := SQLDBItem{Name: "prepared-" + name}
			if err := db.Create(&item).Error; err != nil {
				t.Fatalf("Create: %v", err)
			}
			var got SQLDBItem
			if err := db.First(&got, "name = ?", item.Name).Error; err != nil {
				t.Fatalf("First: %v", err)
			}
			var names []string
			if err := db.Raw("SELECT VALUE name FROM sqldb_items WHERE name = ?", item.Name).Scan(&names).Error; err != nil || len(names) != 1 {
				t.Fatalf("Raw Scan = %v, %v", names, err)
			}

			// Rolled back writes must not be visible: the create ran on the tx.
			tx := db.Begin()
			if tx.Error != nil {
				t.Fatalf("Begin: %v", tx.Error)
			}
			if err := tx.Create(&SQLDBItem{Name: "rolled-back"}).Error; err != nil {
				t.Fatalf("Create in tx: %v", err)
			}
			var inTx int64
			if err := tx.Model(&SQLDBItem{}).Where("name = ?", "rolled-back").Count(&inTx).Error; err != nil || inTx != 1 {
				t.Fatalf("count in tx = %d, %v (want 1: read your own write)", inTx, err)
			}
			if err := tx.Rollback().Error; err != nil {
				t.Fatalf("Rollback: %v", err)
			}
			var after int64
			db.Model(&SQLDBItem{}).Where("name = ?", "rolled-back").Count(&after)
			if after != 0 {
				t.Errorf("rolled back record is visible (%d)", after)
			}
		})
	}
}

// TestTransactionFinishedErrors checks *sql.Tx-like semantics: Rollback or
// Commit on a finished transaction fail with sql.ErrTxDone.
func TestTransactionFinishedErrors(t *testing.T) {
	db := openSQLDBTestDB(t, &gorm.Config{})

	tx := db.Begin()
	if err := tx.Create(&SQLDBItem{Name: "committed"}).Error; err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("Commit: %v", err)
	}
	if err := tx.Rollback().Error; !errors.Is(err, sql.ErrTxDone) {
		t.Errorf("Rollback after Commit = %v, want sql.ErrTxDone", err)
	}

	tx = db.Begin()
	if err := tx.Rollback().Error; err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if err := tx.Commit().Error; !errors.Is(err, sql.ErrTxDone) {
		t.Errorf("Commit after Rollback = %v, want sql.ErrTxDone", err)
	}
}

// TestTransactionContextTimeout checks that a transaction whose context ends
// (here gorm.Config.DefaultTransactionTimeout) is rolled back and unusable.
func TestTransactionContextTimeout(t *testing.T) {
	db := openSQLDBTestDB(t, &gorm.Config{DefaultTransactionTimeout: 300 * time.Millisecond})

	tx := db.Begin()
	if tx.Error != nil {
		t.Fatalf("Begin: %v", tx.Error)
	}
	if err := tx.Create(&SQLDBItem{Name: "timed-out"}).Error; err != nil {
		t.Fatalf("Create: %v", err)
	}
	time.Sleep(600 * time.Millisecond)

	if err := tx.Find(&[]SQLDBItem{}).Error; err == nil {
		t.Error("Find after timeout: want error")
	}
	if err := tx.Commit().Error; !errors.Is(err, sql.ErrTxDone) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Commit after timeout = %v, want sql.ErrTxDone and context.DeadlineExceeded", err)
	}
	var n int64
	db.Model(&SQLDBItem{}).Where("name = ?", "timed-out").Count(&n)
	if n != 0 {
		t.Errorf("write of a timed-out transaction is visible (%d)", n)
	}
}

// TestMissingWhereClause checks gorm.ErrMissingWhereClause for Update and
// Delete without conditions, and that AllowGlobalUpdate lifts it.
func TestMissingWhereClause(t *testing.T) {
	db := openSQLDBTestDB(t, &gorm.Config{})

	a := SQLDBItem{Name: "a"}
	b := SQLDBItem{Name: "b"}
	if err := db.Create(&a).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&b).Error; err != nil {
		t.Fatal(err)
	}

	if err := db.Model(&SQLDBItem{}).Update("name", "x").Error; !errors.Is(err, gorm.ErrMissingWhereClause) {
		t.Errorf("global Update = %v, want ErrMissingWhereClause", err)
	}
	if err := db.Model(&SQLDBItem{}).Updates(map[string]interface{}{"name": "x"}).Error; !errors.Is(err, gorm.ErrMissingWhereClause) {
		t.Errorf("global Updates = %v, want ErrMissingWhereClause", err)
	}
	if err := db.Delete(&SQLDBItem{}).Error; !errors.Is(err, gorm.ErrMissingWhereClause) {
		t.Errorf("global Delete = %v, want ErrMissingWhereClause", err)
	}
	var n int64
	db.Model(&SQLDBItem{}).Where("name IN ?", []string{"a", "b"}).Count(&n)
	if n != 2 {
		t.Fatalf("blocked statements changed data: %d records left, want 2", n)
	}

	// Targeted statements are allowed.
	if err := db.Model(&a).Update("name", "a2").Error; err != nil {
		t.Errorf("Update by primary key: %v", err)
	}
	if err := db.Model(&SQLDBItem{}).Where("name = ?", "b").Update("name", "b2").Error; err != nil {
		t.Errorf("Update with WHERE: %v", err)
	}
	if err := db.Delete(&a).Error; err != nil {
		t.Errorf("Delete by primary key: %v", err)
	}

	// AllowGlobalUpdate lifts the guard.
	global := db.Session(&gorm.Session{AllowGlobalUpdate: true})
	if err := global.Model(&SQLDBItem{}).Update("name", "all").Error; err != nil {
		t.Errorf("global Update with AllowGlobalUpdate: %v", err)
	}
	if err := global.Delete(&SQLDBItem{}).Error; err != nil {
		t.Errorf("global Delete with AllowGlobalUpdate: %v", err)
	}
}

// TestDryRunAndToSQL checks that DryRun builds the SQL of a Create and that
// db.ToSQL renders the placeholders as SurrealQL literals.
func TestDryRunAndToSQL(t *testing.T) {
	db := openSQLDBTestDB(t, &gorm.Config{})

	stmt := db.Session(&gorm.Session{DryRun: true}).Create(&SQLDBItem{Name: "dry"}).Statement
	if sql := stmt.SQL.String(); !strings.HasPrefix(sql, "INSERT INTO `sqldb_items`") || !strings.Contains(sql, "$p") || len(stmt.Vars) == 0 {
		t.Errorf("DryRun Create SQL = %q, vars %v", sql, stmt.Vars)
	}
	var n int64
	db.Model(&SQLDBItem{}).Count(&n)
	if n != 0 {
		t.Errorf("DryRun Create wrote %d records", n)
	}

	sql := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
		return tx.Model(&SQLDBItem{}).Where("name = ?", "it's").Limit(10).Find(&[]SQLDBItem{})
	})
	if !strings.Contains(sql, `name = 'it\'s'`) || !strings.Contains(sql, "LIMIT 10") || strings.Contains(sql, "$p") {
		t.Errorf("ToSQL = %q", sql)
	}

	sql = db.ToSQL(func(tx *gorm.DB) *gorm.DB {
		return tx.Model(&SQLDBItem{}).Where("name = ?", "x").Updates(map[string]interface{}{"name": "y"})
	})
	if !strings.Contains(sql, "`name`='y'") || !strings.Contains(sql, "`updated_at`=d'") {
		t.Errorf("ToSQL update = %q", sql)
	}
}

// TestRowScanSelectOrder checks that Row().Scan assigns columns in SELECT
// order (rows are objects on the wire, whose key order is lost).
func TestRowScanSelectOrder(t *testing.T) {
	db := openSQLDBTestDB(t, &gorm.Config{})
	if err := db.Create(&SQLDBItem{Name: "zed"}).Error; err != nil {
		t.Fatal(err)
	}
	var name string
	var count int64
	err := db.Model(&SQLDBItem{}).Select("name, count() AS cnt").Where("name = ?", "zed").Group("name").Row().Scan(&name, &count)
	if err != nil || name != "zed" || count != 1 {
		t.Errorf("Row().Scan = (%q, %d), %v; want (\"zed\", 1)", name, count, err)
	}
}
