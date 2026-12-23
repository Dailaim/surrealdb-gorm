package surrealdb_test

// These examples need a running SurrealDB (v3.3+ or v4.x) at
// ws://localhost:8000, so they are compiled by `go test`/`go vet` but not run
// (they have no "Output:" comment).

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"gorm.io/gorm"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/models"
	"github.com/dailaim/surrealdb-gorm/v2/types"
)

// Open a connection from a DSN. The namespace and database are created if
// they do not exist.
func ExampleOpen() {
	dsn := "ws://localhost:8000/rpc?namespace=app&database=app&username=root&password=root"
	db, err := gorm.Open(surrealdb.Open(dsn), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}
	_ = db
}

// Open a connection from explicit fields instead of a DSN, so the password
// does not end up in a URL.
func ExampleNew() {
	db, err := gorm.Open(surrealdb.New(surrealdb.Config{
		Endpoint:  "ws://localhost:8000/rpc",
		Namespace: "app",
		Database:  "app",
		Username:  "root",
		Password:  "root",
	}), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}
	_ = db
}

// A model, its migration and the basic CRUD calls. Records are found by their
// *types.RecordID; rows have no implicit order, so lists use Order.
func Example() {
	type User struct {
		models.BaseModel        // ID (*types.RecordID), CreatedAt, UpdatedAt, DeletedAt
		Name             string `json:"name"`
		Email            string `json:"email" gorm:"uniqueIndex"`
		Age              int    `json:"age"`
	}

	db, err := gorm.Open(surrealdb.Open(
		"ws://localhost:8000/rpc?namespace=app&database=app&username=root&password=root",
	), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}

	// DEFINE TABLE users / DEFINE FIELD ... / DEFINE INDEX ... UNIQUE
	if err := db.AutoMigrate(&User{}); err != nil {
		log.Fatal(err)
	}

	// Create: u.ID is set to the generated record id (users:...).
	u := User{Name: "Alice", Email: "alice@example.com", Age: 30}
	if err := db.Create(&u).Error; err != nil {
		log.Fatal(err)
	}

	// Read by id.
	var got User
	if err := db.First(&got, "id = ?", u.ID).Error; err != nil {
		log.Fatal(err)
	}

	// Query; ? placeholders are bound as SurrealQL parameters.
	var adults []User
	db.Where("age >= ?", 18).Order("name").Find(&adults)

	// Update.
	db.Model(&got).Update("age", 31)

	// Soft delete (sets deleted_at; later queries skip it).
	db.Delete(&got)

	fmt.Println(got.ID, len(adults))
}

// Record ids are built with types.NewRecordID and passed as parameters,
// never formatted into the query.
func Example_recordID() {
	type User struct {
		models.BaseModel
		Name string
	}
	db, err := gorm.Open(surrealdb.Open(
		"ws://localhost:8000/rpc?namespace=app&database=app&username=root&password=root",
	), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}

	// Look up a record whose id you know: users:⟨john-doe⟩ (no escaping needed).
	var u User
	if err := db.First(&u, "id = ?", types.NewRecordID("users", "john-doe")).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		fmt.Println("no such user")
	}

	// Round-trip an id through its text form (URLs, JSON, logs).
	created := User{Name: "Jane"}
	db.Create(&created)
	text := created.ID.String() // e.g. "users:8tc3a1x7qd9m2k0vbz5e"
	id, err := types.ParseRecordID(text)
	if err != nil {
		log.Fatal(err)
	}
	db.First(&u, "id = ?", id)
}

// Relate creates a graph edge with RELATE. The edge table is declared by a
// model that embeds models.EdgeBaseModel (or models.Edge).
func ExampleRelate() {
	type Person struct {
		models.BaseModel
		Name string
	}
	type Follows struct {
		models.EdgeBaseModel[Person, Person]           // ID, In, Out, timestamps, soft delete
		Since                                time.Time `json:"since"`
	}

	db, err := gorm.Open(surrealdb.Open(
		"ws://localhost:8000/rpc?namespace=app&database=app&username=root&password=root",
	), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}
	// people, and follows as TYPE RELATION FROM people TO people.
	db.AutoMigrate(&Person{}, &Follows{})

	alice, bob := Person{Name: "Alice"}, Person{Name: "Bob"}
	db.Create(&alice)
	db.Create(&bob)

	// RELATE people:alice->follows->people:bob SET since = ...
	edge, err := surrealdb.Relate(db, alice.ID, "follows", bob.ID,
		map[string]any{"since": time.Now()})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(edge["id"])

	// Equivalent typed form, through GORM:
	f := Follows{EdgeBaseModel: models.NewEdgeBaseModel[Person, Person](bob.ID, alice.ID), Since: time.Now()}
	db.Create(&f)
}

// MigratorOf gives the SurrealDB-specific schema helpers. Here: an event that
// writes an audit row whenever a user's email changes.
func ExampleMigratorOf() {
	db, err := gorm.Open(surrealdb.Open(
		"ws://localhost:8000/rpc?namespace=app&database=app&username=root&password=root",
	), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}

	m := surrealdb.MigratorOf(db)
	err = m.DefineEvent("users", "email_audit", surrealdb.EventOptions{
		When: "$event = 'UPDATE' AND $before.email != $after.email",
		Then: "CREATE audit SET user = $value.id, at = time::now()",
	})
	if err != nil {
		log.Fatal(err)
	}
}

// A full-text analyzer and a FULLTEXT index that uses it.
func ExampleMigrator_DefineAnalyzer() {
	type Article struct {
		models.BaseModel
		Title string `json:"title" gorm:"index:idx_title,class:FULLTEXT,option:analyzer:english"`
	}

	db, err := gorm.Open(surrealdb.Open(
		"ws://localhost:8000/rpc?namespace=app&database=app&username=root&password=root",
	), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}

	// The analyzer must exist before the index that names it.
	m := surrealdb.MigratorOf(db)
	err = m.DefineAnalyzer("english", surrealdb.AnalyzerOptions{
		Tokenizers: []string{"blank", "class"},
		Filters:    []string{"lowercase", "snowball(english)"},
	})
	if err != nil {
		log.Fatal(err)
	}
	// DEFINE INDEX idx_title ON articles FIELDS title FULLTEXT ANALYZER english BM25
	db.AutoMigrate(&Article{})

	var hits []Article
	db.Where("title @@ ?", "database").Find(&hits)
}

// Live streams changes to a table until Close is called or the context ends.
func ExampleLive() {
	type User struct {
		models.BaseModel
		Name string `json:"name"`
	}

	db, err := gorm.Open(surrealdb.Open(
		"ws://localhost:8000/rpc?namespace=app&database=app&username=root&password=root",
	), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	live, err := surrealdb.Live(db.WithContext(ctx), "users", surrealdb.LiveOptions{})
	if err != nil {
		log.Fatal(err)
	}
	defer live.Close() // KILLs the query on the server; safe to call twice

	for n := range live.Notifications() { // closed on Close, ctx done or LiveKilled
		switch n.Action {
		case surrealdb.LiveCreate, surrealdb.LiveUpdate, surrealdb.LiveDelete:
			var u User
			if err := n.Decode(&u); err == nil {
				fmt.Println(n.Action, u.ID, u.Name)
			}
		}
	}
}

// Match failures with errors.Is and the sentinel errors, never with the
// message text.
func ExampleErrUniqueViolation() {
	type Member struct {
		models.BaseModel
		Email string `json:"email" gorm:"uniqueIndex"`
	}

	db, err := gorm.Open(surrealdb.Open(
		"ws://localhost:8000/rpc?namespace=app&database=app&username=root&password=root",
	), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}
	db.AutoMigrate(&Member{})

	db.Create(&Member{Email: "a@example.com"})
	err = db.Create(&Member{Email: "a@example.com"}).Error
	switch {
	case errors.Is(err, surrealdb.ErrUniqueViolation):
		fmt.Println("email already taken")
	case err != nil:
		var serr *surrealdb.Error // the details: Op, Query, Status, Detail
		if errors.As(err, &serr) {
			log.Printf("%s failed: %s\n%s", serr.Op, serr.Detail, serr.Query)
		}
	}

	var mem Member
	if errors.Is(db.First(&mem, "email = ?", "nobody@example.com").Error, gorm.ErrRecordNotFound) {
		fmt.Println("not found")
	}
}

// db.Transaction runs a native interactive transaction: everything done
// through tx commits or rolls back together. Retry on ErrTransactionConflict.
func ExampleTransaction() {
	type Account struct {
		models.BaseModel
		Owner   string `json:"owner"`
		Balance int    `json:"balance"`
	}

	db, err := gorm.Open(surrealdb.Open(
		"ws://localhost:8000/rpc?namespace=app&database=app&username=root&password=root",
	), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}
	db.AutoMigrate(&Account{})
	db.Create(&[]Account{{Owner: "alice", Balance: 500}, {Owner: "bob", Balance: 100}})

	// Native GORM transaction (preferred).
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&Account{}).Where("owner = ?", "alice").
			Update("balance", gorm.Expr("balance - ?", 100)).Error; err != nil {
			return err // rolls back
		}
		return tx.Model(&Account{}).Where("owner = ?", "bob").
			Update("balance", gorm.Expr("balance + ?", 100)).Error
	})
	if errors.Is(err, surrealdb.ErrTransactionConflict) {
		log.Print("a concurrent transaction won: safe to retry")
	}

	// Raw SurrealQL batch: the statements are sent as one BEGIN/COMMIT block.
	err = surrealdb.Transaction(db, func(tx *surrealdb.Tx) error {
		tx.Exec("UPDATE accounts SET balance -= $amt WHERE owner = $owner",
			map[string]any{"amt": 100, "owner": "alice"})
		tx.Exec("UPDATE accounts SET balance += $amt WHERE owner = $owner",
			map[string]any{"amt": 100, "owner": "bob"})
		return tx.Err()
	})
	if err != nil {
		log.Fatal(err)
	}
}

// Query runs raw SurrealQL and returns every statement's result with
// SurrealDB's types; use it where db.Raw's rows cannot express the result.
// A failed statement has its own Err; the returned error means the call
// itself failed and nothing ran.
func ExampleQuery() {
	db, err := gorm.Open(surrealdb.Open(
		"ws://localhost:8000/rpc?namespace=app&database=app&username=root&password=root",
	), &gorm.Config{})
	if err != nil {
		log.Fatal(err)
	}

	res, err := surrealdb.Query(db, `
		LET $p = CREATE person CONTENT $data;
		RETURN $p.id;
		RETURN [1, 2, 3];
		THROW 'not allowed'`,
		map[string]any{"data": map[string]any{"name": "Ana", "born": time.Now()}})
	if err != nil {
		log.Fatal(err) // connection or parse error: no statement ran
	}
	for i, r := range res {
		fmt.Println(i, r.Status, r.Time, r.Result, r.Err)
	}
	if errors.Is(res.Err(), surrealdb.ErrThrown) {
		fmt.Println("a statement threw")
	}

	// Decode one statement's result into a Go type.
	id, err := surrealdb.ResultAs[*types.RecordID](res[1])
	nums, err := surrealdb.ResultAs[[]int](res[2])
	fmt.Println(id, nums, err)

	// Or run and decode the last statement in one call.
	n, err := surrealdb.QueryAs[int](db, "RETURN count(SELECT * FROM person)", nil)
	fmt.Println(n, err)
}
