package surrealdb

import (
	"strings"
	"sync"
	"testing"

	"gorm.io/gorm/schema"
)

type fkuCompany struct {
	ID   uint
	Name string
}

type fkuUser struct {
	ID        uint
	CompanyID *uint
	Company   *fkuCompany `gorm:"constraint:OnUpdate:CASCADE,OnDelete:SET NULL"`
}

type fkuMember struct {
	ID       uint
	Refer    uint
	Profiles []fkuProfile `gorm:"foreignKey:MemberRefer;references:Refer;constraint:OnDelete:RESTRICT"`
}

type fkuProfile struct {
	ID          uint
	MemberRefer uint
}

func fkConstraint(t *testing.T, model any, rel string) *schema.Constraint {
	t.Helper()
	s, err := schema.Parse(model, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	r := s.Relationships.Relations[rel]
	if r == nil {
		t.Fatalf("no relation %s", rel)
	}
	c := r.ParseConstraint()
	if c == nil {
		t.Fatalf("no constraint for %s", rel)
	}
	return c
}

func TestForeignKeyEventsByID(t *testing.T) {
	c := fkConstraint(t, &fkuUser{}, "Company")
	fk, err := newForeignKey(nil, c, "fku_users")
	if err != nil {
		t.Fatal(err)
	}
	if fk.Name != "fk_fku_users_company" || fk.RefTable != "fku_companies" || len(fk.RefKey) != 1 {
		t.Fatalf("unexpected spec %+v", fk)
	}
	child := fk.childEvent()
	for _, want := range []string{
		"DEFINE EVENT OVERWRITE `fk_fku_users_company` ON `fku_users`",
		"$event != 'DELETE' AND ($event = 'CREATE' OR $before.`company_id` != $after.`company_id`)",
		"$after.`company_id` != NONE AND $after.`company_id` != NULL",
		"!record::exists(type::record('fku_companies', $after.`company_id`))",
		"THROW 'foreign key constraint fk_fku_users_company violated: ",
	} {
		if !strings.Contains(child, want) {
			t.Errorf("child event lacks %q:\n%s", want, child)
		}
	}
	// SET NULL on delete; the referenced column is the record id, which never
	// changes, so OnUpdate needs no event.
	parent := fk.parentEvent()
	for _, want := range []string{
		"DEFINE EVENT OVERWRITE `fk_fku_users_company__parent` ON `fku_companies` WHEN $event = 'DELETE' THEN",
		"UPDATE `fku_users` SET `company_id` = NONE WHERE `company_id` = record::id($before.id);",
	} {
		if !strings.Contains(parent, want) {
			t.Errorf("parent event lacks %q:\n%s", want, parent)
		}
	}
	if strings.Contains(parent, "'UPDATE'") {
		t.Errorf("parent event reacts to updates of an id:\n%s", parent)
	}
	// The COMMENT round-trips the spec.
	got := parseForeignKeyEvent(child)
	if got == nil || got.Name != fk.Name || got.RefTable != fk.RefTable || got.OnDelete != "SET NULL" {
		t.Fatalf("parseForeignKeyEvent = %+v", got)
	}
	if parseForeignKeyEvent("DEFINE EVENT x ON t WHEN true THEN {} COMMENT 'other'") != nil {
		t.Error("an ordinary event parsed as a foreign key")
	}
}

func TestForeignKeyEventsByColumn(t *testing.T) {
	c := fkConstraint(t, &fkuMember{}, "Profiles")
	fk, err := newForeignKey(nil, c, "fku_profiles")
	if err != nil {
		t.Fatal(err)
	}
	if fk.RefKey != nil {
		t.Fatalf("refer is not the key: %+v", fk)
	}
	child := fk.childEvent()
	if want := "array::len(SELECT VALUE id FROM `fku_members` WHERE `refer` = $after.`member_refer` LIMIT 1) = 0"; !strings.Contains(child, want) {
		t.Errorf("child event lacks %q:\n%s", want, child)
	}
	parent := fk.parentEvent()
	if want := "IF array::len(SELECT VALUE id FROM `fku_profiles` WHERE `member_refer` = $before.`refer` LIMIT 1) > 0 { THROW"; !strings.Contains(parent, want) {
		t.Errorf("parent event lacks %q:\n%s", want, parent)
	}

	c.OnDelete, c.OnUpdate = "", "cascade"
	fk, _ = newForeignKey(nil, c, "fku_profiles")
	parent = fk.parentEvent()
	for _, want := range []string{
		"WHEN ($event = 'UPDATE' AND ($before.`refer` != $after.`refer`))",
		"UPDATE `fku_profiles` SET `member_refer` = $after.`refer` WHERE `member_refer` = $before.`refer`;",
	} {
		if !strings.Contains(parent, want) {
			t.Errorf("parent event lacks %q:\n%s", want, parent)
		}
	}
	c.OnUpdate = ""
	fk, _ = newForeignKey(nil, c, "fku_profiles")
	if ev := fk.parentEvent(); ev != "" {
		t.Errorf("no action, yet a parent event: %s", ev)
	}
	c.OnDelete = "SET BOGUS"
	if _, err := newForeignKey(nil, c, "fku_profiles"); err == nil {
		t.Error("unknown action accepted")
	}
}

type fkuOrder struct {
	ID       uint
	CouponID string
	Coupon   *fkuCompany `gorm:"foreignKey:CouponID"`
}

// A Go string foreign key to an integer id is stored as a string: the check
// casts it, and "" means no reference.
func TestForeignKeyStringToIntKey(t *testing.T) {
	fk, err := newForeignKey(nil, fkConstraint(t, &fkuOrder{}, "Coupon"), "fku_orders")
	if err != nil {
		t.Fatal(err)
	}
	child := fk.childEvent()
	for _, want := range []string{
		"$after.`coupon_id` != ''",
		"type::record('fku_companies', <int> $after.`coupon_id`)",
	} {
		if !strings.Contains(child, want) {
			t.Errorf("child event lacks %q:\n%s", want, child)
		}
	}
	fk.OnDelete = "CASCADE"
	if want := "DELETE `fku_orders` WHERE `coupon_id` = <string> record::id($before.id);"; !strings.Contains(fk.parentEvent(), want) {
		t.Errorf("parent event lacks %q:\n%s", want, fk.parentEvent())
	}
}

func TestRetargetDefinition(t *testing.T) {
	cases := map[string]string{
		"DEFINE TABLE old TYPE ANY SCHEMALESS PERMISSIONS NONE":                             "DEFINE TABLE `new` TYPE ANY SCHEMALESS PERMISSIONS NONE",
		"DEFINE FIELD name ON old TYPE none | string ASSERT string::len($value ?? '') <= 5": "DEFINE FIELD name ON `new` TYPE none | string ASSERT string::len($value ?? '') <= 5",
		"DEFINE INDEX idx ON TABLE `old` FIELDS a, b UNIQUE":                                "DEFINE INDEX idx ON TABLE `new` FIELDS a, b UNIQUE",
		"DEFINE EVENT e ON old WHEN $event = 'CREATE' THEN { CREATE log SET on = 'old' }":   "DEFINE EVENT e ON `new` WHEN $event = 'CREATE' THEN { CREATE log SET on = 'old' }",
		"SELECT 1": "",
	}
	for in, want := range cases {
		if got := retargetDefinition(in, "new"); got != want {
			t.Errorf("retargetDefinition(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStringSizeLimit(t *testing.T) {
	type M struct {
		A string `gorm:"size:100"`
		B string `gorm:"type:varchar(20)"`
		C string `gorm:"type:VARCHAR(255) NOT NULL"`
		D string `gorm:"type:text"`
		E string `gorm:"type:char(3)"`
		F string
		G int `gorm:"size:32"`
	}
	d := &Dialector{}
	for name, want := range map[string]int{"A": 100, "B": 20, "C": 255, "D": 0, "E": 0, "F": 0, "G": 0} {
		f := parseField(t, &M{}, name)
		if got := stringSizeLimit(f, d.DataTypeOf(f)); got != want {
			t.Errorf("stringSizeLimit(%s) = %d, want %d", name, got, want)
		}
	}
	def := fieldDefinition(d, "m", parseField(t, &M{}, "A"), "IF NOT EXISTS", false)
	if !strings.Contains(def, "ASSERT "+lengthAssert(100)) {
		t.Errorf("definition lacks the length assert: %s", def)
	}
	if n, ok := parseLengthAssert(def); !ok || n != 100 {
		t.Errorf("parseLengthAssert = %d %v", n, ok)
	}
	type N struct {
		A string `gorm:"size:10;not null"`
		B string `gorm:"size:10;assert:$value != 'x'"`
	}
	if def := fieldDefinition(d, "n", parseField(t, &N{}, "A"), "IF NOT EXISTS", false); !strings.Contains(def, "ASSERT $value != NONE AND $value != NULL AND "+lengthAssert(10)) {
		t.Errorf("not null + size: %s", def)
	}
	if def := fieldDefinition(d, "n", parseField(t, &N{}, "B"), "IF NOT EXISTS", false); !strings.Contains(def, "ASSERT ($value != 'x') AND "+lengthAssert(10)) {
		t.Errorf("assert + size: %s", def)
	}
}

func TestIndexOptionAndViews(t *testing.T) {
	if got := parseIndexDefinition("DEFINE INDEX i ON t FIELDS a UNIQUE CONCURRENTLY").Option(); got != "" {
		t.Errorf("unique option = %q", got)
	}
	if got := parseIndexDefinition("DEFINE INDEX i ON t FIELDS a FULLTEXT ANALYZER x BM25").Option(); got != "FULLTEXT ANALYZER x BM25" {
		t.Errorf("fulltext option = %q", got)
	}
	if !isViewDefinition("DEFINE TABLE v TYPE ANY SCHEMALESS AS SELECT * FROM users WHERE age > 20 PERMISSIONS NONE") {
		t.Error("view not detected")
	}
	if isViewDefinition("DEFINE TABLE users TYPE ANY SCHEMALESS PERMISSIONS NONE COMMENT 'AS SELECT'") {
		t.Error("table detected as a view")
	}
}
