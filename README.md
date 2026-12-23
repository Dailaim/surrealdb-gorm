# surrealdb-gorm

[![CI](https://github.com/Dailaim/surrealdb-gorm/actions/workflows/ci.yml/badge.svg)](https://github.com/Dailaim/surrealdb-gorm/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/dailaim/surrealdb-gorm/v2.svg)](https://pkg.go.dev/github.com/dailaim/surrealdb-gorm/v2)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](./LICENSE)

A [GORM v2](https://gorm.io) driver for [SurrealDB](https://surrealdb.com), mapping GORM's relational model onto SurrealDB's document-graph hybrid database using native SurrealQL.

> **Status**: v2.0.0 — stable API. Supports SurrealDB **v3.3+ and v4.x** (the range of the `surrealdb.go` v2 SDK); CI tests the latest v3.3, v4.0 and v4.1 patch releases. The driver creates the namespace/database on connect if missing and auto-reconnects on transient WebSocket drops.

---

## Quick Start

```bash
go get github.com/dailaim/surrealdb-gorm/v2@v2.0.0
docker compose up -d   # SurrealDB v4.1.4 at ws://localhost:8000 (root/root)
```

```go
package main

import (
    "fmt"
    "log"

    surrealdb "github.com/dailaim/surrealdb-gorm/v2"
    "github.com/dailaim/surrealdb-gorm/v2/models"
    "gorm.io/gorm"
)

type User struct {
    models.BaseModel        // ID *types.RecordID, CreatedAt, UpdatedAt, DeletedAt
    Name             string `json:"name"`
    Email            string `json:"email" gorm:"uniqueIndex"`
}

func main() {
    dsn := "ws://localhost:8000/rpc?namespace=test&database=test&username=root&password=root"
    db, err := gorm.Open(surrealdb.Open(dsn), &gorm.Config{})
    if err != nil {
        log.Fatal(err)
    }
    if err := db.AutoMigrate(&User{}); err != nil { // DEFINE TABLE users ...
        log.Fatal(err)
    }

    user := User{Name: "Alice", Email: "alice@example.com"}
    if err := db.Create(&user).Error; err != nil {
        log.Fatal(err)
    }
    fmt.Println(user.ID) // users:8tc3a1x7qd9m2k0vbz5e

    var found User
    db.First(&found, "id = ?", user.ID)

    var all []User
    db.Order("name").Find(&all) // no implicit order without ORDER BY
}
```

Everything else is regular GORM plus a few helpers (`Relate`, `Live`,
`MigratorOf`, the file functions) for SurrealDB-only features. The
[package docs](https://pkg.go.dev/github.com/dailaim/surrealdb-gorm/v2) have an
overview and runnable examples; [`llms.txt`](./llms.txt) is a compact guide for
AI coding assistants.

**Requirements**: Go 1.25+, SurrealDB v3.3+ or v4.x (tested: 3.3, 4.0, 4.1), WebSocket endpoint (`ws://`/`wss://`; `http://` DSNs connect but have no transactions or live queries). SDK: `surrealdb.go/v2` v2.0.1.

---

## Upgrading from v1

v2 is a new major version: the module path gains `/v2` and a few APIs were
renamed or removed (full list in [CHANGELOG.md](./CHANGELOG.md#200---unreleased)).
v1.x keeps working for SurrealDB < 3.3 at the old path.

1. `go get github.com/dailaim/surrealdb-gorm/v2@v2.0.0` and replace every import
   `github.com/dailaim/surrealdb-gorm` → `github.com/dailaim/surrealdb-gorm/v2`
   (`/models`, `/types`, `/clauses` too).
2. Run SurrealDB v3.3+ or v4.x (v2.x and v3.1/v3.2 servers are not supported).
3. Replace the removed/renamed symbols:

| v1 | v2 |
|----|----|
| `Relate(ctx, d *Dialector, "person:1", "wishes", "product:2", data)` | `Relate(db.WithContext(ctx), personID, "wishes", productID, data)` with `*types.RecordID` ids; `data` may be nil |
| `LiveSelect`, `LiveNotifications`, `KillLiveQuery`, `CloseLiveNotifications`, `NewLiveQuery`, `LiveQuery.Kill` | `Live(db, table, LiveOptions{Diff: ...})` → `*LiveQuery` with `ID()`, `Notifications()` (`LiveNotification`), `Close()` |
| `db.Migrator().(surrealdb.Migrator)` / `surrealdb.Migrator{Migrator: ...}` | `surrealdb.MigratorOf(db)` |
| `db.Dialector.(*surrealdb.Dialector)` | `surrealdb.DialectorOf(db)` |
| `(*types.RecordID).StringToRecordID(s)` | `types.ParseRecordID(s)` or `types.NewRecordID(table, id)` |
| `types.NewPoint`, `NewLineString`, `NewPolygon`, `NewMultiPoint`, `NewMultiLineString`, `NewMultiPolygon`; type `GeometryLine` | `types.NewGeometryPoint`, `NewGeometryLineString`, `NewGeometryPolygon`, `NewGeometryMultiPoint`, `NewGeometryMultiLineString`, `NewGeometryMultiPolygon`; type `GeometryLineString` |
| `types.MustFloat64`, `MustInt64`, `MustUint64`, `SafeIntFromFloat64`, `IsSurrealNumber`, `SurrealMapToStruct` | `types.ToFloat64`, `ToInt64`, `ToUint64` (return an error); the others are gone/internal |
| `ListFiles(db, bucket, map[string]interface{}{...})` | `ListFiles(db, bucket, &surrealdb.ListFilesOptions{Prefix, Start, Limit})` |
| `RegisterCallbacks`, `CreateCallback`, `QueryCallback`, ... | nothing: registered automatically by `gorm.Open` |
| `SurrealTx`, `DriverResult` | `db.Transaction(...)` / `surrealdb.Transaction(...)`; `sql.Result` |
| matching error text (`strings.Contains(err.Error(), "already contains")`) | `errors.Is(err, surrealdb.ErrUniqueViolation)` and the other sentinels |

Behavior changes to check:

- `RecordID.String()` / JSON now escape like SurrealDB (`users:⟨john-doe⟩`,
  `article:⟨10⟩` for a string id, `article:10` for an int id), and
  `ParseRecordID("users:john-doe")` is an error (escape it or use `NewRecordID`).
- Errors from `Create`, `CreateMany`, `Delete`, commit and `Transaction` are
  `*surrealdb.Error`, prefixed `surrealdb <op>: `.
- `class:MTREE` indexes fail in `AutoMigrate` (use `class:HNSW`);
  `class:FULLTEXT` emits `FULLTEXT ANALYZER <name> BM25`.

---

## Connecting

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
| `surrealdb.ErrThrown` | a SurrealQL `THROW` ran (statement, `DEFINE FUNCTION` or `DEFINE EVENT`); the thrown text is in `err.Error()` | `An error occurred: ...` |
| `surrealdb.ErrQueryTimeout` | the statement ran past its `TIMEOUT` (a `context` deadline is `context.DeadlineExceeded`) | `... because it exceeded the timeout: 50ms` |
| `surrealdb.ErrTableNotFound` | read from a table that was never defined (SurrealDB 3+ errors instead of returning no rows) | `The table 'x' does not exist` |
| `surrealdb.ErrForeignKeyViolation` (also `gorm.ErrForeignKeyViolated`) | foreign key refers to a missing row, or a `RESTRICT` row is still referenced | `foreign key constraint fk_... violated: ...` |
| `surrealdb.ErrNotExecuted` | a statement abandoned because an earlier statement of its `BEGIN ... COMMIT` block failed (only `surrealdb.Query` reports it) | `The query was not executed due to a failed transaction` |
| `gorm.ErrRecordNotFound` | `First`/`Take`/`Last` found no row | — |

Table `PERMISSIONS` clauses never raise `ErrPermission`: SurrealDB silently filters the records instead.

Every query failure is a `*surrealdb.Error`; use `errors.As` for the details:

```go
var serr *surrealdb.Error
if errors.As(db.Error, &serr) {
    log.Printf("surrealdb %s failed (%s): %s\n%s", serr.Op, serr.Status, serr.Detail, serr.Query)
}
```

`db.Debug()` prints the SurrealQL the driver sends through GORM's logger, one
line per statement with the values inlined. Unquoted column names in
conditions match case-insensitively, as in SQL (`Where("Code = ?")` finds
the `code` field).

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

### gorm.Model works as-is

Models with GORM's integer auto-increment primary key — `gorm.Model`
(`ID uint`), or any `ID uint|int|int64` primary key — work unchanged, next to
`BaseModel` models:

```go
type User struct {
    gorm.Model           // ID uint, CreatedAt, UpdatedAt, DeletedAt
    Name      string
    CompanyID *uint
    Company   *Company   // belongs-to
    Pets      []Pet      // has-many (Pet.UserID uint)
    Languages []Language `gorm:"many2many:user_languages"`
}

db.AutoMigrate(&User{}, &Pet{}, &Company{}, &Language{})
u := User{Name: "Ann", Pets: []Pet{{Name: "Rex"}}}
db.Create(&u)                                  // u.ID == 1, the pet is saved too
db.First(&u, 1)                                // or Where("id = ?", 1), Find(&us, []int{1, 2})
db.Preload("Pets").Preload("Company").Find(&us)
db.Delete(&User{}, 1)
```

- The record id **is** the integer: `users:1`. Reads give back `1`, and `id`
  conditions against plain integers (`First(&u, 5)`, `Where("id IN ?", ids)`,
  `Where(&User{Model: gorm.Model{ID: 5}})`, `Delete(&User{}, 5)`) are matched to
  the record ids. `Order("id")` is numeric; `Select("max(id)")` works.
- Ids come from a SurrealDB sequence per table, `<table>_id_seq`
  (`DEFINE SEQUENCE`, created by `AutoMigrate` or by the first create),
  allocated in the same statement as the INSERT: one round trip for any batch,
  inside transactions too. Explicit ids are kept, and the sequence skips ids
  that are already taken (no later collision, as with MySQL). Like any
  sequence, ids are not reused after a rollback, so there can be gaps.
  `DropTable` removes the sequence.
- Foreign keys stay plain integers (`user_id = 1`). Associations are saved on
  Create/Save (in one transaction unless `SkipDefaultTransaction`), and
  `Preload` / `Association(...)` work for belongs-to, has-one, has-many,
  polymorphic and many2many join tables, with integer and RecordID keys.
  Generics `PreloadBuilder.LimitPerRecord(n)` is emulated on the server.
- `Joins` / `InnerJoins` are emulated (SurrealQL has no JOIN): association
  joins (`Joins("Company")`, `Joins("Manager.Company")`) load the related row
  in the same query; raw `LEFT|INNER JOIN t ON a.x = b.y [AND ...]` strings
  repeat rows per match as in SQL. Other join forms return an error.
- SQL spellings in `Table`/`Select`/`Where`/`Raw` are translated: table
  aliases (`Table("users AS u").Where("u.name = ?", n)`), `FROM (subquery) AS t`
  and `Table("(?) as u", subQuery)`, `CASE WHEN … END` (→ `IF … END`),
  `COALESCE`/`IFNULL` (→ `??`), `schema.table` (the schema must be the DSN's
  database) and a raw `INSERT INTO t (cols) VALUES …` gets its integer id from
  the sequence. A FROM list of several aliased sources (an SQL cross join)
  fails with `ErrUnsupportedSQL`.

Use `models.BaseModel` for SurrealDB-native ids (random `users:8tc3a1x7…`,
record links, graph edges); use `gorm.Model` for portable GORM code and
integer ids.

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

Also available: `types.Bytes`, `types.Regex`, and the geometry family — each type `GeometryX` has a constructor `NewGeometryX` (`NewGeometryPoint(lon, lat)`, `NewGeometryLineString`, `NewGeometryPolygon`, `NewGeometryMultiPoint`, `NewGeometryMultiLineString`, `NewGeometryMultiPolygon`, `NewGeometryCollection`).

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

The **`file`** type is supported via `types.File` (`f"bucket:/key"`, CBOR tag 55). Files are stable in SurrealDB 4.x; on 3.x the server needs `--allow-experimental files`.

```go
type Doc struct {
    models.BaseModel
    Attachment types.File `json:"attachment"` // f"bucket:/key"
}
surrealdb.MigratorOf(db).DefineBucket("mybucket", "memory") // v4 requires a backend
db.Create(&Doc{Attachment: types.NewFile("mybucket", "report.pdf")})

// The field is only a pointer; move the bytes with the file helpers.
err := surrealdb.PutFile(db, types.NewFile("mybucket", "report.pdf"), pdfBytes)
data, err := surrealdb.GetFile(db, types.NewFile("mybucket", "report.pdf"))
files, err := surrealdb.ListFiles(db, "mybucket", &surrealdb.ListFilesOptions{Prefix: "/rep", Limit: 50})
```

> `set<T>` is reachable as a schema type, but SurrealDB does not auto-coerce a plain array to a set on write.

---

## Record Links

A `types.Link[T]` field is a `record<T>` reference stored in the record;
`types.SliceLink[T]` is `array<record<T>>`. Write the link by setting its `ID`;
`Preload` turns into a SurrealDB `FETCH` and fills `Data`:

```go
type Author struct {
    models.BaseModel
    Name string `json:"name"`
}

type Post struct {
    models.BaseModel
    Title  string             `json:"title"`
    Author types.Link[Author] `json:"author"` // record<authors>
}

db.AutoMigrate(&Author{}, &Post{})
ann := Author{Name: "Ann"}
db.Create(&ann)
db.Create(&Post{Title: "Hello", Author: types.Link[Author]{ID: ann.ID}})

var post Post
db.Preload("Author").First(&post, "title = ?", "Hello") // ... FETCH author
fmt.Println(post.Author.Data.Name) // Ann
```

---

## Graph Relations (Edges)

SurrealDB models graph edges as first-class tables. An edge model embeds
`models.EdgeBaseModel[In, Out]` (ID, In, Out, timestamps, soft delete) or
`models.Edge[In, Out]` (ID, In, Out only) — never together with `BaseModel`.
`AutoMigrate` defines it as `TYPE RELATION FROM <in> TO <out>`.

```go
type Follows struct {
    models.EdgeBaseModel[User, User]
    Since time.Time `json:"since"`
}

err := db.AutoMigrate(&User{}, &Follows{})

// Typed: db.Create with the edge struct (extra fields included).
err = db.Create(&Follows{
    EdgeBaseModel: models.NewEdgeBaseModel[User, User](alice.ID, bob.ID),
    Since:         time.Now(),
}).Error

// Direct: RELATE (data may be nil). Context comes from db.WithContext(ctx);
// pass the tx inside db.Transaction(...) to create the edge in that transaction.
edge, err := surrealdb.Relate(db.WithContext(ctx), alice.ID, "follows", bob.ID,
    map[string]any{"since": time.Now()})
```

### Many-to-many through an edge (Preload)

```go
type Buyer struct {
    models.BaseModel
    Name     string
    Products []Product `gorm:"many2many:wishlists;joinForeignKey:in;joinReferences:out"`
}

type Product struct {
    models.BaseModel
    Name string
}

type Wishlist struct { // the edge table "wishlists"
    models.Edge[Buyer, Product]
    Note string
}

db.AutoMigrate(&Buyer{}, &Product{}, &Wishlist{})
db.Model(&buyer).Association("Products").Append(&product) // RELATE buyer->wishlists->product

var b Buyer
db.Preload("Products").First(&b, "id = ?", buyer.ID) // graph traversal / FETCH
```

`Association.Append` cannot set extra edge fields (`Note`); create the edge
with `db.Create(&Wishlist{Edge: models.NewEdge[Buyer, Product](b.ID, p.ID), Note: "gift"})`
instead.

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

Nested `tx.Transaction(...)` and `tx.SavePoint`/`tx.RollbackTo` work: SurrealDB has
no savepoints, so the driver snapshots the database inside the transaction and
`RollbackTo` writes the difference back (a failed restore cancels the whole
transaction). Each savepoint reads the whole database, bounded by
`Dialector.SavePointMaxRecords` (default 10000, `ErrSavePointTooLarge`); for large
databases use `gorm.Session{DisableNestedTransaction: true}`. Schema changes are not
rolled back, and `VALUE`-clause fields/events see the restore writes.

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
    Title     string    `json:"title"`
    Embedding []float64 `gorm:"type:array<float>;index:idx_emb,class:HNSW,option:dimension=768 dist=cosine efc=150 m=12"`
}
db.AutoMigrate(&Doc{})

// k-nearest-neighbors search (operator <|k,EF|>). GORM expands a slice bound
// to ? into a list "(a, b, c)", so write the vector as an array literal;
// json.Marshal of a []float64 gives one ("[0.1,0.2,...]").
vec, _ := json.Marshal(queryVec)
var nearest []Doc
db.Where("embedding <|5,100|> " + string(vec)).Find(&nearest)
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
m.RenameTable("old_table", "new_table") // copies records, keeps ids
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
// ? placeholders are bound as SurrealQL parameters ($p1, $p2, ...).
type NameAge struct {
    Name string
    Age  int
}
var people []NameAge
db.Raw("SELECT name, age FROM users WHERE age > ? ORDER BY name", 18).Scan(&people)

var names []string
db.Raw("SELECT VALUE name FROM users WHERE age > ?", 18).Scan(&names)

// Write statements
db.Exec("UPDATE users SET active = false WHERE last_login < ?", cutoff)

// Iterate real *sql.Rows
rows, err := db.Raw("SELECT name, age FROM users ORDER BY name").Rows()
if err != nil {
    return err
}
defer rows.Close()
for rows.Next() {
    var p NameAge
    db.ScanRows(rows, &p)
}
```

Columns are derived from the first document's keys.

---

## Typed Raw SurrealQL (`surrealdb.Query`)

`db.Raw` hands the first statement's result over as GORM rows: right for
scanning records into structs, lossy for everything else. For SurrealQL that
rows cannot express — multi-statement scripts (`LET`, `IF`, `BEGIN ... COMMIT`),
`RETURN` of arrays and scalars, graph traversals, record ids and `NONE` that
must keep their types — use `surrealdb.Query`: one result per statement, typed
as SurrealDB sent it.

```go
res, err := surrealdb.Query(db.WithContext(ctx), `
    LET $p = CREATE person CONTENT $data;
    RETURN $p.id;
    RETURN [3];
    RETURN NONE`, map[string]any{"data": map[string]any{"name": "Ana"}})
if err != nil {
    return err // the call failed (connection, parse error, finished tx): nothing ran
}
if err := res.Err(); err != nil {
    return err // one or more statements failed; errors.Is works on it
}
id := res[1].Result.(models.RecordID) // record ids stay record ids
arr := res[2].Result.([]any)          // []any{int64(3)}: an array stays an array
_ = res[3].Result == models.None      // NONE is models.None, NULL is nil
```

(`models` here is `github.com/surrealdb/surrealdb.go/v2/pkg/models`.)

- Each `StatementResult` has `Status` (`"OK"`/`"ERR"`), `Time` (server time),
  `Result` (SDK types: `models.RecordID`, `models.CustomDateTime`,
  `models.DecimalString`, ...; ints are `int64`, floats `float64`; SurrealDB 4
  sized numbers keep their kind) and `Err` (a `*surrealdb.Error`, classified by
  the sentinels: `ErrThrown`, `ErrQueryTimeout`, `ErrTableNotFound`,
  `ErrNotExecuted` for statements abandoned by a failed `BEGIN ... COMMIT`, ...).
- Decode into Go types with `surrealdb.ResultAs[T](res[i])`, or run and decode
  the last statement in one call:

```go
ids, err := surrealdb.QueryAs[[]models.RecordID](db,
    "SELECT VALUE id FROM person WHERE age > $min", map[string]any{"min": 18})
n, err := surrealdb.QueryAs[int](db, "RETURN count(SELECT * FROM person)", nil)
```

- `vars` are converted like any bound parameter (`time.Time`, `*types.RecordID`,
  `types.Duration`, ...). Called with the `tx` of `db.Transaction(...)`, the
  statements run in that transaction.

When to use which: **`db.Raw(...).Scan(&structs)`** to load records into
structs (GORM column mapping, integer ids of `gorm.Model`); **`surrealdb.Query`**
for multi-statement or raw typed results.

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
podman run -d -p 8001:8000 surrealdb/surrealdb:v4.1.4 start --user root --pass root
SURREALDB_FILES_TEST=1 SURREALDB_DSN="ws://localhost:8001/rpc?namespace=test&database=test&username=root&password=root" \
  go test ./test/ -run TestFileType
```

---

## Architecture

```
doc.go              Package overview (pkg.go.dev)
surrealdb.go        Open(), New(Config), Relate(), MigratorOf(), DialectorOf()
connection.go       Auto-reconnecting WebSocket connection (rews)
dialector.go        Dialector, DataTypeOf, edge table registry
driver.go           ConnPool, ExecContext, BeginTx, SQL rewrites
executor.go         Query execution, tx routing, logging, parameter serialization
result_scan.go      Result decoding through gorm.Scan (Scanner, serializer, maps, NULL)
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
docs/reference/     SurrealDB reference docs (separate module; not in the Go module zip)
llms.txt            Compact usage guide for AI coding assistants
```

---

## Limitations

- **Single connection (no pool)**: requests are serialized over one mutex-guarded WebSocket. Correct and concurrency-safe (transactions are UUID-tagged), but not a throughput pool.
- **Preload cardinality**: SurrealDB `FETCH` returns only the first related record for 1:N edges. Use raw `SELECT ... FETCH` for bulk graph traversal.
- **Interactive transactions** require SurrealDB v3+ (WebSocket only).
- **`PrepareStmt`** caches statement *text* in GORM's cache (SurrealDB has no server-side prepared statements); single-record CREATE, bulk INSERT and RELATE are SDK calls and bypass it. `db.DB()` returns a `*sql.DB` whose `Close` closes the connection; its pool settings open no extra connections.
- **Reconnection** recovers transient drops (server stays up, token valid); a full server restart that wipes state / regenerates signing keys is not recoverable.
- **`set<T>`** is not auto-coerced from arrays on write. The **`file`** type (via `types.File`) is stable on 4.x; 3.x needs `--allow-experimental files`.
- **No implicit order**: without `ORDER BY`, SurrealDB returns rows in no particular order, so `Find`/`Take` with `Limit` return an arbitrary subset. Use `Order(...)`; `First`/`Last` order by id.
- **`time.Duration`** is stored as int nanoseconds; use `types.Duration` for a native `duration` field.

---

## License

MIT
