package surrealdb

import (
	"testing"

	"gorm.io/gorm/schema"
)

func TestFoldIdentifiers(t *testing.T) {
	folds := map[string]string{"code": "code", "price": "price", "desc": "desc", "user_id": "user_id", "ab": ""}
	cases := []struct{ in, want string }{
		{"SELECT * FROM `products` WHERE Code = $p1", "SELECT * FROM `products` WHERE code = $p1"},
		{"WHERE CODE IN [$p1] AND Price > 3", "WHERE code IN [$p1] AND price > 3"},
		{"WHERE code = $p1", "WHERE code = $p1"},                                         // already the column
		{"WHERE `Code` = $p1", "WHERE `Code` = $p1"},                                     // quoted identifier
		{"WHERE name = 'Code' OR x = \"Price\"", "WHERE name = 'Code' OR x = \"Price\""}, // strings
		{"WHERE $Code = 1 AND a.Code = 2", "WHERE $Code = 1 AND a.Code = 2"},             // param, path part
		{"SELECT Code(1), Code::x, Code:1", "SELECT Code(1), Code::x, Code:1"},           // function, namespace, record id
		{"ORDER BY Code DESC", "ORDER BY code desc"},                                     // keyword folds to a column: case only
		{"WHERE User_ID = 1 AND AB = 2", "WHERE user_id = 1 AND AB = 2"},                 // AB folds onto two columns: left alone
		{"WHERE Codes = 1 AND xCode = 2 AND Code2 = 3", "WHERE Codes = 1 AND xCode = 2 AND Code2 = 3"},
		{"SET price = Price + $p1", "SET price = price + $p1"},
	}
	for _, c := range cases {
		if got := foldIdentifiers(c.in, folds); got != c.want {
			t.Errorf("foldIdentifiers(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestColumnFoldsAmbiguous(t *testing.T) {
	folds := columnFolds(&schema.Schema{DBNames: []string{"code", "Code", "price"}})
	if folds["code"] != "" || folds["price"] != "price" {
		t.Errorf("columnFolds = %v", folds)
	}
}
