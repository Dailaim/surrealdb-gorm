# SurrealDB reference docs (repo-only)

Copies of upstream SurrealDB documentation, kept here for contributors and AI
agents working **on** this driver. They are not part of the Go module users
download.

| Path | What it is |
|------|------------|
| `doc-surrealql/` | SurrealQL language reference (statements, functions, data types) |
| `doc-sdk-golang/` | `surrealdb.go` SDK docs |
| `data-models/` | SurrealDB data-modelling guides |
| `graph.mdx` | Graph relations (`RELATE`, edges, traversal) |
| `surreal_models_context.txt` | Notes on modelling SurrealDB data from Go |

## Why there is a `go.mod` here

`docs/reference/go.mod` declares a separate (code-less) module. The Go module
zip rules (`golang.org/x/mod/zip`, used by `go get` and the module proxy) leave
out every subdirectory that contains its own `go.mod`, so these ~2.3 MB are not
downloaded by `go get github.com/dailaim/surrealdb-gorm/v2`, and `go list ./...`
in the repo root does not see them.

The upstream source of truth is <https://surrealdb.com/docs>; these copies may
lag behind it.
