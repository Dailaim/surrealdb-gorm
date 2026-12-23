package surrealdb_test

import (
	"errors"
	"testing"

	"gorm.io/gorm"
)

// TestTransactionRawReads verifies that raw-row reads inside db.Transaction(...)
// run on the open transaction: tx.Raw(...).Scan/Rows/Row and tx.Model(...).Rows()
// see records created earlier in the same transaction (read-your-own-writes),
// and those records are gone after a rollback.
func TestTransactionRawReads(t *testing.T) {
	db := setupDB(t)
	if err := db.AutoMigrate(&Account{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	t.Cleanup(func() { db.Exec("DELETE FROM accounts") })

	type ownerBalance struct {
		Owner   string
		Balance int
	}
	errRollback := errors.New("rollback on purpose")

	err := db.Transaction(func(tx *gorm.DB) error {
		for _, a := range []Account{{Owner: "txraw_a", Balance: 10}, {Owner: "txraw_b", Balance: 20}} {
			if err := tx.Create(&a).Error; err != nil {
				t.Fatalf("create %s: %v", a.Owner, err)
			}
		}

		t.Run("Scan into int", func(t *testing.T) {
			var n int
			if err := tx.Raw("SELECT count() FROM accounts WHERE owner IN ? GROUP ALL",
				[]string{"txraw_a", "txraw_b"}).Scan(&n).Error; err != nil {
				t.Fatalf("Scan: %v", err)
			}
			if n != 2 {
				t.Fatalf("count inside tx: want 2, got %d", n)
			}
		})

		t.Run("Scan into struct", func(t *testing.T) {
			var ob ownerBalance
			if err := tx.Raw("SELECT owner, balance FROM accounts WHERE owner = ?", "txraw_b").
				Scan(&ob).Error; err != nil {
				t.Fatalf("Scan: %v", err)
			}
			if ob.Owner != "txraw_b" || ob.Balance != 20 {
				t.Fatalf("want {txraw_b 20}, got %+v", ob)
			}
		})

		t.Run("Scan into slice", func(t *testing.T) {
			var obs []ownerBalance
			if err := tx.Raw("SELECT owner, balance FROM accounts WHERE owner IN ? ORDER BY balance",
				[]string{"txraw_a", "txraw_b"}).Scan(&obs).Error; err != nil {
				t.Fatalf("Scan: %v", err)
			}
			if len(obs) != 2 || obs[0].Owner != "txraw_a" || obs[1].Balance != 20 {
				t.Fatalf("want [txraw_a txraw_b], got %+v", obs)
			}
		})

		t.Run("Raw Rows", func(t *testing.T) {
			rows, err := tx.Raw("SELECT owner, balance FROM accounts WHERE owner IN ? ORDER BY balance",
				[]string{"txraw_a", "txraw_b"}).Rows()
			if err != nil {
				t.Fatalf("Rows: %v", err)
			}
			defer rows.Close()
			var got []ownerBalance
			for rows.Next() {
				var ob ownerBalance
				if err := tx.ScanRows(rows, &ob); err != nil {
					t.Fatalf("ScanRows: %v", err)
				}
				got = append(got, ob)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("rows.Err: %v", err)
			}
			if len(got) != 2 || got[0].Owner != "txraw_a" {
				t.Fatalf("want 2 rows starting with txraw_a, got %+v", got)
			}
		})

		t.Run("Raw Row", func(t *testing.T) {
			var balance int
			if err := tx.Raw("SELECT VALUE balance FROM accounts WHERE owner = ?", "txraw_a").
				Row().Scan(&balance); err != nil {
				t.Fatalf("Row.Scan: %v", err)
			}
			if balance != 10 {
				t.Fatalf("balance: want 10, got %d", balance)
			}
		})

		t.Run("Model Rows", func(t *testing.T) {
			rows, err := tx.Model(&Account{}).Where("owner = ?", "txraw_b").Rows()
			if err != nil {
				t.Fatalf("Rows: %v", err)
			}
			defer rows.Close()
			var got []Account
			for rows.Next() {
				var a Account
				if err := tx.ScanRows(rows, &a); err != nil {
					t.Fatalf("ScanRows: %v", err)
				}
				got = append(got, a)
			}
			if len(got) != 1 || got[0].Owner != "txraw_b" || got[0].Balance != 20 {
				t.Fatalf("want one txraw_b/20, got %+v", got)
			}
		})

		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("expected rollback error, got %v", err)
	}

	var n int
	if err := db.Raw("SELECT count() FROM accounts WHERE owner IN ? GROUP ALL",
		[]string{"txraw_a", "txraw_b"}).Scan(&n).Error; err != nil {
		t.Fatalf("Scan after rollback: %v", err)
	}
	if n != 0 {
		t.Fatalf("after rollback: want 0 records, got %d", n)
	}
}

// TestTransactionRawReadsCommit verifies that a raw read inside a committed
// transaction sees its own write, and that the write is visible afterwards.
func TestTransactionRawReadsCommit(t *testing.T) {
	db := setupDB(t)
	if err := db.AutoMigrate(&Account{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	t.Cleanup(func() { db.Exec("DELETE FROM accounts") })

	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&Account{Owner: "txraw_commit", Balance: 5}).Error; err != nil {
			return err
		}
		var balance int
		if err := tx.Raw("SELECT VALUE balance FROM accounts WHERE owner = ?", "txraw_commit").
			Scan(&balance).Error; err != nil {
			return err
		}
		if balance != 5 {
			t.Errorf("inside tx: want balance 5, got %d", balance)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("transaction: %v", err)
	}

	var n int
	if err := db.Raw("SELECT count() FROM accounts WHERE owner = ? GROUP ALL", "txraw_commit").
		Scan(&n).Error; err != nil {
		t.Fatalf("Scan after commit: %v", err)
	}
	if n != 1 {
		t.Fatalf("after commit: want 1 record, got %d", n)
	}
}

// TestModelRows verifies db.Model(...).Rows() builds a real SELECT (it used to
// send an empty query) and skips soft-deleted records like Find does.
func TestModelRows(t *testing.T) {
	db := setupDB(t)
	if err := db.AutoMigrate(&Account{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	t.Cleanup(func() { db.Exec("DELETE FROM accounts") })

	keep := Account{Owner: "modelrows_keep", Balance: 1}
	gone := Account{Owner: "modelrows_gone", Balance: 2}
	for _, a := range []*Account{&keep, &gone} {
		if err := db.Create(a).Error; err != nil {
			t.Fatalf("create: %v", err)
		}
	}
	if err := db.Delete(&gone).Error; err != nil {
		t.Fatalf("soft delete: %v", err)
	}

	rows, err := db.Model(&Account{}).Where("owner IN ?", []string{"modelrows_keep", "modelrows_gone"}).Rows()
	if err != nil {
		t.Fatalf("Rows: %v", err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var a Account
		if err := db.ScanRows(rows, &a); err != nil {
			t.Fatalf("ScanRows: %v", err)
		}
		got = append(got, a.Owner)
	}
	if len(got) != 1 || got[0] != "modelrows_keep" {
		t.Fatalf("want [modelrows_keep], got %v", got)
	}
}
