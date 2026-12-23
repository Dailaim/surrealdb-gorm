# AGENTS.md — SurrealDB GORM Driver

> This file is for AI coding agents working on the driver itself. It contains
> architectural decisions, conventions, and critical context that is NOT in
> README.md. For *using* the driver, the short reference is [`llms.txt`](./llms.txt)
> (one right way per task, do/don't list); the package overview with runnable
> examples is `doc.go` + `example_test.go` (pkg.go.dev).

## Project Overview

This is a **GORM v2 driver for SurrealDB**. It maps GORM's relational model
onto SurrealDB's document-graph hybrid database, leveraging native SurrealQL
features rather than emulating them in Go.

- **Package**: `github.com/dailaim/surrealdb-gorm/v2` (v2 module; v1.x stays at
  `github.com/dailaim/surrealdb-gorm` for SurrealDB < 3.3)
- **Package name**: `surrealdb` (Go convention, no underscores)
- **SDK**: `github.com/surrealdb/surrealdb.go/v2` v2.0.1 (CBOR wire protocol)
- **Server**: SurrealDB v3.3+ and v4.x (the SDK v2 range; v1 could not write
  datetimes to 4.0). On connect, `Initialize` signs in, then runs
  `DEFINE NAMESPACE/DATABASE IF NOT EXISTS` before `USE` because v3 no longer
  auto-creates them (v2 did).
- **Connection**: WebSocket DSNs use the SDK's reliable-websocket (`rews`) via
  `connection.go`'s `dialConn`, which auto-reconnects and replays SignIn token +
  USE on transient drops. Tune/disable with `ReconnectInterval` (see `dialConn`).
  Still a single connection (no pool); the SDK mutex-serializes requests and tags
  transactions by UUID, so it is concurrency-safe.
- **DSN format**: `ws://host:port/rpc?namespace=NS&database=DB&username=USR&password=PWD`

---

## Critical Type System Decisions

### Custom Types → SDK CBOR Mapping

The SDK uses CBOR, not JSON, for the wire protocol. Passing a raw
`time.Time` serializes as a struct, which SurrealDB rejects with:

```
Expected datetime but found {...}
```

**Solution**: `types/sdk.go` contains `ToSDKValue(v interface{}) interface{}` which
converts (recursively, through maps and slices) every custom type to its SDK-native CBOR-tagged counterpart:

| Custom Type | SDK CBOR Type | Pointer? |
|-------------|---------------|----------|
| `types.DateTime` | `*models.CustomDateTime` | Yes (pointer receiver on MarshalCBOR) |
| `types.Duration` | *(none — `durationWire` emits canonical tag 14 `[]`/`[s]`/`[s, ns]`)* | value receiver `MarshalCBOR` |
| `types.Decimal` | `models.DecimalString` (tag 10) | No |
| `types.UUID` | `models.UUID` | No (value receiver) |
| `types.GeometryPoint` | `*models.GeometryPoint` | Yes |
| `types.GeometryLineString` | `*models.GeometryLine` | Yes |
| `types.GeometryPolygon` | `*models.GeometryPolygon` | Yes |
| `types.GeometryMultiPoint` | `*models.GeometryMultiPoint` | Yes |
| `types.GeometryMultiLineString` | `*models.GeometryMultiLine` | Yes |
| `types.GeometryMultiPolygon` | `*models.GeometryMultiPolygon` | Yes |
| `types.GeometryCollection` | `*models.GeometryCollection` | Yes |
| `[]byte` (Bytes) | `models.Bytes` | No (value) |
| `types.File` | *(none — emits CBOR tag 55 `[bucket, key]` directly)* | value receiver `MarshalCBOR` |

Values SurrealDB cannot hold (negative durations, datetimes outside chrono's
range, decimals past 96 bits / 28 fractional digits, malformed UUIDs and
geometries, non-key record id keys, non-string map keys) become a
`refusedValue` (types/wire.go) whose `MarshalCBOR` fails, so the query errors
instead of writing another value.

### RecordID Parsing

```go
id := types.NewRecordID("users", "john-doe")       // structured; string ids need no escaping
id, err := types.ParseRecordID("users:⟨john-doe⟩") // SurrealQL text form
id := types.MustRecordID("users:abc")               // panics; constants/tests only
```

`ParseRecordID` and `RecordID.String()` follow SurrealQL rules and round-trip:
`users:42` is an `int64` id, `users:⟨42⟩` a string id, ids with characters
outside `[A-Za-z0-9_]` are escaped with `⟨…⟩` (backticks also accepted), and an
unescaped `users:john-doe` is rejected. Never build `type::record("t:id")` /
`type::thing` strings — pass the `RecordID` as a parameter instead (SurrealDB 4
rejects `type::record("user:john-doe")`).

Primary key → record id (`record_key.go`): a RecordID PK is the record id; any
other PK value `v` is stored at `table:v` (ints as int64: `users:1`), a
composite PK at `table:[a, b]`. Update/Delete/Save/OnConflict address records
by that id (`UPDATE $id`, `DELETE $id`, `INSERT ... ON DUPLICATE KEY UPDATE` in
`upsert.go`).

### Id model: RecordID models and gorm.Model side by side

Two kinds of models coexist (`autoincrement.go`):

- **RecordID models** (`models.BaseModel`, `ID *types.RecordID`): the id is a
  record id, random unless set. Unchanged by the integer-key support.
- **Plain-key models** (`gorm.Model`, `ID uint|int|int64`, string `id` PKs):
  the record id is `table:key`. `autoIncrementField(sch)` is the single
  integer PK with GORM's AutoIncrement flag (GORM sets it for an integer `ID`).
  - **Allocation**: `createRecords`/`CreateMany` → `insertWithSequence`: one
    query `DEFINE SEQUENCE IF NOT EXISTS <table>_id_seq START 1; LET $sg_free =
    <n × sequence::nextval> filtered by !record::exists; LET $data = rows with
    ids; IF enough { INSERT … } ELSE { NONE }; $sg_free`. If explicit ids took
    some values, it retries asking for twice as many (bounded). Works inside
    interactive transactions (it is a plain query on the tx). Sequences are
    never rolled back (gaps). The id is written back with `field.Set`
    (`->:false` fields are skipped); map creates get `map["id"] = int64`.
  - **Registry**: `Dialector.keyTables` (`noteSchema`/`noteStatement`, called by
    AutoMigrate and every callback) remembers how each table is keyed, so raw
    reads (`sqldriver.go`) and FETCHed records can map `users:5` back to `5`
    (`unwrapRecordKeys`) without a model.
  - **Reads**: `executeSQL` unwraps record ids of plain-key tables before
    decoding, then assigns every field through the destination's GORM schema
    (`assignSchemaFields`: column names, not JSON names; `sql.Scanner` fields get
    driver values). Pluck/Scan into `[]uint` and `Rows()` see plain ints.
  - **Conditions**: `mapKeyComparisons` rewrites the *vars* of `id <op> $pN` /
    `id IN (...)` to `table:N` (table = qualifier, else the FROM of the
    enclosing (sub)query, else the statement table; composite keys skipped),
    so `optimizeFindByID(List)` then turns them into direct record access.
    `max/min/sum/avg(id)` aggregate `record::id(id)` (`rewriteIDAggregates`).
    `unwrapSubqueryKeys` makes `fk IN (SELECT id ...)` / `id IN (SELECT fk ...)`
    compare keys. `coerceConditionValues` turns ints compared with Go-string
    fields (polymorphic `owner_id`) into strings and expands composite
    `(a, b) IN ((..))` into OR-of-AND.
  - **Associations**: GORM's own `SaveBeforeAssociations`/`SaveAfterAssociations`/
    `DeleteBeforeAssociations` and `Preload` callbacks are registered
    (`register.go`); `beginAssociationTx` opens GORM's default transaction only
    for statements on models with relationships (the driver no longer forces
    `SkipDefaultTransaction`). Many2many through an *edge* table is omitted from
    them (`saveAssociations`) and keeps the RELATE / graph path. Many2many
    association queries (`JOIN join_table ON ...`) become `IN (SELECT VALUE fk
    FROM join_table WHERE ...)` (`rewriteJoinTable`; several key links:
    `[a, b] IN (SELECT VALUE [fa, fb] ...)`, `rewriteMultiKeyJoin`). SQL
    `EXISTS (subquery)` (generics `Set(clause.Association{...})`) is
    decorrelated into `IN (SELECT VALUE ...)` or uses `$parent`
    (`exists_rewrite.go`).
  - **Composite keys with `id`** (`ID`+`Locale` → `blogs:[1, 'ZH']`):
    `keyCompositeID+i` in the registry; `id` reads as part i, `id` comparisons
    become `record::id(id)[i]` (`compositeIDRefs`), the id part is allocated
    from the sequence (`compositeRecordKey`).
  - **Write conflicts** ("can be retried") are retried for GORM's default
    transaction (`commitOrRetry` re-runs the processor from the snapshot taken
    in `beginAssociationTx`) and single non-tx statements (`queryRetrying`),
    never inside user transactions (`tx_retry.go`).
  - **Joins()** (`join_emulate.go`, `join_decode.go`): `buildQuerySQL` hands a
    statement with `Statement.Joins` to `buildJoinQuerySQL`. Association joins
    are correlated projections `(SELECT … FROM t WHERE … $parent.fk … LIMIT
    1)[0] AS Rel` (nested for `A.B`; belongs-to on a plain key is
    `type::record('t', $parent.fk)`), raw SQL joins fold over the rows with
    `array::flatten(rows.map(|$sg_r| (SELECT … WHERE <ON>).map(… object::extend
    …) [|| [$sg_r]]))`; base-only WHERE conjuncts run inside, the rest outside.
    A `joinPlan` in `Statement.Settings` makes `executeSQL` call `joinDecode`
    (columns by position for repeated names, association fields by schema).
    DryRun keeps GORM's JOIN SQL. On 3.3 a *function* FROM source loses
    ORDER BY + LIMIT, so the joined rows are wrapped in `(SELECT * FROM …)`.
    Raw `SELECT … FROM t [a] JOIN … ON …` (Raw/Scan/Find/Rows) takes the same
    path via `translateRawJoins` (`raw_join.go`); the bridge returns its rows
    with repeated columns (`segmentRows`); other shapes → `ErrUnsupportedSQL`.
- A Go `string` field that GORM types as int (a FK following an integer PK)
  is defined as `string` by `DataTypeOf`.

Numbers: `types.ToInt64` / `ToFloat64` / `ToUint64` coerce whatever numeric Go
type a schemaless result holds.

Geometry: every type `types.GeometryX` (GeoJSON name: `Point`, `LineString`,
`Polygon`, `MultiPoint`, `MultiLineString`, `MultiPolygon`, `Collection`) has
a constructor `types.NewGeometryX`.

**Rule**: Before sending ANY value to the SDK via `db.Exec`, `db.Raw`, or
callbacks, pass it through `ToSDKValue`. This is already done in:
- `callback_create.go`
- `driver.go`
- `executor.go`

### JSON Marshaler Trap

Do NOT rely on `json.Marshaler` for SDK types. If you do something like:

```go
if m, ok := v.(json.Marshaler); ok { return m.MarshalJSON() }
```

`time.Time` will be converted to an RFC3339 string BEFORE the SDK sees it,
which SurrealDB rejects. Always route through `ToSDKValue` first.

### Geometry Stack Overflow Fix

Geometry types used to stack-overflow on `MarshalJSON` / `UnmarshalJSON` due to
infinite recursion on embedding `models.GeometryPoint`. Fixed by using the
`type Alias` pattern:

```go
func (p GeometryPoint) MarshalJSON() ([]byte, error) {
    type Alias models.GeometryPoint // breaks recursion
    return json.Marshal((*Alias)(&p))
}
```

### Geometry Scan Formats

`GeometryPoint.Scan` handles THREE input formats from SurrealDB:
1. **GeoJSON**: `{"type":"Point","coordinates":[x,y]}`
2. **SurrealDB tuple**: `[x, y]`
3. **SDK struct**: `{"Longitude":x,"Latitude":y}`

All three must be supported because different query paths return different
representations.

---

## Schema Migration (Migrator)

Get the driver's migrator (with DefineEvent, AlterField, DefineBucket, analyzers, ...)
with `surrealdb.MigratorOf(db)`; it panics if `db` was not opened with this driver.
For the raw `*Dialector` (ExplainQuery, SDK `Conn`) use `surrealdb.DialectorOf(db)`.
Every public entry point takes `*gorm.DB`; the context comes from `db.WithContext(ctx)`.

### Table Creation

- Tables are created with `DEFINE TABLE ... SCHEMALESS` by default
- If a model implements `models.SchemaFull` (method `SchemaFull() bool` returning `true`), the table is created as `SCHEMAFULL`
- Edge tables use `DEFINE TABLE ... TYPE RELATION FROM in_table TO out_table`
  (native SurrealDB syntax, not separate `DEFINE FIELD in/out`)

### Field Definitions

- `option<datatype>` is used for nullable fields (documented SurrealDB syntax)
- `datatype` (not wrapped) for non-null fields
- `READONLY` is controlled by the `gorm:"readonly"` struct tag, NOT hardcoded on `created_at`/`id`
- `DEFAULT` is generated from GORM's `default` tag by `defaultExpr` (`migrator_info.go`):
  numbers unquoted, strings quoted once, `now()`/`CURRENT_TIMESTAMP` → `time::now()`
- SQL `type:` tags (`varchar(n)`, `bigint`, `timestamp`, ...) map to SurrealDB types (`datatype.go`)
- `REFERENCE ON DELETE UNSET` for optional `record<T>`
- `REFERENCE ON DELETE REJECT` for `NotNull` `record<T>` (a relationship's
  `constraint:OnDelete:` wins)
- String `size:` / `varchar(n)` → `ASSERT string::len($value ?? '') <= n`;
  `ColumnTypes` parses it back as `Length()`

### Constraints, views, rename (`constraint.go`, `migrator.go`, `alter.go`)

- Foreign keys are events, named like GORM's constraints: `fk_<table>_<rel>`
  on the child table THROWs when the referenced row is missing (→
  `ErrForeignKeyViolation`); `<name>__parent` on the referenced table runs
  OnDelete/OnUpdate actions (only defined when the tag has one). The spec is
  JSON in the event COMMENT; `DropTable`/`RenameTable` use it to drop or
  rewrite the events of other tables. Not ASSERT: v4 schema clauses must not
  write, and events give one named object for Has/DropConstraint.
- `CreateView` → `DEFINE TABLE v AS SELECT ...` (one table; JOINs refused).
- `RenameTable` → one transaction: redefine + `INSERT INTO new (SELECT * FROM old)`
  + `REMOVE TABLE old`; sequence restarts at the old one's next value.

### Index Definitions

- UNIQUE: `DEFINE INDEX ... UNIQUE`
- FULLTEXT: `DEFINE INDEX ... FULLTEXT ANALYZER <name> BM25` (the v2 form
  `SEARCH ANALYZER` is a parse error on v3/v4)
- Fulltext analyzer name can be passed via `gorm:"index:,class:FULLTEXT,option:analyzer:myAnalyzer"`
- Every index is sent `CONCURRENTLY`: on SurrealDB 4.0 a blocking `DEFINE INDEX` waits for
  all open transactions on the server (see `execIndex`)

### Smart Migration

- `OVERWRITE` (v2.0+) is used for existing field changes
- `removeObsoleteFields` queries `INFO FOR TABLE x`, compares with current GORM
  schema, and drops fields that no longer exist

### Link / SliceLink Type Inference

`DataTypeOf` in `dialector.go` infers:
- `Link[T]` → `record<table_of_T>`
- `SliceLink[T]` → `array<record<table_of_T>>`

The table name comes from `Link[T].GormDataType()`: `T`'s `TableName()` method
if it has one, otherwise GORM's default `NamingStrategy` on the type name (a
custom `gorm.Config.NamingStrategy` is not consulted). `SliceLink[T]` wraps it in
`array<...>`.

---

## Graph Relations (Edges)

### Edge Model

```go
type Wishes struct {
    models.Edge[Person, Product]  // ID, In, Out links
    Since time.Time `json:"since"`
}
```

- `models.Edge[T, U]` provides `ID`, `In`, `Out`, `InTableName()`, `OutTableName()`
- Its fields are **flattened** into the parent table (no nested `edge` blob) because `Edge` does **not** implement `driver.Valuer` / `sql.Scanner`
- **Do NOT mix with `models.BaseModel`** — `Edge` already has its own `ID`; embedding both would create duplicate ID fields.
- Use `models.EdgeBaseModel[T, U]` (instead of `Edge`, still without `BaseModel`) when you need timestamps + soft-delete on an edge:
  ```go
  type Wishes struct {
      models.EdgeBaseModel[Person, Product]  // ID, In, Out, CreatedAt, UpdatedAt, DeletedAt
      Since time.Time
  }
  ```
- Constructor for edges with timestamps: `models.NewEdgeBaseModel[T, U](inID, outID *types.RecordID)`
- `Association.Append` on `EdgeBaseModel` edges automatically sets `created_at = time::now(), updated_at = time::now()` via native `RELATE ... SET`
- Soft-delete on edges is fully supported: `db.Delete(&edge)` sets `deleted_at`, normal queries hide it, `.Unscoped()` reveals it
- `inferEdgeEndpointTable` uses reflection to call `InTableName()` / `OutTableName()`
- Edge table is registered via `Dialector.RegisterEdgeTable` so that callbacks can
distinguish edge tables from regular tables

### Native RELATE Statement

```go
surrealdb.Relate(db, personID, "wishes", productID, map[string]any{"since": time.Now()})
```

Runs the SDK `relate` RPC (`person:1->wishes->product:2` with `since` as content)
inside the open `db.Transaction` if `db` is the tx handle. `db.Create(&edge)` on
an edge model instead emits `RELATE in -> table -> out SET ...` (`callback_create.go`).

### Fetch (Preload)

`handlePreloadAsFetch` splits the preloads: GORM relationships (belongs-to,
has-one, has-many, polymorphic, many2many with a join table) stay in
`Statement.Preloads` for GORM's foreign-key preloader (`gorm:preload`, one
`WHERE fk IN (...)` query per relation, any key type); record-link fields
(`types.Link`/`SliceLink`) become `FETCH`, and many2many through an edge table a
graph traversal in the SELECT list.

Generics `LimitPerRecord(n)` makes GORM wrap the preload query in
`SELECT * FROM (SELECT *, ROW_NUMBER() OVER (PARTITION BY fk ORDER BY …) AS
gorm_preload_rnn …) t WHERE gorm_preload_rnn <= n`; `preload_limit.go`
(hooked at the top of `buildQuerySQL`) replaces it with a block
`{ LET $gorm_rows = (<inner ORDER BY …>); RETURN <first n per fk> }`.

`FETCH` is SurrealDB's native graph traversal. The driver implements those
`Preload`s using native `FETCH out` / `FETCH in` where possible. However,
SurrealDB FETCH has cardinality limits (returns only the first related record
for 1:N edges). Tests that need bulk graph operations use native `SELECT ... FETCH`
or raw queries instead of GORM Preload.

---

## Live Queries (Real-Time Subscriptions)

```go
live, err := surrealdb.Live(db.WithContext(ctx), "users", surrealdb.LiveOptions{Diff: false})
defer live.Close()
for n := range live.Notifications() { // surrealdb.LiveNotification
    // n.Action: LiveCreate / LiveUpdate / LiveDelete / LiveKilled
    // n.Result: map[string]any (nil in diff mode; n.Patch has the ops)
    var u User
    _ = n.Decode(&u)
}
```

- `Live` is the only entry point; it returns a `*LiveQuery` (`ID()`,
  `Notifications()`, `Close()`). Callers never import the SDK's `connection` package.
- `Close` is idempotent and sends `KILL` to the server. Cancelling the context
  from `db.WithContext(ctx)` does the same and closes the channel.
- The channel also closes after a `LiveKilled` notification (server ended the
  query) or when the connection closes; `Close` then does not send `KILL`.
- Only works with WebSocket connections (not HTTP)
- Raw `LIVE SELECT` via GORM `db.Raw(...).Scan(...)` is NOT supported because
the driver returns the live ID via a different mechanism

---

## Transactions

Two supported ways; there is no third (do not send `BEGIN`/`COMMIT` through
`db.Exec`):

- `db.Transaction(func(tx *gorm.DB) error { ... })` — native interactive
  transaction on the WebSocket (`Dialector.BeginTx`, SurrealDB v3+). GORM calls
  on `tx` and `Relate(tx, ...)` run inside it (read-your-own-writes); a commit
  conflict is `ErrTransactionConflict` and is safe to retry. Nested
  `tx.Transaction` / `SavePoint` / `RollbackTo` are emulated (`savepoint.go`:
  whole-database snapshot per savepoint, diff written back on RollbackTo, a
  failed restore aborts the tx); bounded by `Dialector.SavePointMaxRecords`.
- `surrealdb.Transaction(db, func(tx *surrealdb.Tx) error { tx.Exec(q, params); return tx.Err() })`
  — collects raw SurrealQL and sends one `BEGIN TRANSACTION; ...; COMMIT TRANSACTION;`
  query; `$name` params are namespaced per statement.

---

## Events (Database Triggers)

```go
m.DefineEvent("users", "audit_log", surrealdb.EventOptions{
    When: "$before.email != $after.email",
    Then: "CREATE `logs` SET user = $value.id, action = 'email changed', at = time::now()",
})
```

- `WHEN` condition controls when the event fires
- `THEN` is the action (can be a block or expression)
- `ASYNC` with optional `RETRY` and `MAXDEPTH` supported
- **WARNING**: Events that UPDATE the same table can cause infinite recursion.
Always use `WHEN "$event = 'CREATE'"` or similar guards.

---

## Analyzers (Full-Text Search)

```go
m.DefineEdgeNgramAnalyzer("autocomplete", 2, 10)
m.DefineSnowballAnalyzer("english", "english")
m.DefineBasicAnalyzer("simple")
```

- `DEFINE ANALYZER` with TOKENIZERS and FILTERS
- Pre-built helpers for common patterns: basic, edge-ngram, snowball, n-gram, ASCII
- Fulltext indexes reference the analyzer by name: `FULLTEXT ANALYZER <name> BM25`

---

## Changefeed (CDC)

```go
m.SetTableChangefeed("users", "1h", false)  // enable
m.DropTableChangefeed("users")               // disable

sql := surrealdb.ShowChangesSQL("users", time.Now().Add(-time.Hour), 10)
```

- `CHANGEFEED` is defined on tables via `ALTER TABLE ... CHANGEFEED <duration>`
- `INCLUDE ORIGINAL` stores reverse diffs (before-image)
- `SHOW CHANGES FOR TABLE ... SINCE ... LIMIT ...` replays mutations
- Reading changefeeds via GORM `Scan` is unreliable due to driver limitations;
use raw query execution and handle the result yourself

---

## ALTER TABLE / ALTER FIELD

```go
m.MakeFieldReadonly("users", "email")
m.MakeFieldMutable("users", "email")
m.ChangeFieldType("users", "age", "int")
m.AddFieldAssert("users", "name", "string::len($value) > 0")
m.CompactTable("users")
m.SetTableSchemaFull("users")
```

- Supports `DROP TYPE`, `DROP READONLY`, `DROP ASSERT`, `DROP DEFAULT`, etc.
- `ALTER FIELD IF EXISTS ON TABLE` syntax (note: `ON` keyword, no `TABLE` keyword after `ON`)
- `m.DropField(table, column)` — removes a field
- `m.RenameField(table, old, new)` — renames a field
- `m.RemoveTableIndex(table, name)` — drops an index
- `m.RenameTable(old, new)` — renames a table (GORM Migrator method; redefines + copies records in one transaction, keeps ids and the id sequence)
- Convenience wrappers for common operations

---

## Testing Conventions

- All tests live in `test/` package (external test package)
- DSN comes from `SURREALDB_DSN` (env), falling back to `ws://localhost:8000/rpc`
- Credentials: `root` / `root`, namespace `test`, database `test`
- `setupDB(t)` creates a fresh GORM connection and AutoMigrates `User`
- Tests should clean up tables they create to avoid cross-test pollution
- `db.Raw(...).Rows()` returns real `*sql.Rows` (via `sqldriver.go`); raw
  `LIVE SELECT` scan is still skipped (`TestLiveQueryViaRaw`)
- Gated tests (skipped by default): `TestReconnectAfterDrop`
  (`SURREALDB_RECONNECT_TEST`, restart/pause the server mid-run) and
  `TestFileType` (`SURREALDB_FILES_TEST`; files are stable on 4.x, 3.x needs
  `--allow-experimental files`)
- CBOR conformance: `types/protocol_vectors_test.go` (write: `ToSDKValue` +
  SDK codec must give the server's bytes, or the same value with another float
  width / map order; read: JSON round trip and `Scan`; every `reject` vector
  must be unwritable, checked with `cborvectors.ValidateWire`),
  `protocol_vectors_internal_test.go` (database/sql rows and `Pluck`) and
  `test/protocol_vectors_live_test.go` (GORM round trip, server-side `=` with
  the vector's SurrealQL). The vectors are surrealdb-protocol v0.15.0 (the
  release surrealdb.go v2.0.1 pins), vendored under
  `internal/cborvectors/testdata`; set `SURREALDB_PROTOCOL_DIR` to a checkout
  to try another release (the tests skip when no vectors are found). Checks the
  driver cannot pass are listed with their reason in `knownGaps` /
  `protocolReadGaps` / `liveVectorGaps`; one that starts passing fails the test.

### Known Test Workarounds

- `TestBulkGraphOperations`, `TestPreloadWithComplexQuery`, `TestReversePreloadMassive`:
  Use native `SELECT ... FETCH` instead of GORM Preload because SurrealDB FETCH
  has cardinality limits for 1:N edges.

---

## File Inventory

| File | Purpose |
|------|---------|
| `surrealdb.go` | Dialector registration, `Open()`, `New(Config)`, `Relate()`, `MigratorOf()`, `DialectorOf()` |
| `connection.go` | `dialConn` — auto-reconnecting WebSocket (rews) |
| `dialector.go` | `Dialector` struct, `Initialize` (v3 ns/db create), `DataTypeOf`, `ExplainQuery`, `Migrator()` |
| `driver.go` | `Conn`/`Result`, `ExecContext`, `BeginTx`, `rewriteExecSQL`, `extractRecordID` |
| `errors.go` | Typed `*surrealdb.Error` (`errors.As`), sentinels for `errors.Is` (`ErrUniqueViolation`, ...), `classifyError`, `wrapError` |
| `executor.go` | Query execution, tx routing (`execTxQuery`/`txFromStatement`), final SurrealQL left in `Statement.SQL` for GORM's logger (`setLoggedSQL`, explain.go), `ToSDKValue` |
| `column_case.go` | Unquoted identifiers in built SQL folded onto the model's column names (`Where("Code = ?")` → `code`), as SQL treats them case-insensitively |
| `result_scan.go` | Result decoding: a `gorm.Rows` over the SDK values fed to `gorm.Scan` (as for SQL rows); `assignResult` is the one value → destination conversion (Scanner, serializer, map, NULL/NONE reset) |
| `query.go` | `Query` / `QueryAs` / `ResultAs`: raw SurrealQL, one typed `StatementResult` per statement (NONE kept, ints int64), tx routing incl. PrepareStmt |
| `sqldriver.go` | `database/sql/driver` layer → real `*sql.Rows` for `db.Raw().Rows()`; the `*sql.DB` of `db.DB()` (`Close` closes the connection) |
| `sql_rewrite.go` / `in_lists.go` | Text-level SQL → SurrealQL rewrites applied to every statement (`NOT` → `!(…)`, `LIKE` → `string::matches`, aggregates, `GROUP ALL`, `IS NULL` also NONE, `IN (…)` lists/subqueries); `rewriteSQLText` is the statement-independent set |
| `dialect_rewrite.go` | Token-based (quote/bracket-aware, no regex) SQL dialect translation run first on every statement (`translateSQLDialect`): table and FROM-subquery aliases (`u.col` → `col`, correlated → `$parent.col`; `Statement.Table` back to the real table), `CASE` → `IF`, `COALESCE`/`IFNULL` → `??`, `schema.table`, ids for raw `INSERT` into integer-keyed tables; `ErrUnsupportedSQL` |
| `explain.go` | `Dialector.Explain` (`$pN` → SurrealQL literals, for `ToSQL`/logs), DryRun Create SQL |
| `batch.go` | `CreateMany()` for native SurrealDB batch INSERT |
| `callback_create.go` | GORM CREATE callback with CBOR serialization |
| `callback_delete.go` | GORM DELETE callback (conditional WHERE for global deletes) |
| `callback_update.go` | GORM UPDATE callback |
| `callback_query.go` / `callback_raw.go` / `callback_row.go` | SELECT / raw / Row(s) callbacks |
| `callback_preload.go` / `callback_edge.go` | Preload split (GORM FK preloader / FETCH / edge traversal), edge association callbacks |
| `autoincrement.go` | Integer auto-increment keys (gorm.Model): sequence allocation (`insertWithSequence`), key-table registry, `id` condition mapping, record id → key on reads, condition coercion |
| `join_rewrite.go` | many2many join-table `JOIN` → `IN (subquery)`, key unwrapping in `IN (SELECT ...)` subqueries |
| `join_emulate.go` / `join_decode.go` | `Joins()` / `InnerJoins()` emulation (association subqueries, raw `JOIN … ON` folding) and decoding of the joined rows |
| `record_key.go` | Primary key → record id mapping (`table:key`) |
| `exists_rewrite.go` / `assoc_rewrite.go` | `EXISTS` → `IN (SELECT VALUE …)` / `$parent`; composite-key and multi-link join rewrites, string-key subqueries, `SELECT *` reload / empty-result resets |
| `subquery_rewrite.go` | Scalar subqueries in value position (`x > (SELECT AVG(a) …)`, `SET c = (SELECT …)`) → `(SELECT expr AS __scalar … GROUP ALL \| LIMIT 1)[0].__scalar`, correlated refs → `$parent` |
| `tx_retry.go` | Retry of retryable write conflicts (default transaction, single statements) |
| `migrator.go` | `AutoMigrate`, `defineFields` (incl. VALUE/FLEXIBLE/PERMISSIONS), `defineIndexes` (CONCURRENTLY; HNSW vector; MTREE returns an error), GORM Migrator methods (`DropTable`, `GetTables`, `ColumnTypes`, columns, indexes) |
| `migrator_info.go` / `datatype.go` | DEFAULT tag → SurrealQL, parsing `INFO FOR TABLE` definitions; SQL type names → SurrealDB types |
| `define.go` | `DefineParam`/`Function`/`Sequence`/`User` + generic `Define`/`Remove` |
| `alter.go` | `AlterTable`, `AlterField`, `DropField`, `RenameField` (recreate+copy), `RenameTable` (redefine+copy), changefeed |
| `analyzer.go` | `DefineAnalyzer`, pre-built analyzer helpers |
| `event.go` | `DefineEvent`, `RemoveEvent`, convenience helpers |
| `live.go` | `Live`, `LiveQuery`, `LiveNotification`, `LiveAction`, `LiveOptions` |
| `types/types.go` | Geometry, Duration, Bytes, Regex, DateTime, Decimal, UUID, RecordID |
| `types/file.go` | `File` (v3 file pointer, CBOR tag 55) |
| `types/sdk.go` | `ToSDKValue()` mapping custom types → SDK CBOR types |
| `types/link.go` | `Link[T]` with `GormDataType()` inferring `record<T>` |
| `types/slice-link.go` | `SliceLink[T]` with array inference |
| `models/base.go` | `BaseModel` (ID, timestamps, soft delete), `EdgeBaseModel[T,U]`, `NewEdgeBaseModel[T,U]()` |
| `models/schemas.go` | `SchemaFull` interface (opt-in to SCHEMAFULL) |
| `models/relation.go` | `Edge[T,U]`, `EdgeRelation`, `NewEdge[T,U]` constructor |
| `clauses/` | SurrealDB-specific GORM clauses: `Fetch` (FETCH) and `GraphSelect` (graph traversal in the SELECT list) |
| `test/` | Integration test suite (needs a server) |
| `doc.go`, `*/doc.go` | Package docs shown on pkg.go.dev |
| `example_test.go`, `types/example_test.go` | Runnable `Example*` functions (root ones compile only — they need a server; `types` ones run with `// Output:`) |
| `llms.txt` | Usage guide for AI assistants (llmstxt.org format) |
| `docs/reference/` | Copied SurrealDB docs (SurrealQL, Go SDK, data models). Has its own `go.mod`, so it is excluded from the published module zip; read it for SurrealQL syntax questions |

### Keeping docs in sync

A change to an exported symbol must update, in the same commit: its doc
comment, `README.md` snippets, `llms.txt`, the examples, this file, and the
`CHANGELOG.md` entry. `go vet ./...` compiles the examples, so a rename that
misses one fails the build.

---

## Dependencies

```
gorm.io/gorm v1.31.2
github.com/surrealdb/surrealdb.go/v2 v2.0.1
github.com/shopspring/decimal v1.4.0
github.com/gofrs/uuid v4.x
```

## SurrealDB Version

CI (`.github/workflows/ci.yml`) runs the driver suite and the GORM conformance
suite against the floating tags `v3.3`, `v4.0`, `v4.1` (blocking, Go 1.25.5 and
stable) and `nightly` (non-blocking). Last verified: 3.3.5, 4.0.2, 4.1.4 and
4.2.0-nightly. Notes for 4.x:

- Datetimes must go as CBOR tag 12; tag 0 (text), 9 (UUID text) and 13
  (duration text) are refused. `ToSDKValue` is recursive so nested values in
  maps/slices are converted too.
- `time.Duration` is sent as int64 nanoseconds (the migrator types it `int`);
  use `types.Duration` for a native `duration` field.
- A zero `types.Duration` / `types.Decimal` is written as `0s` / `0dec` like a
  zero int (`skipZeroCreateValue`); nil pointers and `default:` fields stay unset.
- Without `ORDER BY`, rows come back in no particular order: `Find`/`Take`
  with `Limit` return an arbitrary subset. `First`/`Last` add `ORDER BY id`.
  Tests that index into a result slice must use `Order(...)`.
- One index kind per `DEFINE INDEX` (`UNIQUE` + `FULLTEXT` is a parse error);
  the migrator already emits one statement per index.
- `DEFINE BUCKET` requires `BACKEND`; `DefineBucket(name, "")` only works on v3.

---

## Batch Insert (Bulk Create)

```go
users := []User{{Name: "Alice"}, {Name: "Bob"}, {Name: "Charlie"}}
err := surrealdb.CreateMany(db, &users)
```

- Generates a single `INSERT INTO table [{...}, {...}, {...}]`
- All values are passed through `ToSDKValue()` before serialisation
- Falls back to individual inserts if the slice is empty or not a slice

---

## What NOT to Do

- **Do NOT route writes directly through `dialector.Conn` in callbacks**: use
  `execTxQuery(db, dialector, ...)` (or check `txFromStatement(db)`) so the
  statement participates in an open `db.Transaction(...)`. Bypassing this breaks
  atomicity and read-your-own-writes. Interactive transactions (SurrealDB v3+)
  and the raw `surrealdb.Transaction(...)` builder are both supported.
- **Do NOT pass raw `time.Time` / `time.Duration` to the SDK**: Always use
  `ToSDKValue`.
- **Do NOT hardcode `READONLY` on `created_at` / `id`**: Use `gorm:"readonly"` tag.
- **Do NOT use `models.Schemaless`, `models.Schemafull`, `models.EdgeSchemaless`, or `models.EdgeSchemafull`**: These structs have been removed. Use `models.BaseModel` for nodes, implement `models.SchemaFull` for `SCHEMAFULL`, and embed `models.Edge[T,U]` or `models.EdgeBaseModel[T,U]` (never together with `BaseModel`) for edges.
- **Do NOT use `TABLE` keyword after `ON` in `ALTER FIELD`**: Correct syntax is
  `ALTER FIELD IF EXISTS name ON table ...`, NOT `ON TABLE table`.
- **Do NOT create events that UPDATE the same table without a `WHEN` guard**:
  This causes infinite recursion and "excessive computation depth" errors.
- **Do NOT match SurrealDB error message text**: use `errors.Is` with the
  sentinels (see "Errors" below). When adding a new SDK call, wrap its error with
  `wrapError(op, query, err)` (or `&Error{...}`) so the sentinels match.

---

## Raw SurrealQL with typed results (`query.go`)

`surrealdb.Query(db, sql, vars) (QueryResults, error)` sends the text as is
(no SQL → SurrealQL rewrites, no PrepareStmt cache) on the open transaction of
`db` if any (`queryTx` also unwraps `gorm.PreparedStmtTX/DB`), else on
`Dialector.Conn`, with `db.Statement.Context`. It asks the SDK for
`QueryResult[cbor.RawMessage]` and decodes each statement itself
(`decodeQueryValue`): the SDK's cbor.2 decoder (`surrealcbor.NewV2()`, which
also reads plain CBOR), except that NONE (tag 6) becomes `models.None` (the SDK
turns it into nil) and plain ints become `int64` (a cbor.2 u64 stays
`uint64`). The raw bytes are kept for `ResultAs[T]` / `QueryAs[T]`. Returned
error = the call failed (`res` nil); statement failures go to
`StatementResult.Err` as `*Error{Op: "query", Status: "ERR", Detail: msg, Err: *sdk.QueryError}`.
Tests: `query_internal_test.go` (unit), `test/query_api_test.go` (integration).
The protocol adapter's `query` op is a direct mapping of it.

## Errors

Every query failure is a `*surrealdb.Error` (`errors.go`). `(*Error).Is`
classifies it on demand via `classifyError`: structured SDK kinds first
(`*sdk.ServerError` — RPC-level errors such as parse errors and commit
conflicts), then the statement message text (statement errors carry only a
message). The messages are identical on SurrealDB 3.3, 4.0 and 4.1 (4.1+ also
sends unique-index violations with kind `AlreadyExists`, which is checked
against the message so it still maps to `ErrUniqueViolation`):

| Sentinel | Message / kind |
|----------|----------------|
| `ErrUniqueViolation` | ``Database index `i` already contains ...`` |
| `ErrRecordExists` | ``Database record `t:1` already exists``; kind `AlreadyExists` |
| `ErrSchemaViolation` | ``Couldn't coerce value for field``, `but field must conform to`, `but field is readonly`, `but no such field exists for table` |
| `ErrParse` | `Parse error: ...` (kind `Validation`, no details) |
| `ErrPermission` | `IAM error: Not enough permissions to perform this action`; kind `NotAllowed` |
| `ErrTransactionConflict` | kind `Query` + detail `TransactionConflict` (raised by `Commit`); `Transaction conflict` |
| `ErrThrown` | kind `Thrown`; `An error occurred: ...` (also wrapped as `Error while processing event e: ...`) |
| `ErrQueryTimeout` | kind `Query` + detail `TimedOut`; `... because it exceeded the timeout` |
| `ErrTableNotFound` | kind `NotFound` + detail `Table`; `The table 'x' does not exist` |
| `ErrForeignKeyViolation` | `foreign key constraint <name> violated: ` (THROWn by the migrator's foreign key events); also matches `gorm.ErrForeignKeyViolated` |
| `ErrNotExecuted` | detail `NotExecuted`; `The query was not executed due to a failed/cancelled transaction` (statements a failed BEGIN/COMMIT block abandoned; only `Query` shows them) |

The last four (`classifyLate`) are tried only when none of the first six
match, so adding them changed no existing classification. Statement errors
carry only a message: surrealdb.go v2.0.1's `QueryError` drops the `kind` and
`details` the server sends with each failed statement (v3.3+). Not found stays
`gorm.ErrRecordNotFound` (only `First`/`Take`/`Last`). Table `PERMISSIONS` and
VIEWER `CREATE` fail silently (empty result), not with an error. Tests:
`errors_test.go` (unit), `test/errors_test.go` (integration).

---

Last updated: 2026-12-22
