// Package clauses contains the SurrealQL-specific GORM clauses the driver uses
// to build queries: Fetch (FETCH, used for db.Preload of record links and
// edges) and GraphSelect (graph traversal expressions such as
// ->wishlist->product in the SELECT list).
//
// Most code never needs them directly: db.Preload generates both. Add a Fetch
// clause by hand to fetch links in a custom query:
//
//	db.Clauses(clauses.Fetch{Fields: []string{"book"}}).First(&p, "id = ?", id)
package clauses
