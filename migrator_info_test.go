package surrealdb

import (
	"sync"
	"testing"
	"time"

	"gorm.io/gorm/schema"
)

// parseField parses one field of a throwaway model for DataTypeOf / default tests.
func parseField(t *testing.T, model any, name string) *schema.Field {
	t.Helper()
	s, err := schema.Parse(model, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		t.Fatal(err)
	}
	f := s.LookUpField(name)
	if f == nil {
		t.Fatalf("no field %s", name)
	}
	return f
}

func TestDataTypeOfSQLTypeTags(t *testing.T) {
	type M struct {
		ID        string
		A         string    `gorm:"type:varchar(50)"`
		B         string    `gorm:"type:VARCHAR(255) NOT NULL"`
		C         string    `gorm:"type:text"`
		D         int64     `gorm:"type:bigint unsigned"`
		E         float64   `gorm:"type:double precision"`
		F         float64   `gorm:"type:decimal(10,2)"`
		G         bool      `gorm:"type:boolean"`
		H         time.Time `gorm:"type:timestamp with time zone"`
		I         []byte    `gorm:"type:bytea"`
		J         string    `gorm:"type:record<user>"`
		K         string    `gorm:"type:uuid"`
		L         time.Time `gorm:"type:time"`
		N         string    `gorm:"size:20"`
		O         string    `gorm:"type:\"a\" | \"b\""`
		P         string    `gorm:"type:character varying(20)"`
		Q         int       `gorm:"type:jsonb"`
		R         int       `gorm:"type:int"`
		S         time.Time `gorm:"type:datetime(3)"`
		Unchanged string
	}
	d := &Dialector{}
	want := map[string]string{
		"A": "string", "B": "string", "C": "string", "D": "int", "E": "float", "F": "decimal",
		"G": "bool", "H": "datetime", "I": "bytes", "J": "record<user>", "K": "uuid",
		"L": "datetime", "N": "string", "O": `"a" | "b"`, "P": "string", "Q": "int", "R": "int",
		"S": "datetime", "Unchanged": "string",
	}
	for name, w := range want {
		if got := d.DataTypeOf(parseField(t, &M{}, name)); got != w {
			t.Errorf("DataTypeOf(%s) = %q, want %q", name, got, w)
		}
	}
}

func TestDefaultExpr(t *testing.T) {
	type M struct {
		ID     string
		Age    int       `gorm:"default:18"`
		Price  float64   `gorm:"default:1.5"`
		Name   string    `gorm:"default:hello"`
		NameQ  string    `gorm:"default:'hello'"`
		NullS  string    `gorm:"default:'null'"`
		Null   string    `gorm:"default:null"`
		Quote  string    `gorm:"default:'it''s'"`
		Active bool      `gorm:"default:false"`
		On     bool      `gorm:"default:1"`
		At     time.Time `gorm:"default:CURRENT_TIMESTAMP"`
		At2    time.Time `gorm:"default:now()"`
		At3    time.Time `gorm:"default:'2024-01-02'"`
		UID    string    `gorm:"default:gen_random_uuid()"`
		Expr   string    `gorm:"default:rand::string(8)"`
		None   string
	}
	d := &Dialector{}
	cases := map[string]string{
		"Age": "18", "Price": "1.5", "Name": "'hello'", "NameQ": "'hello'",
		"NullS": "'null'", "Quote": `'it\'s'`, "Active": "false", "On": "true",
		"At": "time::now()", "At2": "time::now()", "At3": "d'2024-01-02'",
		"UID": "<string> rand::uuid::v4()", "Expr": "rand::string(8)",
	}
	for name, want := range cases {
		f := parseField(t, &M{}, name)
		got, ok := defaultExpr(f, d.DataTypeOf(f))
		if !ok || got != want {
			t.Errorf("defaultExpr(%s) = %q, %v; want %q", name, got, ok, want)
		}
	}
	for _, name := range []string{"Null", "None"} {
		f := parseField(t, &M{}, name)
		if got, ok := defaultExpr(f, d.DataTypeOf(f)); ok {
			t.Errorf("defaultExpr(%s) = %q, want no DEFAULT", name, got)
		}
	}
}

func TestFieldDefinitionDefaultAndComment(t *testing.T) {
	type M struct {
		ID   string
		Age  int    `gorm:"default:18;comment:my age"`
		Code string `gorm:"default:hello;comment:it's"`
	}
	d := &Dialector{}
	got := fieldDefinition(d, "ms", parseField(t, &M{}, "Age"), "IF NOT EXISTS", false)
	want := "DEFINE FIELD IF NOT EXISTS `age` ON `ms` TYPE option<int> DEFAULT 18 COMMENT 'my age'"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	got = fieldDefinition(d, "ms", parseField(t, &M{}, "Code"), "OVERWRITE", false)
	want = "DEFINE FIELD OVERWRITE `code` ON `ms` TYPE option<string> DEFAULT 'hello' COMMENT 'it\\'s'"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestParseFieldDefinition(t *testing.T) {
	f := parseFieldDefinition("DEFINE FIELD f ON u TYPE none | string DEFAULT 'hello world' COMMENT 'my c' PERMISSIONS FULL")
	if f.DataType != "string" || !f.Nullable || f.Default != "hello world" || !f.HasDefault || f.Comment != "my c" {
		t.Errorf("unexpected %+v", f)
	}
	f = parseFieldDefinition("DEFINE FIELD g ON u TYPE int DEFAULT 18 ASSERT $value >= 0 PERMISSIONS FULL")
	if f.DataType != "int" || f.Nullable || f.Default != "18" || f.HasComment {
		t.Errorf("unexpected %+v", f)
	}
	f = parseFieldDefinition("DEFINE FIELD r ON u TYPE option<record<user | team>> REFERENCE ON DELETE UNSET")
	if f.DataType != "record<user | team>" || !f.Nullable || f.HasDefault {
		t.Errorf("unexpected %+v", f)
	}
	f = parseFieldDefinition("DEFINE FIELD x ON u PERMISSIONS FULL")
	if f.DataType != "any" || !f.Nullable {
		t.Errorf("unexpected %+v", f)
	}
}

func TestParseIndexDefinition(t *testing.T) {
	d := parseIndexDefinition("DEFINE INDEX idx_name ON t FIELDS name, date UNIQUE")
	if len(d.Columns) != 2 || d.Columns[0] != "name" || d.Columns[1] != "date" || !d.Unique || d.Rest != "UNIQUE" {
		t.Errorf("unexpected %+v", d)
	}
	d = parseIndexDefinition("DEFINE INDEX i ON t FIELDS body FULLTEXT ANALYZER simple BM25(1.2,0.75)")
	if len(d.Columns) != 1 || d.Unique || d.Rest != "FULLTEXT ANALYZER simple BM25(1.2,0.75)" {
		t.Errorf("unexpected %+v", d)
	}
}

func TestSurrealTypeOf(t *testing.T) {
	for in, want := range map[string]string{
		"geometry(point)": "geometry(point)", "array<record<user>>": "array<record<user>>",
		"NUMERIC(10, 2)": "decimal", "longblob": "bytes", "string": "string", "duration": "duration",
	} {
		if got, ok := surrealTypeOf(in); !ok || got != want {
			t.Errorf("surrealTypeOf(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"jsonb", "time", "inet", ""} {
		if got, ok := surrealTypeOf(in); ok {
			t.Errorf("surrealTypeOf(%q) = %q, want unknown", in, got)
		}
	}
}
