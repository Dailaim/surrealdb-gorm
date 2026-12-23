package surrealdb_test

import (
	"errors"
	"testing"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
)

// SQL joins written in raw SQL (raw_join.go): db.Raw("SELECT … JOIN …") runs
// through the JOIN emulation, for Scan, Find and Rows.

type rjUser struct {
	ID        uint
	Name      string
	ManagerID *uint
}

type rjPet struct {
	ID     uint
	Name   string
	UserID *uint
}

func TestRawJoinSelfJoinScan(t *testing.T) {
	db := setupJoinDB(t)
	alice, bob, _ := seedJoins(t, db)

	// GORM's TestScanToEmbedded: a self-join with a bare alias. With `*` the
	// columns of both rows repeat; gorm.Scan gives a single field the last
	// one, as with an SQL driver.
	var star rjUser
	if err := db.Raw("SELECT * FROM jn_users INNER JOIN jn_users Manager ON jn_users.manager_id = Manager.id WHERE jn_users.id = ?", alice.ID).Scan(&star).Error; err != nil {
		t.Fatalf("scan *: %v", err)
	}
	if star.ID != bob.ID || star.Name != "bob" {
		t.Errorf("scan * = %+v, want the Manager columns last (bob %d)", star, bob.ID)
	}
	const q = "SELECT jn_users.* FROM jn_users INNER JOIN jn_users Manager ON jn_users.manager_id = Manager.id WHERE jn_users.id = ?"
	var u rjUser
	if err := db.Raw(q, alice.ID).Scan(&u).Error; err != nil {
		t.Fatalf("scan: %v", err)
	}
	if u.ID != alice.ID || u.Name != "alice" || u.ManagerID == nil || *u.ManagerID != bob.ID {
		t.Errorf("scan = %+v, want alice (%d) managed by %d", u, alice.ID, bob.ID)
	}
	var found rjUser
	if err := db.Raw(q, alice.ID).Find(&found).Error; err != nil || found.ID != u.ID || found.Name != u.Name || found.ManagerID == nil || *found.ManagerID != bob.ID {
		t.Errorf("find = %+v, %v; want %+v", found, err, u)
	}
	// bob has no manager: the inner join drops him.
	var none []rjUser
	if err := db.Raw(q, bob.ID).Scan(&none).Error; err != nil || len(none) != 0 {
		t.Errorf("inner join without match = %+v, %v", none, err)
	}

	// Both rows into embedded structs: the n-th `id` goes to the n-th field.
	type pair struct {
		User *rjUser `gorm:"embedded"`
		Boss *rjUser `gorm:"embedded;embeddedPrefix:boss_"`
	}
	var p []pair
	if err := db.Raw("SELECT u.id, u.name, m.id AS boss_id, m.name AS boss_name FROM jn_users AS u JOIN jn_users AS m ON u.manager_id = m.id").Scan(&p).Error; err != nil || len(p) != 1 {
		t.Fatalf("embedded prefix = %+v, %v", p, err)
	}
	if p[0].User.ID != alice.ID || p[0].User.Name != "alice" || p[0].Boss.ID != bob.ID || p[0].Boss.Name != "bob" {
		t.Errorf("embedded prefix = user %+v boss %+v", *p[0].User, *p[0].Boss)
	}

	// Filter on the joined table's id (a plain key compared by value).
	var managed []rjUser
	if err := db.Raw("SELECT u.* FROM jn_users u JOIN jn_users m ON m.id = u.manager_id WHERE m.id = ? OR u.id = ?", bob.ID, 0).Scan(&managed).Error; err != nil || len(managed) != 1 || managed[0].ID != alice.ID {
		t.Errorf("where on joined id = %+v, %v", managed, err)
	}
}

func TestRawJoinLeftJoinAndDuplicateColumns(t *testing.T) {
	db := setupJoinDB(t)
	alice, bob, carol := seedJoins(t, db)

	type row struct {
		Name string
		Boss *string
	}
	const q = "SELECT u.name, m.name AS boss FROM jn_users u LEFT OUTER JOIN jn_users m ON u.manager_id = m.id ORDER BY u.name"
	for _, via := range []string{"Scan", "Find"} {
		var rows []row
		var err error
		if via == "Scan" {
			err = db.Raw(q).Scan(&rows).Error
		} else {
			err = db.Raw(q).Find(&rows).Error
		}
		if err != nil || len(rows) != 3 {
			t.Fatalf("%s left join = %+v, %v", via, rows, err)
		}
		if rows[0].Name != "alice" || rows[0].Boss == nil || *rows[0].Boss != "bob" ||
			rows[1].Name != "bob" || rows[1].Boss != nil || rows[2].Name != "carol" || rows[2].Boss != nil {
			t.Errorf("%s left join rows = %+v", via, rows)
		}
	}

	var maps []map[string]interface{}
	if err := db.Raw(q + " LIMIT 1 OFFSET 1").Scan(&maps).Error; err != nil || len(maps) != 1 || maps[0]["name"] != "bob" {
		t.Errorf("map scan with limit/offset = %+v, %v", maps, err)
	}

	// u.*, p.*: both `id` and `name` columns, in table order.
	type userPet struct {
		User *rjUser `gorm:"embedded"`
		Pet  *rjPet  `gorm:"embedded"`
	}
	for _, via := range []string{"Scan", "Find"} {
		var ups []userPet
		q := "SELECT u.*, p.* FROM jn_users u INNER JOIN jn_pets p ON p.user_id = u.id WHERE u.name = ? ORDER BY p.name"
		var err error
		if via == "Scan" {
			err = db.Raw(q, "alice").Scan(&ups).Error
		} else {
			err = db.Raw(q, "alice").Find(&ups).Error
		}
		if err != nil || len(ups) != 2 {
			t.Fatalf("%s u.*, p.* = %d rows, %v", via, len(ups), err)
		}
		for i, want := range alice.Pets {
			if ups[i].User.ID != alice.ID || ups[i].User.Name != "alice" || ups[i].Pet.ID != want.ID || ups[i].Pet.Name != want.Name {
				t.Errorf("%s row %d = user %+v pet %+v", via, i, *ups[i].User, *ups[i].Pet)
			}
		}
	}

	// Rows: repeated column names are kept, in projection order.
	rows, err := db.Raw("SELECT u.id, m.id FROM jn_users u LEFT JOIN jn_users m ON u.manager_id = m.id WHERE u.id = ?", alice.ID).Rows()
	if err != nil {
		t.Fatalf("rows: %v", err)
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	if len(cols) != 2 || cols[0] != "id" || cols[1] != "id" {
		t.Errorf("columns = %v", cols)
	}
	if !rows.Next() {
		t.Fatalf("no row: %v", rows.Err())
	}
	var uid, mid uint
	if err := rows.Scan(&uid, &mid); err != nil || uid != alice.ID || mid != bob.ID {
		t.Errorf("row = %d, %d, %v", uid, mid, err)
	}
	_ = carol
}

func TestRawJoinUnsupported(t *testing.T) {
	db := setupJoinDB(t)
	seedJoins(t, db)
	for _, q := range []string{
		"SELECT * FROM jn_users u RIGHT JOIN jn_pets p ON p.user_id = u.id",
		"SELECT * FROM jn_users u FULL OUTER JOIN jn_pets p ON p.user_id = u.id",
		"SELECT * FROM jn_users u CROSS JOIN jn_pets p",
		"SELECT * FROM jn_users u JOIN jn_pets p USING (user_id)",
		"SELECT u.name, count(*) AS n FROM jn_users u JOIN jn_pets p ON p.user_id = u.id GROUP BY u.name",
		"SELECT count(*) AS n FROM jn_users u JOIN jn_pets p ON p.user_id = u.id",
		"SELECT DISTINCT u.name FROM jn_users u JOIN jn_pets p ON p.user_id = u.id",
		"SELECT * FROM jn_users u, jn_companies c JOIN jn_pets p ON p.user_id = u.id",
		"SELECT u.name FROM jn_users u JOIN jn_pets p ON p.user_id = u.id UNION SELECT name FROM jn_companies",
		"SELECT * FROM jn_users JOIN jn_users ON jn_users.manager_id = jn_users.id",
	} {
		var out []map[string]interface{}
		if err := db.Raw(q).Scan(&out).Error; !errors.Is(err, surrealdb.ErrUnsupportedSQL) {
			t.Errorf("%s: err = %v, rows %v", q, err, out)
		}
	}
	if err := db.Exec("UPDATE jn_users u JOIN jn_pets p ON p.user_id = u.id SET u.name = 'x'").Error; !errors.Is(err, surrealdb.ErrUnsupportedSQL) {
		t.Errorf("UPDATE … JOIN: err = %v", err)
	}
}
