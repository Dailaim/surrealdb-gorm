package surrealdb

import (
	"strings"
	"testing"

	"gorm.io/gorm"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// fakeDialector is a non-SurrealDB dialector used to check the *Of accessors
// reject a *gorm.DB opened with another driver.
type fakeDialector struct{ gorm.Dialector }

func expectPanic(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic containing %q", want)
		}
		var msg string
		switch v := r.(type) {
		case error:
			msg = v.Error()
		case string:
			msg = v
		}
		if !strings.Contains(msg, want) {
			t.Fatalf("panic %q does not contain %q", msg, want)
		}
	}()
	f()
}

func TestDialectorOfAndMigratorOf(t *testing.T) {
	d := &Dialector{}
	db := &gorm.DB{Config: &gorm.Config{Dialector: d}, Statement: &gorm.Statement{}}
	db.Statement.DB = db

	if got := DialectorOf(db); got != d {
		t.Fatalf("DialectorOf returned %p, want %p", got, d)
	}
	m := MigratorOf(db)
	if m.Dialector != d || m.DB == nil {
		t.Fatalf("MigratorOf returned a migrator not bound to the driver: %+v", m.Config)
	}

	other := &gorm.DB{Config: &gorm.Config{Dialector: fakeDialector{}}, Statement: &gorm.Statement{}}
	expectPanic(t, "not opened with the SurrealDB driver", func() { DialectorOf(other) })
	expectPanic(t, "not opened with the SurrealDB driver", func() { MigratorOf(other) })
	expectPanic(t, "nil *gorm.DB", func() { DialectorOf(nil) })
}

func TestRelateArgumentErrors(t *testing.T) {
	a, _ := TypesM.ParseRecordID("person:a")
	b, _ := TypesM.ParseRecordID("person:b")

	other := &gorm.DB{Config: &gorm.Config{Dialector: fakeDialector{}}, Statement: &gorm.Statement{}}
	if _, err := Relate(other, a, "knows", b, nil); err == nil || !strings.Contains(err.Error(), "not opened with the SurrealDB driver") {
		t.Fatalf("expected wrong-driver error, got %v", err)
	}

	db := &gorm.DB{Config: &gorm.Config{Dialector: &Dialector{}}, Statement: &gorm.Statement{}}
	if _, err := Relate(db, nil, "knows", b, nil); err == nil {
		t.Fatal("expected error for nil from")
	}
	if _, err := Relate(db, a, "knows", nil, nil); err == nil {
		t.Fatal("expected error for nil to")
	}
	if _, err := Relate(db, a, "", b, nil); err == nil {
		t.Fatal("expected error for empty edge")
	}
	if _, err := Relate(db, a, "knows", b, nil); err == nil || !strings.Contains(err.Error(), "connection not initialized") {
		t.Fatalf("expected connection error, got %v", err)
	}
}
