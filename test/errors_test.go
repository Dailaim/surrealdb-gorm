package surrealdb_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	sdk "github.com/surrealdb/surrealdb.go/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/models"
)

// Integration tests for the sentinel errors in errors.go: each one is
// triggered against a real server and matched with errors.Is.

var allSentinels = []error{
	surrealdb.ErrUniqueViolation,
	surrealdb.ErrRecordExists,
	surrealdb.ErrSchemaViolation,
	surrealdb.ErrParse,
	surrealdb.ErrPermission,
	surrealdb.ErrTransactionConflict,
	surrealdb.ErrThrown,
	surrealdb.ErrQueryTimeout,
	surrealdb.ErrTableNotFound,
	surrealdb.ErrNotExecuted,
}

// assertSentinel checks that err matches want, no other sentinel, and is still
// an *surrealdb.Error for errors.As.
func assertSentinel(t *testing.T, err, want error) {
	t.Helper()
	if err == nil {
		t.Fatalf("want %v, got nil", want)
	}
	if !errors.Is(err, want) {
		t.Fatalf("errors.Is(err, %v) = false; err = %v", want, err)
	}
	for _, other := range allSentinels {
		if other != want && errors.Is(err, other) {
			t.Errorf("errors.Is(err, %v) = true, want only %v; err = %v", other, want, err)
		}
	}
	var serr *surrealdb.Error
	if !errors.As(err, &serr) {
		t.Errorf("errors.As(*surrealdb.Error) failed for %T: %v", err, err)
	}
}

func quietDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(surrealdb.Open(testDSN()), &gorm.Config{
		SkipDefaultTransaction: true,
		Logger:                 logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	return db
}

type ErrUniqueUser struct {
	models.BaseModel
	Email string `json:"email" gorm:"uniqueIndex:idx_err_unique_email"`
}

func TestErrUniqueViolation(t *testing.T) {
	db := quietDB(t)
	db.Exec("REMOVE TABLE IF EXISTS err_unique_users")
	if err := db.AutoMigrate(&ErrUniqueUser{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS err_unique_users") })

	if err := db.Create(&ErrUniqueUser{Email: "a@x.io"}).Error; err != nil {
		t.Fatalf("first create: %v", err)
	}
	assertSentinel(t, db.Create(&ErrUniqueUser{Email: "a@x.io"}).Error, surrealdb.ErrUniqueViolation)
	assertSentinel(t, db.CreateInBatches([]ErrUniqueUser{{Email: "b@x.io"}, {Email: "a@x.io"}}, 10).Error, surrealdb.ErrUniqueViolation)
	assertSentinel(t, db.Exec("CREATE err_unique_users SET email = 'a@x.io'").Error, surrealdb.ErrUniqueViolation)

	other := ErrUniqueUser{Email: "c@x.io"}
	if err := db.Create(&other).Error; err != nil {
		t.Fatalf("create c: %v", err)
	}
	assertSentinel(t, db.Model(&other).Update("email", "a@x.io").Error, surrealdb.ErrUniqueViolation)
}

func TestErrRecordExists(t *testing.T) {
	db := quietDB(t)
	db.Exec("REMOVE TABLE IF EXISTS err_exists")
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS err_exists") })

	if err := db.Exec("CREATE err_exists:1 SET n = 1").Error; err != nil {
		t.Fatalf("first create: %v", err)
	}
	assertSentinel(t, db.Exec("CREATE err_exists:1 SET n = 2").Error, surrealdb.ErrRecordExists)
	assertSentinel(t, db.Exec("INSERT INTO err_exists { id: err_exists:1, n: 3 }").Error, surrealdb.ErrRecordExists)
	var out []map[string]any
	assertSentinel(t, db.Raw("CREATE err_exists:1 SET n = 4").Scan(&out).Error, surrealdb.ErrRecordExists)
}

func TestErrSchemaViolation(t *testing.T) {
	db := quietDB(t)
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS err_schema") })
	if err := db.Exec(`REMOVE TABLE IF EXISTS err_schema;
		DEFINE TABLE err_schema SCHEMAFULL;
		DEFINE FIELD age ON err_schema TYPE int;
		DEFINE FIELD email ON err_schema TYPE option<string> ASSERT $value = NONE OR string::is_email($value);
		DEFINE FIELD code ON err_schema TYPE option<string> READONLY;`).Error; err != nil {
		t.Fatalf("define: %v", err)
	}

	// Type coercion.
	assertSentinel(t, db.Exec("CREATE err_schema SET age = 'x'").Error, surrealdb.ErrSchemaViolation)
	// Required field missing.
	assertSentinel(t, db.Exec("CREATE err_schema SET email = 'a@b.co'").Error, surrealdb.ErrSchemaViolation)
	// ASSERT failed.
	assertSentinel(t, db.Exec("CREATE err_schema SET age = 1, email = 'nope'").Error, surrealdb.ErrSchemaViolation)
	// Undefined field on a SCHEMAFULL table.
	assertSentinel(t, db.Exec("CREATE err_schema SET age = 1, bogus = 2").Error, surrealdb.ErrSchemaViolation)
	// READONLY field changed.
	if err := db.Exec("CREATE err_schema:ro SET age = 1, code = 'a'").Error; err != nil {
		t.Fatalf("create ro: %v", err)
	}
	assertSentinel(t, db.Exec("UPDATE err_schema:ro SET code = 'b'").Error, surrealdb.ErrSchemaViolation)

	// Through GORM's Create callback.
	type ErrSchemaRow struct {
		models.BaseModel
		Age string `json:"age"`
	}
	assertSentinel(t, db.Table("err_schema").Create(&ErrSchemaRow{Age: "not a number"}).Error, surrealdb.ErrSchemaViolation)
}

func TestErrParse(t *testing.T) {
	db := quietDB(t)
	assertSentinel(t, db.Exec("SELEC * FROM nowhere").Error, surrealdb.ErrParse)
	var out []map[string]any
	assertSentinel(t, db.Raw("SELECT * FROM WHERE WHERE").Scan(&out).Error, surrealdb.ErrParse)
}

func TestErrPermission(t *testing.T) {
	admin := quietDB(t)
	if err := admin.Exec("DEFINE USER OVERWRITE err_viewer ON DATABASE PASSWORD 'err-pw' ROLES VIEWER").Error; err != nil {
		t.Fatalf("define user: %v", err)
	}
	t.Cleanup(func() { admin.Exec("REMOVE USER IF EXISTS err_viewer ON DATABASE") })

	// A fresh connection signed in as a database VIEWER.
	db := quietDB(t)
	conn := db.ConnPool.(*surrealdb.Dialector).Conn
	if _, err := conn.SignIn(context.Background(), sdk.Auth{
		Namespace: "test", Database: "test", Username: "err_viewer", Password: "err-pw",
	}); err != nil {
		t.Skipf("viewer sign-in not available (DSN namespace/database must be test/test): %v", err)
	}
	assertSentinel(t, db.Exec("DEFINE TABLE err_forbidden").Error, surrealdb.ErrPermission)
	assertSentinel(t, db.Exec("DEFINE FUNCTION fn::err_forbidden() { RETURN 1; }").Error, surrealdb.ErrPermission)
}

type ErrTxCounter struct {
	models.BaseModel
	N int `json:"n"`
}

func TestErrTransactionConflict(t *testing.T) {
	db := quietDB(t)
	db.Exec("REMOVE TABLE IF EXISTS err_tx_counters")
	if err := db.AutoMigrate(&ErrTxCounter{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS err_tx_counters") })
	c := ErrTxCounter{N: 0}
	if err := db.Create(&c).Error; err != nil {
		t.Fatalf("create: %v", err)
	}

	tx1 := db.Begin()
	tx2 := db.Begin()
	if tx1.Error != nil || tx2.Error != nil {
		t.Fatalf("begin: %v / %v", tx1.Error, tx2.Error)
	}
	if err := tx1.Model(&ErrTxCounter{}).Where("id = ?", c.ID).Update("n", 1).Error; err != nil {
		t.Fatalf("tx1 update: %v", err)
	}
	if err := tx2.Model(&ErrTxCounter{}).Where("id = ?", c.ID).Update("n", 2).Error; err != nil {
		t.Fatalf("tx2 update: %v", err)
	}
	if err := tx1.Commit().Error; err != nil {
		t.Fatalf("tx1 commit: %v", err)
	}
	assertSentinel(t, tx2.Commit().Error, surrealdb.ErrTransactionConflict)
}

type ErrThrownRow struct {
	models.BaseModel
	N int `json:"n"`
}

func TestErrThrown(t *testing.T) {
	db := quietDB(t)
	assertSentinel(t, db.Exec("THROW 'custom user error'").Error, surrealdb.ErrThrown)
	var out []map[string]any
	assertSentinel(t, db.Raw("THROW 'in raw'").Scan(&out).Error, surrealdb.ErrThrown)
	if err := db.Exec("DEFINE FUNCTION OVERWRITE fn::err_thrown() { THROW 'in fn'; }").Error; err != nil {
		t.Fatalf("define function: %v", err)
	}
	t.Cleanup(func() { db.Exec("REMOVE FUNCTION IF EXISTS fn::err_thrown") })
	assertSentinel(t, db.Exec("RETURN fn::err_thrown()").Error, surrealdb.ErrThrown)

	// A business rule in a DEFINE EVENT, hit by GORM's Create.
	db.Exec("REMOVE TABLE IF EXISTS err_thrown_rows")
	if err := db.AutoMigrate(&ErrThrownRow{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS err_thrown_rows") })
	if err := db.Exec("DEFINE EVENT OVERWRITE no_negative ON err_thrown_rows WHEN $after.n < 0 THEN { THROW 'n must not be negative' }").Error; err != nil {
		t.Fatalf("define event: %v", err)
	}
	err := db.Create(&ErrThrownRow{N: -1}).Error
	assertSentinel(t, err, surrealdb.ErrThrown)
	if !strings.Contains(err.Error(), "n must not be negative") {
		t.Errorf("the thrown text is not in Error(): %v", err)
	}
}

func TestErrQueryTimeout(t *testing.T) {
	db := quietDB(t)
	assertSentinel(t, db.Exec("SELECT * FROM sleep(2s) TIMEOUT 50ms").Error, surrealdb.ErrQueryTimeout)
	var out []map[string]any
	assertSentinel(t, db.Raw("SELECT * FROM sleep(2s) TIMEOUT 50ms").Scan(&out).Error, surrealdb.ErrQueryTimeout)
}

type ErrNeverMigrated struct {
	models.BaseModel
	N int `json:"n"`
}

func TestErrTableNotFound(t *testing.T) {
	db := quietDB(t)
	db.Exec("REMOVE TABLE IF EXISTS err_never_migrateds")
	var rows []ErrNeverMigrated
	err := db.Find(&rows).Error
	if err == nil {
		t.Skip("this server returns no rows for an undefined table")
	}
	assertSentinel(t, err, surrealdb.ErrTableNotFound)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		t.Error("an undefined table matched gorm.ErrRecordNotFound")
	}
	var out []map[string]any
	assertSentinel(t, db.Raw("SELECT * FROM err_never_migrateds").Scan(&out).Error, surrealdb.ErrTableNotFound)
}

func TestErrRecordNotFoundIsGORMs(t *testing.T) {
	db := quietDB(t)
	db.Exec("REMOVE TABLE IF EXISTS err_tx_counters")
	if err := db.AutoMigrate(&ErrTxCounter{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	t.Cleanup(func() { db.Exec("REMOVE TABLE IF EXISTS err_tx_counters") })
	var c ErrTxCounter
	err := db.First(&c, "n = ?", 12345).Error
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("want gorm.ErrRecordNotFound, got %v", err)
	}
	for _, s := range allSentinels {
		if errors.Is(err, s) {
			t.Errorf("not-found also matched %v", s)
		}
	}
}
