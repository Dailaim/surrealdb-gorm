package types_test

import (
	"fmt"
	"time"

	"github.com/dailaim/surrealdb-gorm/v2/types"
)

// NewRecordID takes the id as a Go value: strings need no escaping and
// integers stay integers.
func ExampleNewRecordID() {
	fmt.Println(types.NewRecordID("users", "john-doe"))
	fmt.Println(types.NewRecordID("users", "alice"))
	fmt.Println(types.NewRecordID("articles", 42))
	fmt.Println(types.NewRecordID("articles", "42"))
	// Output:
	// users:⟨john-doe⟩
	// users:alice
	// articles:42
	// articles:⟨42⟩
}

// ParseRecordID reads the SurrealQL text form, the same one RecordID.String
// prints.
func ExampleParseRecordID() {
	id, err := types.ParseRecordID("users:⟨john-doe⟩")
	if err != nil {
		panic(err)
	}
	fmt.Println(id.Table, id.ID)

	n, _ := types.ParseRecordID("articles:42")
	fmt.Printf("%v %T\n", n.ID, n.ID)

	_, err = types.ParseRecordID("users:john-doe") // must be escaped
	fmt.Println(err != nil)
	// Output:
	// users john-doe
	// 42 int64
	// true
}

// A model field of type Link[T] stores a record<T> link. Set ID to write it;
// db.Preload("Author") fills Data with the linked record.
func ExampleLink() {
	type Author struct {
		ID   *types.RecordID
		Name string
	}
	type Post struct {
		Title  string
		Author types.Link[Author] `json:"author"`
	}

	p := Post{Title: "Hello", Author: types.Link[Author]{ID: types.NewRecordID("authors", "ann")}}
	fmt.Println(p.Author.ID, p.Author.Data == nil)
	// Output:
	// authors:ann true
}

// time.Duration is stored as int nanoseconds; Duration is stored as a native
// SurrealDB duration.
func ExampleDuration() {
	type Job struct {
		Timeout types.Duration `json:"timeout"` // duration field
		Backoff time.Duration  `json:"backoff"` // int field (nanoseconds)
	}
	j := Job{Timeout: types.Duration{Duration: 90 * time.Second}, Backoff: time.Second}
	fmt.Println(j.Timeout.GormDataType())
	// Output:
	// duration
}
