package surrealdb

import (
	"reflect"
	"testing"
)

func TestSelectProjection(t *testing.T) {
	tests := []struct {
		query string
		want  []string
	}{
		{"SELECT name, sum(age) AS total FROM users GROUP BY name", []string{"name", "total"}},
		{"select `name`, math::sum(age) as total from users", []string{"name", "total"}},
		{"SELECT z, a, type::string(id) AS id_text FROM t WHERE x = 'a, b FROM c'", []string{"z", "a", "id_text"}},
		{"SELECT *, count() AS n FROM t", []string{"*", "n"}},
		{"SELECT VALUE name FROM t", nil},
		{"UPDATE t SET a = 1", nil},
	}
	for _, tt := range tests {
		if got := selectProjection(tt.query); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("selectProjection(%q) = %q, want %q", tt.query, got, tt.want)
		}
	}
}

func TestNewRowsForKeepsSelectOrder(t *testing.T) {
	result := []interface{}{map[string]interface{}{"total": 3, "name": "a", "extra": 1, "age": 2}}
	r := newRowsFor("SELECT total, name, * FROM users", result)
	want := []string{"total", "name", "age", "extra"}
	if !reflect.DeepEqual(r.columns, want) {
		t.Errorf("columns = %q, want %q", r.columns, want)
	}
}
