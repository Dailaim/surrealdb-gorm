package surrealdb_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"

	"github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/models"
)

// traceCapture is a GORM logger that records every Trace call: one line per
// statement the driver sends, as GORM's own logger would print it.
type traceCapture struct {
	mu    sync.Mutex
	lines []string
	errs  []error
}

func (c *traceCapture) LogMode(logger.LogLevel) logger.Interface      { return c }
func (c *traceCapture) Info(context.Context, string, ...interface{})  {}
func (c *traceCapture) Warn(context.Context, string, ...interface{})  {}
func (c *traceCapture) Error(context.Context, string, ...interface{}) {}
func (c *traceCapture) Trace(_ context.Context, _ time.Time, fc func() (string, int64), err error) {
	sql, _ := fc()
	c.mu.Lock()
	c.lines = append(c.lines, sql)
	c.errs = append(c.errs, err)
	c.mu.Unlock()
}

func (c *traceCapture) take() ([]string, []error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l, e := c.lines, c.errs
	c.lines, c.errs = nil, nil
	return l, e
}

type LogShelf struct {
	gorm.Model
	Name  string
	Code  string
	Books []LogBook
}

type LogNote struct {
	models.BaseModel
	Text string
}

type LogBook struct {
	gorm.Model
	Title      string
	LogShelfID uint
}

// Every statement is logged exactly once, with the SurrealQL the driver sends
// (values inlined by Dialector.Explain), in execution order.
func TestLoggerOneLinePerStatement(t *testing.T) {
	capture := &traceCapture{}
	db, err := gorm.Open(surrealdb.Open(testDSN()), &gorm.Config{SkipDefaultTransaction: true, Logger: capture})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	m := db.Migrator()
	_ = m.DropTable(&LogShelf{}, &LogBook{}, &LogNote{})
	if err := db.AutoMigrate(&LogShelf{}, &LogBook{}, &LogNote{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = m.DropTable(&LogShelf{}, &LogBook{}, &LogNote{}) })
	capture.take()

	step := func(name string, want int, run func() error, check func(lines []string, errs []error)) {
		t.Helper()
		if err := run(); err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("%s: %v", name, err)
		}
		lines, errs := capture.take()
		for _, l := range lines {
			t.Logf("%s: %s", name, l)
		}
		if len(lines) != want {
			t.Errorf("%s: %d log lines, want %d: %q", name, len(lines), want, lines)
			return
		}
		if check != nil {
			check(lines, errs)
		}
	}
	contains := func(name, sub string) func([]string, []error) {
		return func(lines []string, _ []error) {
			if !strings.Contains(lines[len(lines)-1], sub) {
				t.Errorf("%s: last line %q does not contain %q", name, lines[len(lines)-1], sub)
			}
		}
	}

	shelf := LogShelf{Name: "s1", Code: "c1"}
	step("Create", 1, func() error { return db.Create(&shelf).Error }, contains("Create", "INSERT INTO `log_shelves`"))
	books := []LogBook{{Title: "a", LogShelfID: shelf.ID}, {Title: "b", LogShelfID: shelf.ID}}
	step("CreateBatch", 1, func() error { return db.Create(&books).Error }, contains("CreateBatch", "'title': 'b'"))
	note := LogNote{Text: "n1"}
	step("CreateRecordID", 1, func() error { return db.Create(&note).Error }, contains("CreateRecordID", "CREATE `log_notes` CONTENT"))
	step("Upsert", 1, func() error {
		note.Text = "n2"
		return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&note).Error
	}, contains("Upsert", "'n2'"))

	var shelves []LogShelf
	step("Find", 1, func() error { return db.Where("name = ?", "s1").Find(&shelves).Error },
		contains("Find", "'s1'"))
	var one LogShelf
	step("First", 1, func() error { return db.First(&one, shelf.ID).Error }, contains("First", "LIMIT 1"))
	step("FirstNotFound", 1, func() error { return db.Where("name = ?", "nope").First(&one).Error },
		func(_ []string, errs []error) {
			if !errors.Is(errs[0], gorm.ErrRecordNotFound) {
				t.Errorf("FirstNotFound: logged error %v, want ErrRecordNotFound", errs[0])
			}
		})
	var n int64
	step("Count", 1, func() error { return db.Model(&LogShelf{}).Count(&n).Error }, contains("Count", "count()"))
	step("Update", 1, func() error { return db.Model(&shelf).Update("name", "s2").Error }, contains("Update", "'s2'"))
	step("Updates", 1, func() error {
		return db.Model(&LogShelf{}).Where("code = ?", "c1").Updates(map[string]interface{}{"name": "s3"}).Error
	}, contains("Updates", "'s3'"))
	step("Save", 1, func() error { shelf.Name = "s4"; return db.Save(&shelf).Error }, nil)

	var withBooks []LogShelf
	step("Preload", 2, func() error { return db.Preload("Books").Find(&withBooks).Error },
		func(lines []string, _ []error) {
			// GORM's order: the preload statement runs (and is logged) inside
			// the main statement's processor, before the main one is logged.
			if !strings.Contains(lines[0], "log_books") || !strings.Contains(lines[1], "log_shelves") {
				t.Errorf("Preload: order %q", lines)
			}
		})

	var titles []string
	step("Raw", 1, func() error { return db.Raw("SELECT * FROM log_books WHERE title = ?", "a").Scan(&withBooks).Error },
		contains("Raw", "'a'"))
	step("Pluck", 1, func() error { return db.Model(&LogBook{}).Pluck("title", &titles).Error }, nil)
	step("Exec", 1, func() error { return db.Exec("UPDATE log_books SET title = ? WHERE title = ?", "z", "b").Error },
		contains("Exec", "'z'"))
	step("Rows", 1, func() error {
		rows, err := db.Model(&LogBook{}).Where("title = ?", "z").Rows()
		if err == nil {
			rows.Close()
		}
		return err
	}, contains("Rows", "'z'"))
	step("Transaction", 2, func() error {
		return db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&LogBook{Title: "tx", LogShelfID: shelf.ID}).Error; err != nil {
				return err
			}
			return tx.Where("title = ?", "tx").Find(&[]LogBook{}).Error
		})
	}, nil)
	step("Delete", 1, func() error { return db.Delete(&LogBook{}, "title = ?", "tx").Error }, contains("Delete", "'tx'"))
	step("DeleteByPK", 1, func() error { return db.Delete(&shelf).Error }, nil)
	step("Error", 1, func() error {
		_ = db.Exec("THROW 'boom'").Error
		return nil
	}, func(_ []string, errs []error) {
		if errs[0] == nil {
			t.Errorf("Error: logged without the error")
		}
	})
}

// A DryRun Exec only builds the statement: nothing is sent, and Statement.SQL
// keeps the text as given (db.ToSQL / Dialector.Explain comparisons).
func TestDryRunExecSendsNothing(t *testing.T) {
	db := setupDB(t)
	_ = db.Migrator().DropTable(&LogBook{})
	if err := db.AutoMigrate(&LogBook{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	t.Cleanup(func() { _ = db.Migrator().DropTable(&LogBook{}) })
	stmt := db.Session(&gorm.Session{DryRun: true}).Exec("CREATE log_books SET title = ?", "dry").Statement
	if got := stmt.SQL.String(); got != "CREATE log_books SET title = $p1" {
		t.Errorf("Statement.SQL = %q", got)
	}
	var n int64
	if err := db.Model(&LogBook{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("DryRun Exec wrote %d records (%v)", n, err)
	}
}
