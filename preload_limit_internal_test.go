package surrealdb

import (
	"strings"
	"sync"
	"testing"

	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"
)

func TestPreloadLimitBlock(t *testing.T) {
	got := preloadLimitBlock([]string{"user_id"}, 5)
	for _, want := range []string{
		"{ LET $gorm_rows = (?); RETURN ",
		"array::distinct(array::map($gorm_rows, |$r| $r.`user_id`))",
		"array::slice(array::filter($gorm_rows, |$r| $r.`user_id` = $k), 0, 5)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("block lacks %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "?") != 1 {
		t.Errorf("block must have exactly one placeholder:\n%s", got)
	}
	got = preloadLimitBlock([]string{"a", "b"}, 2)
	if !strings.Contains(got, "|$r| [$r.`a`, $r.`b`] = $k") {
		t.Errorf("composite partition key:\n%s", got)
	}
}

func TestSplitRowNumberLimit(t *testing.T) {
	other := clause.Eq{Column: "x", Value: 1}
	n, rest, ok := splitRowNumberLimit([]clause.Expression{
		other,
		clause.Expr{SQL: "? <= ?", Vars: []interface{}{clause.Column{Name: preloadRowNumberColumn}, 3}},
	})
	if !ok || n != 3 || len(rest) != 1 {
		t.Fatalf("got %d %v %v", n, rest, ok)
	}
	if _, _, ok := splitRowNumberLimit([]clause.Expression{other}); ok {
		t.Error("found a limit in an ordinary WHERE")
	}
}

type fkuCBlog struct {
	ID         uint      `gorm:"primaryKey"`
	Locale     string    `gorm:"primaryKey"`
	SharedTags []fkuCTag `gorm:"many2many:fku_shared_blog_tags;ForeignKey:id;References:id"`
}

type fkuCTag struct {
	ID     uint   `gorm:"primaryKey"`
	Locale string `gorm:"primaryKey"`
}

// A foreign key to `id` alone of a table keyed by [id, locale] compares the
// id part of the record key, not the whole array.
func TestForeignKeyEventsPartialCompositeKey(t *testing.T) {
	s, err := schema.Parse(&fkuCBlog{}, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	rel := s.Relationships.Relations["SharedTags"]
	if rel == nil || rel.JoinTable == nil {
		t.Fatal("no join table")
	}
	checked := 0
	for _, c := range rel.JoinTable.Relationships.Relations {
		cons := c.ParseConstraint()
		if cons == nil {
			continue
		}
		fk, err := newForeignKey(nil, cons, "fku_shared_blog_tags")
		if err != nil {
			t.Fatal(err)
		}
		if fk.RefKey != nil || fk.IDPart == nil || *fk.IDPart != 0 {
			t.Fatalf("spec %+v", fk)
		}
		child := fk.childEvent()
		if want := "WHERE record::id(id)[0] = $after."; !strings.Contains(child, want) {
			t.Errorf("child event lacks %q:\n%s", want, child)
		}
		if got := parseForeignKeyEvent(child); got == nil || got.IDPart == nil || *got.IDPart != 0 {
			t.Errorf("IDPart does not round-trip: %+v", got)
		}
		checked++
	}
	if checked != 2 {
		t.Errorf("checked %d join table constraints, want 2", checked)
	}
}
