# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [2.0.0] - Unreleased

### Breaking

- **Module path is now `github.com/dailaim/surrealdb-gorm/v2`.** Update imports:
  `go get github.com/dailaim/surrealdb-gorm/v2@v2.0.0` and replace
  `github.com/dailaim/surrealdb-gorm` with `github.com/dailaim/surrealdb-gorm/v2`
  (subpackages too: `/v2/models`, `/v2/types`, ...).
- **Supported SurrealDB servers are now v3.3+ and v4.x.** v3.1/v3.2 and v2.x are
  no longer supported (the range of `surrealdb.go/v2`).
- `class:MTREE` indexes now fail in `AutoMigrate` (removed in SurrealDB v3).
- `class:FULLTEXT` indexes are created as `FULLTEXT ANALYZER <name> BM25`.
- Internal GORM plumbing is no longer exported: `CreateCallback`,
  `DeleteCallback`, `QueryCallback`, `RawCallback`, `RowCallback`,
  `UpdateCallback`, `RegisterCallbacks` (called automatically by `gorm.Open`),
  `SurrealTx` (the transaction `ConnPool`; use `db.Transaction` / `Transaction`)
  and `DriverResult` (returned only as `sql.Result`).
- **`Relate` takes `*gorm.DB` and typed record ids.** Was
  `Relate(ctx, d *Dialector, in, relation, out string, data ...map[string]interface{})`;
  now `Relate(db *gorm.DB, from *types.RecordID, edge string, to *types.RecordID, data map[string]any)`
  (`data` may be nil). The context comes from `db.WithContext(ctx)`, and called with
  the tx inside `db.Transaction(...)` the edge is created in that transaction.

- **Live queries have one API: `surrealdb.Live(db, table, surrealdb.LiveOptions{Diff: ...})`**
  returning a `*LiveQuery` with `ID()`, `Notifications()` and `Close()`.
  Removed `LiveSelect`, `LiveNotifications`, `KillLiveQuery`,
  `CloseLiveNotifications`, `NewLiveQuery` and the old `LiveQuery` fields and
  `Kill` method. Notifications are now `surrealdb.LiveNotification`
  (`Action` of type `LiveAction`: `LiveCreate`/`LiveUpdate`/`LiveDelete`/`LiveKilled`,
  `Result map[string]any`, `Patch` in diff mode, `Decode(&v)`), so the SDK's
  `connection` package is no longer needed. `Close` is idempotent and kills the
  query on the server; cancelling the context from `db.WithContext(ctx)` does
  the same.
- `types.RecordID.String()` (and its JSON form) now escapes like SurrealDB:
  `user:⟨john-doe⟩`, `article:⟨10⟩` (string id) vs `article:10` (int id).
  `types.ParseRecordID` follows the same SurrealQL rules: `user:42` gives an
  `int64` id, `⟨...⟩`/backtick-escaped ids are unescaped, and unescaped ids
  that SurrealDB could not parse (`user:john-doe`) are rejected.
- Removed the `(*types.RecordID).StringToRecordID` method; use
  `types.ParseRecordID` (or `types.NewRecordID`).
- Geometry constructors renamed to match their types (GeoJSON names):
  `NewPoint` → `NewGeometryPoint`, `NewLineString` → `NewGeometryLineString`,
  `NewPolygon` → `NewGeometryPolygon`, `NewMultiPoint` → `NewGeometryMultiPoint`,
  `NewMultiLineString` → `NewGeometryMultiLineString`,
  `NewMultiPolygon` → `NewGeometryMultiPolygon`; type `GeometryLine` →
  `GeometryLineString`.
- Removed `types.MustFloat64`, `types.MustInt64`, `types.MustUint64`,
  `types.SafeIntFromFloat64` and `types.IsSurrealNumber`; `types.SurrealMapToStruct`
  is now internal. `types.ToInt64` / `ToFloat64` / `ToUint64` remain.
- `ListFiles(db, bucket, opts)` takes `*surrealdb.ListFilesOptions{Prefix, Start, Limit}`
  instead of `map[string]interface{}`.
- Errors from `Create`/`CreateInBatches`, `CreateMany`, `Delete`, transaction
  `Commit` and `surrealdb.Transaction` are now `*surrealdb.Error` (were the raw
  SDK error or a `fmt` wrap), so their text is prefixed `surrealdb <op>: `.
- **`types.UUID` is written as a native SurrealDB `uuid` (CBOR tag 37) and its
  `GormDataType` is `uuid`** (was a plain string, despite the docs). Existing
  `string` fields holding UUID text need `ALTER FIELD ... TYPE uuid` (or keep a
  `string` Go field). An empty `UUID` is NULL; malformed text fails the query.
- **`ToSDKValue` refuses values SurrealDB cannot hold** instead of sending
  them: a negative `types.Duration`, a datetime outside years -262143..262142, a
  `types.Decimal` beyond SurrealDB's 96-bit decimal (more than 28 fractional
  digits or a mantissa past 2^96-1, which the server rounds silently), a
  malformed `types.UUID`, a geometry with a position that is not `[x, y]` or a
  polygon without rings, a record id key that is not a key type (NONE, bool,
  float, decimal, an integer past int64), and a map with non-string keys. The
  query then fails with a `surrealdb: ...` encoding error.
- `types.Decimal.Value()` returns `"0"` for zero (was NULL).
- `types.DateTime`'s JSON and `Value()` text is the UTC instant with up to
  nanosecond precision (`2024-02-29T12:34:56.123456789Z`; whole milliseconds
  still print as `.000Z`). It was cut to milliseconds and printed a non-UTC
  time's wall clock with a `Z`.
- **`Migrator.RenameTableTo(old, new string)` removed:** use GORM's
  `Migrator.RenameTable(old, new)` (table names or models). The old method
  sent `ALTER TABLE ... RENAME TO`, which SurrealDB rejects.
- **`Migrator.GetIndexes` returns `*migrator.Index`** (like GORM's SQL
  dialects) and `Option()` no longer repeats `UNIQUE` (use `Unique()`).
- **`ColumnTypes` `Unique()` means a unique constraint** (the
  `uni_<table>_<column>` index of a `unique` tag), not any single-column
  unique index, as in GORM's SQL dialects. A field tagged both `unique` and
  `uniqueIndex` now gets both indexes, and AutoMigrate drops the
  `uni_` index of a field that is no longer `unique`.
- **String `size:` / `type:varchar(n)` limits are enforced:** the field gets
  `ASSERT string::len($value ?? '') <= n`, so a longer string fails with
  `ErrSchemaViolation` (like `VARCHAR(n)`), and `ColumnTypes` reports `n` as
  the `Length()`. Existing records are not re-checked.
- A zero `types.Duration` / `types.Decimal` field is now stored as `0s` /
  `0dec` on every create, batch (`CreateMany`), upsert and `Save` path, like a
  zero int (it was left unset, NONE). A nil `*types.Duration` / `*types.Decimal`
  still stays unset, a non-nil pointer to zero stores zero, and a field with a
  `default:` tag still gets its default. Queries that found such rows with
  `IS NONE` no longer match newly written zero values; use `= 0s` / `= 0dec`.
  Old NONE rows still read back as zero.
- **GORM semantics that change existing behavior** (each is also listed under
  Added/Fixed; see the README section "Upgrading from v1"):
  - `Update`/`Updates`/`UpdateColumn(s)`/`Delete` with no conditions and no
    primary key return `gorm.ErrMissingWhereClause` (they used to touch every
    row); `AllowGlobalUpdate` lifts it.
  - The `unique` tag creates a UNIQUE index (it was ignored), and `AutoMigrate`
    defines foreign keys for relations (`ErrForeignKeyViolation` on a missing
    parent; opt out with `DisableForeignKeyConstraintWhenMigrating`) and
    migrates related models (`IgnoreRelationshipsWhenMigrating` opts out).
  - The driver no longer forces `SkipDefaultTransaction`: GORM's default
    transaction wraps writes of models with relationships or hooks.
  - Reading into `map[string]any` without a model returns native values
    (`time.Time`, `int64`, `models.RecordID`) instead of JSON-decoded strings and
    `float64`; `SELECT *` into a struct clears fields the record lacks.
  - `LIKE` is case-sensitive (standard SQL); use `ILIKE` for case-insensitive.
  - Models with a non-`RecordID` primary key (string, int, composite) are stored
    at `table:<key>` and `gorm.Model` ids come from a sequence; records written
    by v1 for such models have random ids and are not found by key-based
    `Save`/`Update`/`Delete`/`First(&v, id)` — re-insert that data.
  - Each statement is logged once, as the SurrealQL sent with its values (the
    driver used to log its own line besides GORM's).

### Added

- **`surrealdb.Query(db, sql, vars)`** runs raw SurrealQL and returns one
  `StatementResult` per statement (`Status`, `Time`, `Result`, `Err`), with
  SurrealDB's types kept: arrays stay arrays, record ids are `models.RecordID`
  with typed keys, NONE (`models.None`) is distinct from NULL (`nil`), ints are
  `int64`. A failed statement has its own `Err` (classified by the sentinels);
  only a failure of the whole call (connection, parse error, finished
  transaction) is returned as the error. `QueryResults.Err()` joins the
  statement errors; `ResultAs[T]` and `QueryAs[T]` decode into Go types. It
  respects `db.WithContext` and runs inside `db.Transaction`. Use it for
  multi-statement / typed results; `db.Raw` stays the way to scan into structs.
- Sentinel `ErrNotExecuted`: a statement abandoned because an earlier statement
  of its `BEGIN ... COMMIT` block failed (or the block was cancelled).
- GORM generics `Preload(..., func(q gorm.PreloadBuilder) error {
  q.LimitPerRecord(n) })` works: GORM's `ROW_NUMBER() OVER (PARTITION BY fk
  ORDER BY …)` subquery is emulated server-side with a SurrealQL block that
  reads the related rows once (ordered) and keeps the first `n` per parent
  (`array::filter` + `array::slice`), keeping the requested order.
- **SQL dialect translation** (token-based, quote- and bracket-aware): table
  aliases (`Table("users AS u")`, `FROM users u`, `UPDATE users u`; `u.col` →
  `col`, a correlated `u.col` in a subquery → `$parent.col`), `FROM (subquery)
  [AS] t` and `Table("(?) as u", sub)`, `CASE [x] WHEN … THEN … ELSE … END` →
  `IF … END`, `COALESCE`/`IFNULL`/`NVL` → `??`, and schema-qualified tables
  (`Table("gorm.user")`, `TableName() "gorm.user"`: `QuoteTo` now quotes dotted
  names as paths, `` `gorm`.`user` ``; the schema must be the DSN's database).
  A raw `INSERT INTO t (cols) VALUES …` into a `gorm.Model`-style table takes
  its ids from the table's sequence. Constructs that cannot be translated (a
  FROM list of several aliased sources, i.e. an SQL cross join; another
  database's table) fail with the new `ErrUnsupportedSQL`.
- Sentinel errors `ErrThrown` (a SurrealQL `THROW`, also from a function or a
  `DEFINE EVENT`), `ErrQueryTimeout` (a statement past its `TIMEOUT`) and
  `ErrTableNotFound` (a read from a table that was never defined, which
  SurrealDB 3+ refuses), matched with `errors.Is`. They are only tried after
  the existing six, so no error changes class.
- **Savepoints / nested transactions:** the `Dialector` implements GORM's
  `SavePoint`/`RollbackTo`, so nested `tx.Transaction(...)` and
  `tx.SavePoint`/`tx.RollbackTo` work (they failed with "unsupported driver").
  SurrealDB has no savepoints: each savepoint snapshots every table inside the
  interactive transaction and `RollbackTo` writes the difference back in it
  (deletes later records, restores changed/deleted ones and graph edges,
  repeating until the state matches). A restore that fails cancels the whole
  transaction, so its `Commit` fails instead of committing rolled-back writes.
  New `Dialector.SavePointMaxRecords` (default `DefaultSavePointMaxRecords` =
  10000; negative disables), `ErrSavePointTooLarge`, `ErrSavePointsDisabled`.
  Schema changes are not rolled back.
- **`PrepareStmt` uses GORM's statement cache:** in PrepareStmt mode the
  SurrealQL the callbacks build runs through `*gorm.PreparedStmtDB` /
  `*gorm.PreparedStmtTX` (a prepared statement is the cached text, run with its
  parameters), so the cache fills and `PrepareStmtMaxSize`/`PrepareStmtTTL`/
  `Close` apply. The transaction's `StmtContext` now binds a cached statement to
  the transaction like `*sql.Tx.StmtContext` (it returned it unbound).
- **Foreign key constraints:** AutoMigrate (unless
  `DisableForeignKeyConstraintWhenMigrating` / `IgnoreRelationshipsWhenMigrating`)
  and `Create/Drop/HasConstraint` emulate GORM's relationship constraints with
  events named like GORM's (`fk_<table>_<relation>`): a row whose foreign key
  refers to a missing row is refused with the new `ErrForeignKeyViolation`
  (also matches `gorm.ErrForeignKeyViolated`), and `constraint:OnDelete:` /
  `OnUpdate:` `CASCADE`, `SET NULL`, `SET DEFAULT`, `RESTRICT`, `NO ACTION`
  run on the referenced table. Without an action tag, deleting a referenced
  row is allowed. Record-link keys use `REFERENCE ON DELETE` for the action.
  `DropTable` also removes the constraints that refer to the dropped table
  (like `DROP TABLE ... CASCADE`). GORM `check:` constraints are not supported.
- **`Migrator.RenameTable`:** redefines the table, its fields, indexes and
  events under the new name, copies the records keeping their ids and removes
  the old table, in one transaction; the id sequence and foreign keys follow.
- **`Migrator.CreateView` / `DropView`:** `DEFINE TABLE name AS SELECT ...`
  table views over one table (filled from existing records and kept up to
  date; `Replace` overwrites). JOIN queries and `CheckOption` are refused.
- **JOIN emulation:** `Joins("Company")`, `InnerJoins(...)`, nested
  `Joins("Manager.Company")`, `Joins("Pet", db.Where(...).Select(...))` and the
  generics `Joins(clause.LeftJoin.Association(...))` load belongs-to / has-one
  rows in the same query (a correlated subquery per association, soft deletes
  honoured); raw `[LEFT|INNER] JOIN t [AS a] ON ...` strings (with `?` / `@name`
  args, several per call) combine rows as SQL does, so WHERE / Select / Order /
  Count / Scan / Rows over joined columns work, including `t1.*, t2.*` with
  repeated column names. RIGHT/FULL/CROSS joins, `USING` and unknown tables in
  `ON` return an error instead of different rows. `ToSQL`/DryRun show GORM's
  JOIN SQL. Previously joins were silently dropped.

- **CBOR conformance vectors:** the `types` package is checked against
  SurrealDB's cross-SDK vectors (surrealdb-protocol v0.15.0, the release the
  official Go SDK pins; vendored, Apache-2.0, under
  `internal/cborvectors/testdata`): every value with a driver type is written
  through `ToSDKValue` and must match the server's bytes, decoded and read back
  through the executor's JSON path, `Scan`, database/sql rows and `Pluck`, and
  every `reject` vector must be impossible to write. `TestProtocolVectorsLive`
  round-trips the same values through GORM on a live server.
- `types.ParseRecordID` parses array, object and uuid ids (`t:[1, 'a']`,
  `t:{ a: 1 }`, `t:u'…'`) with SurrealQL string escapes, so everything
  `RecordID.String()` prints parses back.

- `MigratorOf(db)` returns the driver's `Migrator` with all SurrealDB helpers
  (DefineEvent, AlterField, DefineBucket, analyzers, ...), replacing
  `surrealdb.Migrator{Migrator: db.Migrator().(surrealdb.Migrator).Migrator}`.
- `DialectorOf(db)` returns the `*Dialector` behind a `*gorm.DB`, replacing
  `db.Dialector.(*surrealdb.Dialector)`. Both panic with a clear message if `db`
  was not opened with this driver.
- `types.NewRecordID(table, id)` builds a `*types.RecordID` from any id value
  (string ids need no escaping) and `types.MustRecordID("user:⟨john-doe⟩")`
  parses or panics, for constants and tests.
- **Sentinel errors for `errors.Is`:** `ErrUniqueViolation`, `ErrRecordExists`,
  `ErrSchemaViolation`, `ErrParse`, `ErrPermission`, `ErrTransactionConflict`.
  `*surrealdb.Error` implements `Is`, classifying the server error by its
  structured kind or by the messages SurrealDB v3.3/v4.0/v4.1 return, so callers no
  longer match on message text. Not found stays `gorm.ErrRecordNotFound`.
- `types.ResolveValuer(v)` returns a `driver.Valuer`'s value (leaving the
  driver's and the SDK's own types alone); `ToSDKValue` uses it.
- Docs: package overviews for pkg.go.dev (`doc.go` in every package), runnable
  `Example*` functions, an `llms.txt` guide for AI assistants, and README
  "Quick start" / "Upgrading from v1" sections.
- **`gorm.Model` works as-is: integer auto-increment primary keys.** A model
  whose primary key is an integer `ID` (`gorm.Model`'s `ID uint`, or any
  `ID uint|int|int64` with GORM's auto-increment) is stored at the record id
  `table:N` (`users:1`), next to `models.BaseModel` models, which are unchanged.
  - Create with a zero ID allocates N from a SurrealDB sequence per table,
    `<table>_id_seq` (`DEFINE SEQUENCE`, defined by `AutoMigrate` and
    idempotently by the create), in the same query as the INSERT: one round
    trip for Create, slices, `CreateInBatches`, `CreateMany`, OnConflict
    upserts and map creates, inside `db.Transaction` too. The id is written back
    (`u.ID`, `map["id"]`). Explicit ids are kept and the sequence skips ids
    already taken, so they never collide later. Sequence values are not reused
    after a failed or rolled-back create (gaps). `DropTable` removes the sequence.
  - Reads return the integer (`Find`/`First`/`Scan`/`Pluck("id")`/`Rows()`/raw
    SQL, FETCHed records). `id` conditions with plain values — `First(&u, 5)`,
    `Find(&us, []int{1, 2})`, `Where("id = ?" / "id IN ?" / "id > ?")`,
    `Where(&User{...})`, map conditions, `Delete(&User{}, 5)`, `Model(&u).Update`
    — are matched to record ids (direct record access where possible);
    `Order("id")` is numeric and `max/min/sum/avg(id)` aggregate the integer.
  - Foreign keys stay plain integers. **GORM associations work**: belongs-to,
    has-one, has-many, polymorphic and many2many (join tables) are saved on
    Create/Save/Update (`gorm:save_*_associations`, `Select(...).Delete`), and
    `Preload` runs GORM's foreign-key preloader for every GORM relationship (for
    integer and RecordID keys; record links keep `FETCH`, edge many2many the
    graph traversal). `Association(...)` Find/Count/Append/Replace/Delete/Clear
    work for join tables (their `JOIN` becomes an `IN (SELECT …)` subquery).
  - GORM's default transaction now wraps a create/update/delete of a model with
    relationships (so a failing association rolls the record back); other
    statements still run without one. `SkipDefaultTransaction` turns it off.
    (The driver used to force `SkipDefaultTransaction`; `CreateInBatches` now
    also runs in a transaction unless it is set.)
- `conformance/protocol/`: a driver adapter for SurrealDB's official cross-SDK
  conformance scenarios (surrealdb-protocol v0.15.0), with `run.sh` and the
  expected result of every scenario on v3.3.2 and v4.0.2 (not part of the
  published module).

### Changed

- `gorm.io/gorm` updated from v1.31.1 to v1.31.2.
- The copied SurrealDB reference docs (`doc-surrealql/`, `doc-sdk-golang/`,
  `data-models/`, ...) moved to `docs/reference/`, a nested module, so they are
  no longer in the module zip that `go get` downloads (~2.3 MB less).
- **SurrealDB 4.x support: moved to `surrealdb.go/v2` (v2.0.1).** SDK v1 sends
  some values in encodings that SurrealDB 4.0 refuses (datetime as text, CBOR
  tag 0). Supported servers are now **v3.3+ and v4.x**; v3.1/v3.2 and v2.x are
  no longer supported.
- `time.Duration` is still sent as int64 nanoseconds (SDK v2 would send a
  `duration`), so `int` fields created by the migrator keep working. Use
  `types.Duration` for a native `duration` field.
- `docker-compose.yml` is pinned to `v4.1.4` (was `nightly`) and takes
  `SURREALDB_VERSION`.
- CI is a matrix modelled on `surrealdb.go`'s: the driver suite and GORM's own
  test suite (`conformance/run.sh`) run against SurrealDB `v3.3`, `v4.0` and
  `v4.1` (latest patch of each; verified on 3.3.5, 4.0.2, 4.1.4) with Go 1.25.5
  and stable, plus `nightly` as a non-blocking job; file tests are enabled on
  4.x. A separate job runs gofmt, vet, and the unit tests with `-race`.
- `class:MTREE` indexes now fail in `AutoMigrate` with a clear message (MTREE
  was removed in SurrealDB v3; use `class:HNSW`).
- Docs: files are stable in SurrealDB 4 (no `--allow-experimental files`;
  `DEFINE BUCKET` needs a `BACKEND`), and rows have no implicit order without
  `ORDER BY`.

### Fixed

- **SQL joins written in raw SQL.** `db.Raw("SELECT * FROM users INNER JOIN
  users Manager ON users.manager_id = Manager.id WHERE users.id = ?", id).Scan(&dest)`
  (and `Find`, `Rows`, `Row`) used to reach SurrealDB as SQL and fail. A raw
  `SELECT <projection> FROM t [[AS] a] [LEFT [OUTER]|INNER] JOIN … ON …
  [WHERE …] [ORDER BY …] [LIMIT …] [OFFSET …]` now runs through the JOIN
  emulation of `Joins()`: self-joins and bare aliases, plain-key ids
  (`users:5` ↔ 5) in `ON` and `WHERE`, left joins without a match as NULL
  columns, and repeated column names (`u.*, p.*`) kept in order, so embedded
  and `embeddedPrefix` fields, maps and slices scan as with an SQL driver.
  RIGHT/FULL/CROSS/NATURAL joins, `USING`, GROUP BY/HAVING/DISTINCT/aggregates
  or UNION with joins, several FROM tables and joins outside a SELECT return
  `ErrUnsupportedSQL`.

- **Scalar subqueries used as a value compared with or stored an array of
  rows.** `Where("age >= (?)", db.Select("AVG(age)")…)`, the same inside
  `Having`, and `Update("name", db.Model(&Company{}).Select("name").Where("companies.id = users.company_id"))`
  now read the subquery's single value: a one-expression `(SELECT …)` in
  operand or `SET` position becomes `(SELECT expr AS __scalar … GROUP ALL |
  LIMIT 1)[0].__scalar`, with references to the enclosing table turned into
  `$parent.col` (plain integer/string keys compared through `record::id`).
  `IN (SELECT …)` membership is unchanged.

- Emulated foreign keys that refer to `id` alone of a table keyed by a
  composite primary key including `id` (`many2many:…;ForeignKey:id;References:id`
  on `blogs:[1, 'ZH']`) compared the whole array record key with the column
  and rejected every join row; they now compare the `id` part of the key
  (`record::id(id)[0]`), in the check event and in OnDelete/OnUpdate actions.
- `Where("id = ?", id).Last(&x)` failed with a parse error (`… DESC LIMIT 1`):
  the direct record access now drops the whole `ORDER BY id DESC`.
- `Table("users").Preload(...)` without a model no longer turns the preload
  into a `FETCH`; it fails with GORM's `ErrModelValueRequired`, as in GORM.
- **Every statement was logged twice** (once by the driver, once by GORM's
  processor), and the driver's line came before the preload statements it
  triggered. The driver now leaves the SurrealQL it sends in `Statement.SQL`
  and GORM logs it exactly once, in GORM's order, with values inlined by
  `Dialector.Explain` (also `Rows()`, `Raw`/`Exec`, transactions,
  `ErrRecordNotFound` and error lines). Creates log the equivalent SurrealQL
  (`CREATE t CONTENT {…}`, `INSERT INTO t […]`, the id-allocating script, `RELATE …`)
  instead of a bare ``CREATE `t` ``.
- **Raw conditions written with a column's Go spelling matched nothing**:
  `Where("Code = ?", …)` on a field stored as `code`. SQL databases treat
  unquoted identifiers case-insensitively, SurrealDB field names are
  case-sensitive. An unquoted identifier in a built query, update, delete or
  `Rows()` that equals, ignoring case, exactly one column of the statement's
  model is now written with that column's name (quoted text, `$params`, paths,
  function names and `Raw` SQL are left alone).
- **A hook error did not roll back a model without relationships**: GORM's
  default transaction was only opened for models with associations, so an
  `AfterSave`/`AfterCreate`/`AfterDelete` error left the write (and the hook's
  own writes) in place. It is now also opened for models with lifecycle hooks
  (unless `SkipHooks` or `SkipDefaultTransaction`).
- **A `DryRun` session's `Exec` ran the statement.** It now only builds it, as in
  GORM (`Statement.SQL`/`Vars` keep the text as given, nothing is sent).

- **GORM's generics association API (`Set(clause.Association{...})`) on
  many2many relationships failed with a parse error.** SQL `EXISTS (SELECT …)`
  subqueries are now translated: one correlated equality becomes a semi-join
  `outer.col IN (SELECT VALUE col FROM t WHERE …)` (with the usual key
  mapping), anything else a `$parent`-correlated `array::len((SELECT …)) > 0`.
  `NOT EXISTS` works too. A `NOT (…)` condition no longer swallows a trailing
  `RETURN` clause.

- **Composite primary keys that include `id`** (`ID` + `Locale`, record id
  `blogs:[1, 'ZH']`): the auto-increment `id` part is allocated from the
  table's sequence, `id` reads back as that part, `id` comparisons compare it
  (`record::id(id)[0]`), row-value `(a, b) IN ((…))` lists become array
  membership, and many2many association queries linking several key columns
  (`JOIN … ON j.tag_id = tags.id AND j.tag_locale = tags.locale`) are
  rewritten like single-key ones.

- **Association reads after an unlink or a soft delete returned stale data.**
  `SELECT *` into an existing struct now clears the fields the record does not
  have (SurrealDB leaves a cleared foreign key unset instead of NULL), and a
  `Find` with no rows empties a non-empty destination slice, as GORM does.

- **Polymorphic owners (`OwnerID string`) compared with owner keys from a
  subquery** (`owner_id IN (SELECT id FROM owners …)`, association unlink /
  clear) matched nothing: the subquery now selects the keys as strings.

- **A custom join model with soft delete (`SetupJoinTable`)**: its
  `deleted_at` filter was applied to the outer table instead of the join-table
  subquery.

- **Concurrent association writes failed with "Transaction conflict … can be
  retried".** The driver now retries, with bounded exponential backoff (6
  retries), the units of work it owns: GORM's default transaction around a
  create/update/delete that saves associations (re-run from the statement's
  state before the transaction) and single statements sent outside a
  transaction. Statements inside `db.Transaction` / `db.Begin` are never
  retried; a conflict there is still `ErrTransactionConflict`.

- **Query results are decoded by `gorm.Scan`, as rows from any SQL driver.**
  The executor no longer round-trips results through encoding/json into the
  destination: a `gorm.Rows` over the SDK values (`result_scan.go`) feeds
  `gorm.Scan`, and one conversion (`assignResult`) puts each value in its
  destination. Fixes: custom `sql.Scanner` fields (by value or pointer) read
  back empty or wrong; serializer fields; `Find`/`First` into a map (also
  non-pointer `Find(m)`), typed by the model's fields, or `int64`/`time.Time`
  without a model; single-column `Scan`/`Pluck` into an `sql.Scanner`; field
  read permissions (`->:false`); NONE fields of a `SELECT *` now reset the
  destination field like NULL; datetimes past year 9999 and uuid record keys
  in `types.RecordID` fields now read back exactly. A result that cannot be
  decoded is an error instead of a silently empty destination. Created
  records are written back through the same decoding (a Scanner field no
  longer receives its stored form).
- **A `driver.Valuer` returning an error now fails the statement** (it was
  silently written as NULL).
- **`Table(t).Create(map)` into an integer-keyed table gets an id from the
  table's sequence** (it got a random record id, which no model could read).
- **Raw `col IS NULL` conditions match NONE**, as backticked ones already did
  (`Where("roles IS NULL")`).
- **`ErrUniqueViolation` was reported as `ErrRecordExists` on SurrealDB 4.1.**
  4.1 sends unique-index violations with the structured kind `AlreadyExists`
  (4.0 and earlier sent an internal error); the message is now checked so they
  still match `ErrUniqueViolation`.

- **`Find` into a slice lost multi-word fields** (`OwnerID`, `CreatedAt`, ...):
  results were decoded by JSON field name only. Every field is now set through
  the destination's GORM schema (column names, embedded structs, serializers),
  for slices, structs and smaller "DTO" structs; `sql.Scanner` fields
  (`sql.NullInt64`, ...) and custom scanner types in `Pluck` get driver values.
  `Find(&v)` with `v` an `interface{}` holding `&T{}` or `[]T{}` decodes into it.
- Chained `Model(&u).UpdateColumn("a", 1).UpdateColumn("b", 2)` re-sent the
  first SET list; each call now sets its own columns.
- Soft delete writes `DeletedAt` into the deleted value (from `NowFunc`), as GORM does.
- Setting a nullable field to nil in Update/Save sent `NULL`, which `option<T>`
  fields reject; it now unsets the field (`NONE`).
- `Not("id = ?", x)` / conditions with `OR` were turned into direct record
  access on the `id` value and returned the wrong rows.
- An OnConflict upsert that updated an existing record overwrote the caller's
  values (e.g. `UpdatedAt`) with the stored ones; only zero fields are filled now.
- A map create with a plain primary key (`{"code": "en"}`) got a random record
  id instead of `table:⟨en⟩`.
- A `*types.RecordID` foreign key of a has-one/has-many child was typed
  `record<child_table>` by the migrator; it now references the owner's table.
- A string foreign key that GORM types after an integer key (polymorphic
  `OwnerID string`) is defined as `string`, written as a string and matched
  against integer owner ids; composite-key `(a, b) IN (...)` conditions are
  expanded to SurrealQL.
- `gorm.WithResult()` (generics API) now receives `RowsAffected`.
- A `u64` above `math.MaxInt64` read through `db.Raw(...).Rows()` / `Scan` (or
  a scanner in `Pluck`) wrapped around to a negative `int64` (SurrealDB 4's
  `18446744073709551615u64` read as `-1`); it is now passed as its decimal
  text, which scans into `uint64`, `string` and decimal fields.
- **Found by the CBOR conformance vectors** (each with a regression test in
  `types/protocol_fixes_test.go`):
  - a `types.RecordID` read through a query (JSON round trip) turned integer
    keys into floats: `person:1` came back as `person:1f`, another record;
  - `types.Duration` is written in SurrealDB's canonical form (`14([])` for
    zero, `14([s])` for whole seconds); a zero duration read back failed
    (`{"Duration":0}`), and long ones lost nanoseconds through a float64.
    SurrealQL duration text (`1d2h`, `1w`) now scans;
  - record id keys holding driver types are converted (a `types.UUID` key was
    sent as an object `{String: …}`, i.e. another record);
  - database/sql rows (`db.Raw(...).Rows()`, `ScanRows`) carry SDK values as
    JSON: `Duration`, `Decimal`, `UUID`, `Regex` and `File` now scan them, and
    `RecordID` scans array, object and uuid ids;
  - `GeometryCollection` read through a query kept its lines as raw JSON;
  - `DeletedAt.Scan` failed on the SDK's datetime and NONE values, and
    `Regex.Scan` on cbor.2's regex (`models.Regex`).
- **`AutoMigrate` stalled for 30 s per index on SurrealDB 4.0.** A blocking
  `DEFINE INDEX` on 4.0 waits for every transaction still open on the server
  (any session, even read-only), so one long or abandoned transaction made each
  index definition hit the query timeout (`context deadline exceeded`). Indexes
  are now defined `CONCURRENTLY`; on tables that hold records the migrator
  waits up to 2 s for the build and reports a failed build (e.g. a `UNIQUE`
  index over duplicates, whose definition is then removed). Existing indexes
  are no longer re-sent on every `AutoMigrate`.
- **GORM Migrator methods fell back to SQL that SurrealDB rejects.** Now native:
  `DropTable` (`REMOVE TABLE IF EXISTS`), `GetTables`, `ColumnTypes` (from
  `INFO FOR TABLE`: id as primary key, type, nullable, default, comment,
  unique), `AddColumn`/`AlterColumn`/`MigrateColumn` (`DEFINE FIELD`),
  `DropColumn` (`REMOVE FIELD`), `CreateIndex`, `DropIndex` (`REMOVE INDEX`),
  `RenameIndex` (redefine + remove) and `GetIndexes`.
- `AutoMigrate`/`CreateTable` ignored a `db.Table("name")` override when
  defining the table, fields and indexes; `AutoMigrate` now also migrates
  related models like GORM does (unless `IgnoreRelationshipsWhenMigrating`;
  `-:migration` relations are skipped) and never tightens an existing optional
  field to NOT NULL.
- The `unique` tag was ignored; it now creates a `UNIQUE` index named like
  GORM's constraint (`uni_<table>_<column>`).
- **SQL type tags produced invalid `DEFINE FIELD`.** `type:varchar(50)`,
  `char(n)`, `text`, `bigint`, `double precision`, `decimal(10,2)`,
  `boolean`, `timestamp`, `bytea`, ... now map to `string`/`int`/`float`/
  `decimal`/`bool`/`datetime`/`bytes`; unknown names fall back to the Go type.
  SurrealDB types (`record<user>`, `option<int>`, ...) are used as is.
- **`default:` tags became invalid DEFAULT clauses** (`DEFAULT '18'` on an
  `int`, `DEFAULT 'NULL'`). Numbers are now unquoted, strings quoted once,
  booleans `true`/`false`, `CURRENT_TIMESTAMP`/`now()` become `time::now()`,
  `gen_random_uuid()` becomes `rand::uuid::v4()`, and `default:null` adds no
  DEFAULT. The `comment:` tag now becomes the field's `COMMENT`.
- **`db.DB()` returned `gorm.ErrInvalidDB`.** It now returns the driver's
  `*sql.DB`: `Ping` checks the server, `Close` closes the SurrealDB connection,
  and `Stats`/`SetMaxOpenConns`/... work (pool settings only bound the
  database/sql layer; all statements share one WebSocket connection).
- **`PrepareStmt: true` (config or session) failed** (`invalid db` / `invalid
  transaction`). It is accepted and behaves like normal mode: SurrealDB has no
  prepared statements, and operations inside a transaction run on it.
- **Transactions now behave like `*sql.Tx`:** `Rollback` after `Commit` (and
  `Commit` after `Rollback`) returns an error wrapping `sql.ErrTxDone` instead
  of `nil`, and a transaction whose context ends (e.g.
  `gorm.Config.DefaultTransactionTimeout`) is rolled back and fails on use.
- **Interactive transactions could stay open on the server.** A transaction
  dropped without `Commit`/`Rollback` (e.g. `tx := db.Begin()` followed by an
  early return), or whose context timed out, stayed open until the connection
  closed; on SurrealDB v4 every later `DEFINE INDEX` then waited ~30 s. Such
  transactions are now cancelled when their context ends, when they are
  garbage collected, and by `db.DB().Close()`.
- **`Update`/`Delete` without conditions updated or deleted the whole table.**
  `Update`/`Updates`/`UpdateColumn(s)`/`Save`/`Delete` (soft and hard) now fail
  with `gorm.ErrMissingWhereClause`, as in GORM, and send nothing, unless they
  have a condition, the value (or model) has a primary key value, or
  `Session{AllowGlobalUpdate: true}` is used.
- **`DryRun` Create built no SQL, and `db.ToSQL`/`Dialector.Explain` left
  `$pN` placeholders.** DryRun Create now fills `Statement.SQL`/`Vars`
  (`INSERT INTO ... VALUES ...`), and `Explain` renders the values as SurrealQL
  literals (`'it\'s'`, `d'2024-01-02T03:04:05Z'`, `users:alice`, `NULL`, ...),
  which also makes `db.Debug()` logs show the values.
- **Raw reads inside `db.Transaction(...)` failed.** `tx.Raw(...).Scan(&dest)`,
  `.Rows()`, `.Row()` and `tx.Model(...).Rows()` returned
  `raw QueryContext rows not supported` (or a nil `*sql.Row`). They now run on
  the open transaction, so they see its uncommitted writes. Also,
  `db.Model(...).Rows()` sent an empty query and returned no rows (it now builds
  the SELECT and skips soft-deleted records), and raw rows now hand datetimes
  over as `time.Time` and record ids as `table:id` text, so `SELECT *` scans
  into models with `ScanRows`.
- **`class:FULLTEXT` indexes failed to migrate.** The migrator emitted
  `SEARCH ANALYZER`, SurrealDB v2 syntax that is a parse error on v3 and v4.
  It now emits `FULLTEXT ANALYZER <name> BM25`.

- **Values nested in maps and slices skipped type conversion.** `ToSDKValue` is
  now recursive, so `Exec("... MERGE ?", map[string]any{"at": time.Now()})`,
  the data map of `Relate`, and slices such as `[]time.Time` bound to `IN` are
  converted. On SurrealDB 4.0 these failed with
  `CBOR tag 0 (a datetime as text) is not accepted`.
- **`types.File` read back empty with SDK v2.** The SDK decodes tag 55 into
  `models.File`; `File.Scan`/`UnmarshalJSON` now accept it.
- **Soft-deleted rows leaked through `Or()`.** The soft-delete filter was
  appended without grouping the user's conditions, so `Where(a).Or(b)` read
  `a OR b AND deleted_at …` and a lone `Or(b)` read `deleted_at … OR b`: queries
  returned soft-deleted rows, and `Where(a).Or(b).Delete` re-stamped already
  deleted rows. Find/First/Count/Pluck/Row and the WHERE-based soft delete now
  use GORM's own soft-delete clause (`(a OR b) AND deleted_at IS NULL`), and
  every `` `col` IS NULL `` / `IS NOT NULL` also matches / excludes NONE.
- **`Not()` sent `NOT a = b`**, a parse error. SQL prefix `NOT` is translated to
  `!(…)` in every statement (built or written in `Where`/`Raw`).
- **`Group()`**: `Group().Count()` (sent `GROUP BY x GROUP ALL`), `Count()` with
  `Limit`/`Offset` (`LIMIT 1 GROUP ALL`), `Having()` (SurrealQL has none: the
  grouped SELECT becomes a subquery filtered by the HAVING conditions; an
  aggregate there resolves to its alias in `Select`), group fields missing from
  the projection, and `Row()`/`Rows()`/`Scan()` of grouped or aggregate
  SELECTs. SQL aggregates are translated: `count(*)` → `count()`,
  `sum`/`avg`/`min`/`max` → `math::sum`/`math::mean`/`math::min`/`math::max`,
  `COUNT(DISTINCT x)` → `array::len(array::distinct(array::group(x)))`, and an
  aggregate-only SELECT gets `GROUP ALL`. `min`/`max` are numeric
  (`math::`); for datetimes write `time::min`/`time::max` yourself.
- **`Select()`/`Omit()` were ignored on queries** (always `SELECT *`); a
  smaller destination struct or `QueryFields` now selects its columns, and
  `Distinct(cols)` / `Distinct().Pluck` become `GROUP BY cols` (SurrealQL has no
  `DISTINCT`). `Pluck` also fills `[]time.Time`, `[]*time.Time` and
  `sql.Scanner` slices such as `[]sql.NullTime`.
- **`First(&v)` / `Find(&v)` ignored the primary key already set on `v`**; as in
  GORM, it is now a condition (reuse a fresh variable to query another row).
- **`Raw(sql).Find/Scan` appended a generated SELECT to the raw SQL**, and
  DryRun / `ToSQL` queries were executed against the database.
- **`Table("`user`")` / `Table("users AS u")` overrides were ignored** in
  generated SELECTs.
- **SQL `LIKE` in `Where`/`Raw` strings** is translated: `x LIKE p` →
  `string::matches(x, <regex>)`, `NOT LIKE` → `!string::matches(…)`. The
  pattern (a `?` argument or a string literal) becomes an anchored regex:
  `%` → `.*`, `_` → `.`, a backslash escapes the next character, everything
  else is literal. `LIKE` is case-sensitive (standard SQL / PostgreSQL);
  `ILIKE` is case-insensitive.
- **`x IN (SELECT col FROM …)` subqueries matched nothing** (a SurrealQL SELECT
  returns objects); single-field subqueries become `SELECT VALUE col`.
- **`Create` follows GORM's semantics** (it now builds its values with GORM's
  own `callbacks.ConvertToCreateValues`):
  - `gorm:"serializer:json"` fields no longer crash the process with a stack
    overflow; they are stored in their serialized form and read back decoded.
  - Embedded structs (`embedded`, `embeddedPrefix`, by value or pointer) no
    longer panic (`reflect: Field index out of range`) on create or on read.
  - `Model(&T{}).Create(map[string]any{...})`, `Table(t).Create(map)` and
    `[]map[string]any` work (they panicked or failed with
    `json: Unmarshal(non-pointer map...)`); missing keys get the model's
    `default:` tag values.
  - `driver.Valuer` values (`sql.NullString`, `sql.NullInt64`, `sql.NullTime`,
    `gorm.DeletedAt`, custom Valuers) are sent as their `Value()`, and an
    invalid one leaves the field unset, instead of being sent as a raw struct.
    The driver's own types keep their native encoding.
  - `Omit`/`Select` are honoured; zero values of scalar fields (`Balance: 0`,
    `false`, `""`) are written instead of left as NONE; `default:` tag values
    are applied and written back; an explicit `CreatedAt` and a
    `gorm.Config.NowFunc`/`Session{NowFunc}` are used for timestamps.
  - A preset record id (`ID: types.NewRecordID("users", "john-doe")`) now
    creates that record (it sent an `UPDATE` of a record that does not exist
    and stored nothing); creating it again fails as a duplicate.
  - An empty slice returns `gorm.ErrEmptySlice` and a nil element
    `gorm.ErrInvalidData` (they panicked or succeeded).
- **Primary keys that are not a `RecordID` are now the record id.** A model
  with `Code string \`gorm:"primaryKey"\`` is stored at `table:⟨code⟩`, an
  integer key at `table:N`, a composite key at the array id `table:[a, b]`
  (the key columns are still written as fields, so `Where("code = ?")` works).
  Before, such records got random ids: OnConflict/`Save` upserts inserted
  duplicates, updates keyed by them sent `UPDATE t SET ... WHERE ` with
  nothing after it, and `db.Delete(&v)` deleted **every row of the table**.
  Records written by v1 under random ids are not found by key-based
  `Save`/`Update`/`Delete`; re-key them (or query them by field) when upgrading.
- **`Delete` of a value or a slice deleted the whole table** unless the model
  embedded `models.BaseModel`; `db.Delete(&[]T{a, b})` deleted every row and
  `db.Where(cond).Delete(&v)` ignored `cond`. Deletes now address the records
  by id together with the conditions, report the exact `RowsAffected`, and
  soft deletes skip records that are already deleted.
- **Upserts.** `Clauses(clause.OnConflict{...}).Create(...)` was ignored. It
  is now `INSERT INTO t $data` with `IGNORE` for `DoNothing` and
  `ON DUPLICATE KEY UPDATE` for `UpdateAll`/`DoUpdates` (`excluded.col` →
  `$input.col`, `gorm.Expr` values with arguments bound as parameters),
  conflicts being on the record id; the rows get the same values as a plain
  `Create` (Valuers, serializers, embedded structs, defaults, Select/Omit). `Save` of a value whose
  record does not exist yet creates it (GORM retries such a `Save` as an
  `UpdateAll` upsert), and `Save` of a slice refreshes `UpdatedAt`.
- **`Preload(clause.Associations)` was a parse error** (`FETCH ~~~as~~~`). The
  placeholder is now expanded to the model's relationships, also when nested
  (`Preload("Orders." + clause.Associations)`).
- **`Update`s skipped neither soft-deleted records nor `DryRun`.** Updates of a
  `types.DeletedAt` model now leave soft-deleted records alone unless
  `Unscoped`, and `DryRun` updates/deletes build the statement without running
  it. Updates of a value with a primary key go straight to its record
  (`UPDATE $id SET ...`).
- **`db.Model(...).Row()/Rows()` sent SQL, not SurrealQL**: table-qualified
  columns (struct conditions), `<>`, `OFFSET` and `count(*)` failed. They now
  build the same SELECT as `Find`.

## [1.5.1] - Unreleased

### Fixed

- **`types.Decimal` was sent as a string.** On `SCHEMAFULL` tables the `decimal`
  field rejected it (`Expected none | decimal but found '1.5'`), and in queries
  it compared as text. It is now sent as `models.DecimalString`, which the SDK
  encodes as CBOR tag 10 (decimal).
- **`Where("field IN ?", slice)` was a parse error.** GORM emits `IN ($p1, $p2)`,
  which is not valid SurrealQL. Every value list made of placeholders is now
  rewritten to an array, `IN [$p1, $p2]`, and an empty slice (`IN (NULL)`) to
  `IN []`. This applies to queries, `Count`, `Update`, `Delete`, `Raw`/`Exec` and
  `Row`/`Rows`. Previously only `id IN (...)` was handled.

## [1.5.0] - 2026-07-02

### Fixed

- **Multi-ID `Find` returned nothing.** `db.Find(&xs, []ids)` generated
  `WHERE id IN ($p1, $p2)`, but SurrealQL's `(a, b)` is not array membership, so
  it silently matched zero rows. It is now rewritten to direct record access
  `SELECT ... FROM $p1, $p2`, which is both correct and follows SurrealDB's
  performance guidance (querying records by direct access instead of a scan).

### Added

- **File content I/O** — `Migrator.DefineBucket`/`RemoveBucket` and the
  `PutFile`/`GetFile`/`FileExists`/`DeleteFile`/`FileHead`/`ListFiles`/`CopyFile`/
  `RenameFile` helpers move the actual bytes in and out of a bucket (the `file`
  field from v1.4.0 only holds the pointer).
- `optimizeFindByIDList` (query callback) — the multi-record counterpart to the
  existing single-record `optimizeFindByID`. Unit-tested without a database.

### Notes

- Performance best practices: the driver now applies both direct-record-access
  recommendations (single id via `optimizeFindByID`, id lists via
  `optimizeFindByIDList`) and enables the indexing ones through struct tags.
  Upsert-by-id already works (create-with-id routes through UPDATE); native
  `UPSERT`-by-unique-column and a `RETURN NONE` write fast-path remain future
  work.

## [1.4.0] - 2026-07-02

### Added

- **`types.File`** — SurrealDB v3 file pointer (`f"bucket:/key"`), encoded over
  the wire as CBOR tag 55 `[bucket, key]` (implemented directly, without waiting
  for an SDK model). Supports `MarshalCBOR`/`UnmarshalCBOR`, JSON string form,
  and `Scan`/`Value`; `AutoMigrate` maps the field to `file`. Verified
  round-trip against SurrealDB v3 with `--allow-experimental files`.

### Notes

- The `file` type requires the server's experimental files feature; the gated
  `TestFileType` (`SURREALDB_FILES_TEST=1`) documents this.
- File content I/O (bucket read/write helpers) landed in v1.5.0.

## [1.3.0] - 2026-07-01

### Added

- **Vector indexes** (`HNSW` / `MTREE`) in `AutoMigrate` via the index tag, e.g.
  `gorm:"index:idx_emb,class:HNSW,option:dimension=768 dist=cosine efc=150 m=12"`.
  Enables ANN/kNN similarity search on embedding fields (`<|k,EF|>`).
- **DEFINE helpers** for statements outside GORM's schema model: `DefineParam`,
  `DefineFunction`, `DefineSequence` (v3), `DefineUser` and their `Remove*`
  counterparts, plus generic `Define`/`Remove` escape hatches for
  `ACCESS`/`API`/`BUCKET`/`CONFIG`/`MODEL`.
- **Computed & advanced fields** from struct tags in `AutoMigrate`:
  `gorm:"value:<expr>"` (computed `VALUE`), `gorm:"flexible"` (`FLEXIBLE`
  objects), `gorm:"permissions:<clause>"`, and explicit `gorm:"assert:<expr>"`.
- Verified **literal/enum union types** work through the `type:` tag
  (`gorm:"type:'a'|'b'|'c'"`), enforced by the schema.

### Notes

- `set<T>` is reachable as a schema type but SurrealDB does not auto-coerce a
  plain array to a set on write, so it is not wired for value round-trips.
- The v3 `file` type has no SDK model in surrealdb.go v1.5.0 yet, so it is not
  supported as a runtime type.

## [1.2.0] - 2026-07-01

### Added

- **Auto-reconnecting WebSocket connection** via the SDK's reliable-websocket
  (`rews`) wrapper. On connection loss the driver transparently reconnects and
  replays the recorded SignIn token and `USE` namespace/database, so callers keep
  working across transient drops. Configurable via `Dialector.ReconnectInterval`
  and `Config.ReconnectInterval` (0 = default 5s, negative = disabled).
- `TestReconnectAfterDrop` (gated by `SURREALDB_RECONNECT_TEST`) verifies
  recovery after a transient outage; validated by pausing/resuming the server
  mid-run (queries fail while down, then recover with data intact).

### Notes

- Reconnection recovers **transient** drops where the server stays up and the
  session token remains valid. A full server restart that wipes state (e.g. an
  in-memory instance) or regenerates signing keys is not recoverable — the token
  re-auth fails and the data is gone regardless.
- Still single-connection (no pool). The SDK serializes requests over one
  mutex-protected socket and tags interactive transactions by UUID, so this is
  correct and concurrency-safe, just not a throughput pool. A pool remains future
  work.

## [1.1.0] - 2026-07-01

### Added

- **Real `*sql.Rows`** via a `database/sql/driver` layer (`sqldriver.go`): the
  dialector opens an internal `*sql.DB` and `QueryContext`/`QueryRowContext`
  delegate to it, so `db.Raw(sql).Rows()` and `sql.ScanRows` work. Columns are
  derived from the first document's keys (scalars use a single `value` column).
- **`RowCallback`** replacing the previous no-op `gorm:row`, yielding to the
  edge association-count path for many2many.
- **Migrator interface completeness** — native `HasColumn`, `HasIndex`, and
  `RenameColumn` backed by `INFO FOR TABLE` instead of GORM's
  information_schema defaults (which SurrealDB rejects).

### Fixed

- `RenameField` generated `ALTER TABLE ... RENAME FIELD`, which is not valid
  SurrealQL. It now recreates the field definition under the new name, copies
  the value, and removes the old field.

### Known limitations (tracked for a future release)

- No automatic WebSocket reconnection (the SDK's `contrib/rews` is not wired in).
- The single shared connection serializes requests (correct and concurrency-safe
  via the SDK's mutex + UUID-tagged transactions, but not a throughput pool).
- Raw `.Rows()` inside `db.Transaction(...)` and `db.Model(&x).Rows()` (without
  the SurrealQL rewrites) are not yet supported; `db.Raw(...).Rows()` is.

## [1.0.0] - 2026-07-01

First stable release of the GORM v2 driver for SurrealDB.

### Added

- **Dialector** implementing GORM's driver interface over the SurrealDB Go SDK
  (`surrealdb.go` v1.4.0, CBOR wire protocol).
- **CRUD callbacks** — `Create`, `Update`, `Delete`, `Query` mapped to native
  SurrealQL.
- **Migrator** — `AutoMigrate` with `DEFINE TABLE/FIELD/INDEX`, `OVERWRITE` for
  field changes, obsolete-field cleanup, and `SCHEMAFULL` opt-in via the
  `SchemaFull` interface.
- **Type system** (`types/`) — `RecordID`, `Link[T]`, `SliceLink[T]`, `DateTime`,
  `Decimal`, `UUID`, `Duration`, and geometry types, all CBOR-safe via
  `ToSDKValue`.
- **Graph relations** — `Edge[T,U]` / `EdgeBaseModel[T,U]` models, native
  `RELATE`, and `Relate()` helper.
- **Interactive transactions** (SurrealDB v3+) via `db.Transaction(...)`, plus a
  raw SurrealQL transaction builder `surrealdb.Transaction(...)`.
- **Batch insert** — `CreateMany` using a single native `INSERT`.
- **Live queries** — `NewLiveQuery`, notifications channel, and `Kill`.
- **Full-text search** — analyzer helpers and `SEARCH ANALYZER` indexes.
- **Events** — `DefineEvent` database triggers.
- **Changefeeds** — table changefeed configuration and `SHOW CHANGES`.
- **ALTER helpers** — `DropField`, `RenameField`, `RemoveTableIndex`,
  `RenameTableTo`, `ChangeFieldType`, `MakeFieldReadonly`, and more.
- **Query explain** — `Dialector.ExplainQuery`.

### Fixed

- Nil-pointer panic in `Link.Scan` when scanning a bare record-id string into a
  `Link[T]` whose `ID` had not been allocated.
- Edge writes, bulk inserts, and soft-deletes now participate in an open
  interactive transaction instead of silently escaping to the shared connection.
  Connection-vs-transaction routing is centralized in `execTxQuery` /
  `txFromStatement`.
- `SurrealTx.ExecContext` now applies the same edge-`INSERT` intercept and SQL
  rewrites as the shared-connection path, so many2many appends and updates work
  inside `db.Transaction(...)`.
- Removed a duplicated `DELETE FROM` translation block in the SQL executor.

### Changed

- Upgraded SDK to `surrealdb.go` v1.5.0.
- On connect, `Initialize` now signs in and runs `DEFINE NAMESPACE/DATABASE IF
  NOT EXISTS` before `USE`, so the driver works on SurrealDB v3 (which no longer
  auto-creates them) as well as v2.
- `docker-compose.yml` uses the `nightly` (v3) image; the full test suite passes
  against SurrealDB v3.

### Notes

- The test suite honors the `SURREALDB_DSN` environment variable, falling back
  to a local development instance.
- Full suite: 105 passing, 1 intentional skip (raw `LIVE SELECT` via Scan).

[1.5.0]: https://github.com/Dailaim/surrealdb-gorm/releases/tag/v1.5.0
[1.4.0]: https://github.com/Dailaim/surrealdb-gorm/releases/tag/v1.4.0
[1.3.0]: https://github.com/Dailaim/surrealdb-gorm/releases/tag/v1.3.0
[1.2.0]: https://github.com/Dailaim/surrealdb-gorm/releases/tag/v1.2.0
[1.1.0]: https://github.com/Dailaim/surrealdb-gorm/releases/tag/v1.1.0
[1.0.0]: https://github.com/Dailaim/surrealdb-gorm/releases/tag/v1.0.0
