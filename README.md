# surrealdb-gorm

[![CI](https://github.com/Dailaim/surrealdb-gorm/actions/workflows/ci.yml/badge.svg)](https://github.com/Dailaim/surrealdb-gorm/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/dailaim/surrealdb-gorm/v2.svg)](https://pkg.go.dev/github.com/dailaim/surrealdb-gorm/v2)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](./LICENSE)

A [GORM v2](https://gorm.io) driver for [SurrealDB](https://surrealdb.com), mapping GORM's relational model onto SurrealDB's document-graph hybrid database using native SurrealQL.

> **Status**: v2.0.0 — stable API. Supports SurrealDB **v3.3+ and v4.x** (the range of the `surrealdb.go` v2 SDK). The driver creates the namespace/database on connect if missing and auto-reconnects on transient WebSocket drops.

---

## Installation

```bash
go get github.com/dailaim/surrealdb-gorm/v2@v2.0.0
```

**Requirements**: Go 1.25+, SurrealDB v3.3+ or v4.x, WebSocket endpoint. SDK: `surrealdb.go/v2` v2.0.1.

---

## Quick Start

```go
import (
    surrealdb "github.com/dailaim/surrealdb-gorm/v2"
    "github.com/dailaim/surrealdb-gorm/v2/models"
    "gorm.io/gorm"
)

type User struct {
    models.BaseModel
    Name  string `json:"name"`
    Email string `json:"email" gorm:"uniqueIndex"`
}

func main() {
    dsn := "ws://localhost:8000/rpc?namespace=test&database=test&username=root&password=root"
    db, err := gorm.Open(surrealdb.Open(dsn), &gorm.Config{})
    if err != nil {
        panic(err)
    }

    db.AutoMigrate(&User{})

    user := User{Name: "Alice", Email: "alice@example.com"}
    db.Create(&user)
    fmt.Println(user.ID) // users:abc123
}
```

### DSN Format

```
ws://<host>:<port>/rpc?namespace=<NS>&database=<DB>&username=<USER>&password=<PASS>
```

### Config constructor

To avoid credentials in a DSN string, use `New(Config{...})`:

```go
db, err := gorm.Open(surrealdb.New(surrealdb.Config{
    Endpoint:  "ws://localhost:8000/rpc",
    Namespace: "test",
    Database:  "test",
    Username:  "root",
    Password:  "root",
    // ReconnectInterval: 5 * time.Second, // 0 = default, <0 = disable
}), &gorm.Config{})
```

WebSocket connections auto-reconnect on transient drops and replay the SignIn token + `USE`; tune or disable via `ReconnectInterval`.

### Errors

Match the kind of failure with `errors.Is` and the sentinel errors (don't match message text):

```go
err := db.Create(&user).Error
switch {
case errors.Is(err, surrealdb.ErrUniqueViolation):
    // email already taken
case errors.Is(err, surrealdb.ErrTransactionConflict):
    // retry the transaction
}
```

| Sentinel | When | SurrealDB message (v3.3 and v4.0) |
|----------|------|-----------------------------------|
| `surrealdb.ErrUniqueViolation` | write collides with a `UNIQUE` index | ``Database index `idx` already contains ...`` |
| `surrealdb.ErrRecordExists` | `CREATE`/`INSERT` of an id that already exists | ``Database record `t:1` already exists`` |
| `surrealdb.ErrSchemaViolation` | type coercion, `ASSERT`, `READONLY`, unknown field on `SCHEMAFULL` | ``Couldn't coerce value for field ...``, `... but field must conform to ...` |
| `surrealdb.ErrParse` | invalid SurrealQL | `Parse error: ...` |
| `surrealdb.ErrPermission` | user lacks the role for the statement | `IAM error: Not enough permissions ...` |
| `surrealdb.ErrTransactionConflict` | concurrent transaction won; safe to retry | `Transaction conflict: ... can be retried` |
| `gorm.ErrRecordNotFound` | `First`/`Take`/`Last` found no row | — |

Table `PERMISSIONS` clauses never raise `ErrPermission`: SurrealDB silently filters the records instead.

Every query failure is a `*surrealdb.Error`; use `errors.As` for the details:

```go
var serr *surrealdb.Error
if errors.As(db.Error, &serr) {
    log.Printf("surrealdb %s failed (%s): %s\n%s", serr.Op, serr.Status, serr.Detail, serr.Query)
}
```

`db.Debug()` prints the generated SurrealQL through GORM's logger.

---

## Models

### BaseModel

Provides `ID` (SurrealDB RecordID), `CreatedAt`, `UpdatedAt`, and soft-delete via `DeletedAt`:

```go
type Product struct {
    models.BaseModel
    Name  string  `json:"name"`
    Price float64 `json:"price"`
}
```

### Schema Modes

By default tables are `SCHEMALESS`. Implement `SchemaFull()` to opt into `SCHEMAFULL`:

```go
type StrictModel struct {
    models.BaseModel
    Name string `json:"name"`
}

func (StrictModel) SchemaFull() bool { return true }
```

---

## Types

The `types` package provides SurrealDB-native Go types that serialize correctly over CBOR:

| Go Type | SurrealDB Type | Notes |
|---|---|---|
| `types.RecordID` | `record<T>` | `NewRecordID(table, id)` or `ParseRecordID("table:id")` |
| `types.Link[T]` | `record<T>` | Smart link: holds ID or full object after FETCH |
| `types.SliceLink[T]` | `array<record<T>>` | Slice of links |
| `types.DateTime` | `datetime` | Wraps `time.Time` |
| `types.Decimal` | `decimal` | High-precision via shopspring/decimal |
| `types.UUID` | `uuid` | RFC 4122 UUID |
| `types.Duration` | `duration` | SurrealDB duration |
| `types.GeometryPoint` | `geometry` | GeoJSON point |

Also available: `types.Duration`, `types.Bytes`, `types.Regex`, and the geometry family — each type `GeometryX` has a constructor `NewGeometryX` (`NewGeometryPoint(lon, lat)`, `NewGeometryLineString`, `NewGeometryPolygon`, `NewGeometryMultiPoint`, `NewGeometryMultiLineString`, `NewGeometryMultiPolygon`, `NewGeometryCollection`).

```go
import "github.com/dailaim/surrealdb-gorm/v2/types"

id := types.NewRecordID("users", "john-doe")      // users:⟨john-doe⟩ — no escaping needed
num := types.NewRecordID("users", 42)             // users:42 (int id, not users:⟨42⟩)
id, err := types.ParseRecordID("users:⟨john-doe⟩") // SurrealQL text form
admin := types.MustRecordID("users:admin")         // panics on bad input; for constants/tests
```

`RecordID.String()` prints the SurrealQL form with SurrealDB's escaping, so it
round-trips through `ParseRecordID`. Prefer passing the `RecordID` itself as a
query parameter over formatting it into SQL.

Numbers read into `map[string]any` may come back as any Go numeric type;
`types.ToInt64`, `types.ToFloat64` and `types.ToUint64` coerce them.

Any SurrealDB type can be set verbatim with the `type:` tag, including literal/enum unions (enforced by the schema):

```go
type Ticket struct {
    models.BaseModel
    Status string `gorm:"type:'open'|'closed'|'pending'"`
}
```

The v3 **`file`** type is supported via `types.File` (`f"bucket:/key"`, CBOR tag 55); the server needs the experimental files feature.

```go
type Doc struct {
    models.BaseModel
    Attachment types.File `json:"attachment"` // f"bucket:/key"
}
db.Create(&Doc{Attachment: types.NewFile("mybucket", "report.pdf")})

// The field is only a pointer; move the bytes with the file helpers.
surrealdb.PutFile(db, types.NewFile("mybucket", "report.pdf"), pdfBytes)
files, err := surrealdb.ListFiles(db, "mybucket", &surrealdb.ListFilesOptions{Prefix: "/rep", Limit: 50})
```

> `set<T>` is reachable as a schema type, but SurrealDB does not auto-coerce a plain array to a set on write.

---

## Graph Relations (Edges)

SurrealDB models graph edges as first-class tables. Use `models.Edge[In, Out]`:

```go
type Follows struct {
    models.EdgeBaseModel[User, User]  // ID, In, Out + timestamps + soft-delete
    Since time.Time `json:"since"`
}

// Create a graph edge
err := db.AutoMigrate(&Follows{})

// Relate two nodes (data may be nil). Context comes from db.WithContext(ctx);
// pass the tx inside db.Transaction(...) to create the edge in that transaction.
edge, err := surrealdb.Relate(db.WithContext(ctx), alice.ID, "follows", bob.ID,
    map[string]any{"since": time.Now()})
```

### FETCH (Preload)

```go
// GORM Preload translates to SurrealDB FETCH
var user User
db.Preload("Follows").First(&user, "users:alice")
```

---

## Transactions

### GORM-native transactions (SurrealDB v3+)

```go
err := db.Transaction(func(tx *gorm.DB) error {
    tx.Create(&User{Name: "Bob"})
    tx.Create(&User{Name: "Carol"})
    return nil
})
```

### Raw SurrealQL transactions

```go
err := surrealdb.Transaction(db, func(tx *surrealdb.Tx) error {
    tx.Exec("UPDATE accounts SET balance -= $amt WHERE owner = $owner",
        map[string]any{"amt": 100, "owner": "alice"})
    tx.Exec("UPDATE accounts SET balance += $amt WHERE owner = $owner",
        map[string]any{"amt": 100, "owner": "bob"})
    return tx.Err()
})
```

---

## Batch Insert

```go
users := []User{{Name: "Alice"}, {Name: "Bob"}, {Name: "Charlie"}}
err := surrealdb.CreateMany(db, &users)
```

Generates a single `INSERT INTO users [{...}, {...}, {...}]`.

---

## Live Queries (Real-Time)

> Requires WebSocket connection.

```go
live, err := surrealdb.Live(db.WithContext(ctx), "users", surrealdb.LiveOptions{})
if err != nil {
    return err
}
defer live.Close() // kills the query on the server; safe to call twice

for n := range live.Notifications() {
    switch n.Action {
    case surrealdb.LiveCreate, surrealdb.LiveUpdate, surrealdb.LiveDelete:
        var u User
        if err := n.Decode(&u); err == nil {
            fmt.Println(n.Action, u.Name)
        }
    }
}
```

- The channel closes when you call `Close`, when `ctx` is cancelled (the query
  is killed on the server too), or after a `LiveKilled` notification.
- `n.Result` is the record as a `map[string]any`; `n.Decode(&v)` decodes it
  into a struct.
- `LiveOptions{Diff: true}` sends JSON Patch operations instead of the record
  (in `n.Patch`; `n.Result` is nil).

---

## Full-Text Search

```go
m := surrealdb.MigratorOf(db)

// Define an analyzer
m.DefineEdgeNgramAnalyzer("autocomplete", 2, 10)

// Use it in a field index
type Article struct {
    models.BaseModel
    Title string `json:"title" gorm:"index:idx_title,class:FULLTEXT,option:analyzer:autocomplete"`
}
db.AutoMigrate(&Article{})
```

---

## Vector Search (Embeddings)

Define an `HNSW` index on an embedding field via the index tag, then run kNN/ANN queries (`MTREE` was removed in SurrealDB v3 and is rejected by the migrator):

```go
type Doc struct {
    models.BaseModel
    Embedding []float64 `gorm:"type:array<float>;index:idx_emb,class:HNSW,option:dimension=768 dist=cosine efc=150 m=12"`
}
db.AutoMigrate(&Doc{})

// k-nearest-neighbors search (v3 operator <|k,EF|>)
var ids []string
db.Raw("SELECT id FROM docs WHERE embedding <|5,100|> $q", queryVec).Scan(&ids)
```

Index params (`dimension`, `type`, `dist`, `efc`, `m`, `capacity`) are space-separated `key=value` pairs in the `option:` tag; `dimension` is required.

---

## Computed & Advanced Fields

`AutoMigrate` emits these `DEFINE FIELD` clauses from struct tags:

```go
type Person struct {
    models.BaseModel
    Name      string         `json:"name"`
    NameUpper string         `json:"name_upper" gorm:"type:string;value:string::uppercase(name)"` // computed
    Meta      map[string]any `json:"meta" gorm:"type:object;flexible"`                            // FLEXIBLE
    Email     string         `json:"email" gorm:"assert:string::is::email($value);permissions:FULL"`
}
```

- `value:<expr>` → computed field (`VALUE`)
- `flexible` → `FLEXIBLE` (arbitrary nested content)
- `assert:<expr>` → `ASSERT`
- `permissions:<clause>` → field `PERMISSIONS`

---

## Events (Database Triggers)

```go
m := surrealdb.MigratorOf(db)
m.DefineEvent("users", "audit_log", surrealdb.EventOptions{
    When: "$event = 'UPDATE' AND $before.email != $after.email",
    Then: "CREATE logs SET user = $value.id, action = 'email changed', at = time::now()",
})
```

---

## Changefeeds (CDC)

```go
m := surrealdb.MigratorOf(db)
m.SetTableChangefeed("users", "1h", false)

sql := surrealdb.ShowChangesSQL("users", time.Now().Add(-time.Hour), 100)
```

---

## Schema Migrations

`AutoMigrate` creates or updates tables and fields. For existing tables it applies `DEFINE FIELD OVERWRITE` to pick up type changes, and drops fields that have been removed from the struct.

```go
db.AutoMigrate(&User{}, &Product{}, &Follows{})
```

### Migration Helpers

```go
m := surrealdb.MigratorOf(db)

m.DropField("users", "legacy_column")
m.RenameField("users", "old_name", "new_name")
m.RemoveTableIndex("users", "idx_name")
m.RenameTableTo("old_table", "new_table")
m.ChangeFieldType("users", "age", "int")
m.MakeFieldReadonly("users", "email")
m.AddFieldAssert("users", "name", "string::len($value) > 0")
m.SetTableSchemaFull("users")
m.CompactTable("users")

// GORM Migrator interface (native, via INFO FOR TABLE)
m.HasColumn(&User{}, "email")
m.HasIndex(&User{}, "idx_title")
m.RenameColumn(&User{}, "old", "new")
```

### DEFINE Helpers

For statements outside GORM's schema model:

```go
m.DefineParam("endpointBase", `"https://example.com"`)
m.DefineFunction("greet", "$name: string", "RETURN 'Hello ' + $name;")
m.DefineSequence("order_seq", surrealdb.SequenceOptions{Batch: 1000, Start: 1})
m.DefineUser(surrealdb.UserOptions{Name: "bot", Level: "ROOT", Password: "secret", Roles: "VIEWER"})

// Generic escape hatch for ACCESS / API / BUCKET / CONFIG / MODEL
m.Define("ACCESS app ON DATABASE TYPE RECORD ... DURATION FOR SESSION 1h")
m.Remove("ACCESS app ON DATABASE")
```

---

## Raw Queries & Rows

`Scan` and native `*sql.Rows` iteration both work:

```go
// Scan into a struct/slice
var users []User
db.Raw("SELECT * FROM users WHERE age > $1", 18).Scan(&users)

// Iterate real *sql.Rows (v1.1.0+)
rows, _ := db.Raw("SELECT * FROM users").Rows()
defer rows.Close()
for rows.Next() {
    var u User
    db.ScanRows(rows, &u)
}
```

Columns are derived from the first document's keys. `.Rows()` inside `db.Transaction(...)` is not yet supported.

---

## Query Explain

```go
dialector := surrealdb.DialectorOf(db)
plan, err := dialector.ExplainQuery(ctx, "SELECT * FROM users WHERE name = $p1", "Alice")
fmt.Println(plan.Detail)
```

---

## Docker

A `docker-compose.yml` is included for local development:

```bash
docker compose up -d
```

Starts SurrealDB at `ws://localhost:8000/rpc`.

---

## Testing

Tests are split into **unit** (no database) and **integration** (require a running SurrealDB):

```bash
# Unit tests — pure logic, no server needed
go test . ./types/

# Integration tests — need SurrealDB (see Docker above)
SURREALDB_DSN="ws://localhost:8000/rpc?namespace=test&database=test&username=root&password=root" \
  go test ./test/
```

Some integration tests are **gated** behind env vars because they need special setup:

| Env var | Test | Requirement |
|---|---|---|
| `SURREALDB_RECONNECT_TEST=1` | `TestReconnectAfterDrop` | Restart/pause the server mid-run |
| `SURREALDB_FILES_TEST=1` | `TestFileType`, `TestFileContentIO` | SurrealDB 4.x, or 3.x started with `--allow-experimental files` |

```bash
# Example: file tests (files are stable in 4.x; on 3.x add --allow-experimental files)
podman run -d -p 8001:8000 surrealdb/surrealdb:v4.0.2 start --user root --pass root
SURREALDB_FILES_TEST=1 SURREALDB_DSN="ws://localhost:8001/rpc?namespace=test&database=test&username=root&password=root" \
  go test ./test/ -run TestFileType
```

---

## Architecture

```
surrealdb.go        Open(), New(Config), Relate(), MigratorOf(), DialectorOf()
connection.go       Auto-reconnecting WebSocket connection (rews)
dialector.go        Dialector, DataTypeOf, edge table registry
driver.go           ConnPool, ExecContext, BeginTx, SQL rewrites
executor.go         Query execution, tx routing, logging, parameter serialization
errors.go           Typed *surrealdb.Error + sentinels (errors.Is)
sqldriver.go        database/sql/driver layer → real *sql.Rows
callback_create.go  GORM CREATE → SurrealDB Create/InsertRelation/Relate
callback_update.go  GORM UPDATE → SurrealDB MERGE/UPDATE
callback_delete.go  GORM DELETE → SurrealDB DELETE / soft-delete
callback_query.go   GORM SELECT → SurrealQL SELECT
callback_row.go     GORM Row/Rows callback
migrator.go         AutoMigrate, DEFINE TABLE/FIELD/INDEX (incl. vector)
define.go           DEFINE PARAM/FUNCTION/SEQUENCE/USER helpers
alter.go            ALTER TABLE/FIELD, changefeed, migration helpers
transaction.go      Native interactive Tx (v3+) + raw Tx builder
types/              Custom Go↔SurrealDB type system (CBOR-safe)
models/             BaseModel, EdgeBaseModel, Edge[T,U]
clauses/            FETCH, graph SELECT clause extensions
```

---

## Limitations

- **Single connection (no pool)**: requests are serialized over one mutex-guarded WebSocket. Correct and concurrency-safe (transactions are UUID-tagged), but not a throughput pool.
- **Preload cardinality**: SurrealDB `FETCH` returns only the first related record for 1:N edges. Use raw `SELECT ... FETCH` for bulk graph traversal.
- **Interactive transactions** require SurrealDB v3+ (WebSocket only). `db.Raw(...).Rows()` inside a transaction is not yet wired.
- **Reconnection** recovers transient drops (server stays up, token valid); a full server restart that wipes state / regenerates signing keys is not recoverable.
- **`set<T>`** is not auto-coerced from arrays on write. The v3 **`file`** type (via `types.File`) needs the server's experimental files feature.

---

## License

MIT
