# GORM conformance report

How `github.com/dailaim/surrealdb-gorm/v2` (at ff60138) does against **GORM's official test
suite**. This is the `tests/` module of github.com/go-gorm/gorm at tag v1.31.2, the same suite
GORM runs for postgres, mysql, sqlite and sqlserver. It is vendored in `conformance/gorm`; see
`README.md` for how to run it and `gorm/NOTICE` for the local changes. It was measured on
2026-12-22 against `surrealdb/surrealdb:v3.3.2` and `v4.0.2`, in-memory, with one test binary,
tests run one after another, and a fresh database for each run.

**How "crash" is counted:** a crash is a test that panics or dies, which kills the whole Go test
binary. `run.sh` skips those tests in the main run and then runs each one alone, so every one of
the 398 top-level tests gets a result.

## Totals

| Server | pass | fail | skip | crash | total |
|---|---:|---:|---:|---:|---:|
| v3.3.2 | 88 | 263 | 20 | 27 | 398 |
| v4.0.2 | 84 | 267 | 20 | 27 | 398 |

All 20 skips are dialect-gated tests (postgres, gaussdb, tidb, mysql-only) that GORM itself
skips for other dialects.

The two servers differ in exactly 4 tests, all failing only on v4.0.2: `TestMigrateWithUniqueIndex`,
`TestMigrateIndexesWithDynamicTableName`, `TestMigrateSameEmbeddedFieldName` and
`TestPropagateUnscoped`. See D-V4INDEX below.

### By test file

| Test file | v3.3.2 pass | fail | skip | crash | v4.0.2 pass | fail | skip | crash |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| association_generics_test.go | 1 | 24 | 0 | 4 | 1 | 24 | 0 | 4 |
| associations_belongs_to_test.go | 1 | 3 | 0 | 0 | 1 | 3 | 0 | 0 |
| associations_has_many_test.go | 0 | 7 | 0 | 1 | 0 | 7 | 0 | 1 |
| associations_has_one_test.go | 1 | 5 | 0 | 0 | 1 | 5 | 0 | 0 |
| associations_many2many_test.go | 0 | 8 | 0 | 0 | 0 | 8 | 0 | 0 |
| associations_test.go | 3 | 8 | 1 | 0 | 3 | 8 | 1 | 0 |
| callbacks_test.go | 4 | 0 | 0 | 0 | 4 | 0 | 0 | 0 |
| chainable_api_test.go | 1 | 0 | 0 | 0 | 1 | 0 | 0 | 0 |
| connection_test.go | 1 | 0 | 0 | 0 | 1 | 0 | 0 | 0 |
| connpool_test.go | 0 | 0 | 1 | 0 | 0 | 0 | 1 | 0 |
| count_test.go | 0 | 2 | 0 | 0 | 0 | 2 | 0 | 0 |
| create_test.go | 6 | 16 | 2 | 2 | 6 | 16 | 2 | 2 |
| customize_field_test.go | 2 | 1 | 0 | 0 | 2 | 1 | 0 | 0 |
| default_value_test.go | 0 | 1 | 0 | 0 | 0 | 1 | 0 | 0 |
| delete_test.go | 2 | 7 | 0 | 0 | 2 | 7 | 0 | 0 |
| distinct_test.go | 0 | 1 | 0 | 0 | 0 | 1 | 0 | 0 |
| embedded_struct_test.go | 1 | 2 | 0 | 2 | 1 | 2 | 0 | 2 |
| error_translator_test.go | 3 | 0 | 0 | 0 | 3 | 0 | 0 | 0 |
| gaussdb_test.go | 0 | 0 | 5 | 0 | 0 | 0 | 5 | 0 |
| generics_test.go | 6 | 20 | 0 | 2 | 6 | 20 | 0 | 2 |
| gorm_test.go | 1 | 1 | 0 | 0 | 1 | 1 | 0 | 0 |
| group_by_test.go | 0 | 1 | 0 | 0 | 0 | 1 | 0 | 0 |
| hooks_test.go | 4 | 4 | 0 | 0 | 3 | 5 | 0 | 0 |
| joins_table_test.go | 0 | 1 | 0 | 0 | 0 | 1 | 0 | 0 |
| joins_test.go | 2 | 11 | 0 | 2 | 2 | 11 | 0 | 2 |
| main_test.go | 1 | 1 | 0 | 0 | 1 | 1 | 0 | 0 |
| migrate_test.go | 17 | 13 | 7 | 2 | 14 | 16 | 7 | 2 |
| multi_primary_keys_test.go | 0 | 4 | 0 | 0 | 0 | 4 | 0 | 0 |
| named_argument_test.go | 0 | 1 | 0 | 0 | 0 | 1 | 0 | 0 |
| named_polymorphic_test.go | 0 | 1 | 0 | 0 | 0 | 1 | 0 | 0 |
| non_std_test.go | 0 | 1 | 0 | 0 | 0 | 1 | 0 | 0 |
| postgres_test.go | 0 | 1 | 4 | 0 | 0 | 1 | 4 | 0 |
| preload_suits_test.go | 2 | 20 | 0 | 2 | 2 | 20 | 0 | 2 |
| preload_test.go | 2 | 8 | 0 | 3 | 2 | 8 | 0 | 3 |
| prepared_stmt_test.go | 2 | 4 | 0 | 1 | 2 | 4 | 0 | 1 |
| query_test.go | 7 | 30 | 0 | 1 | 7 | 30 | 0 | 1 |
| scan_test.go | 0 | 4 | 0 | 0 | 0 | 4 | 0 | 0 |
| scanner_valuer_test.go | 0 | 4 | 0 | 0 | 0 | 4 | 0 | 0 |
| scopes_test.go | 2 | 0 | 0 | 0 | 2 | 0 | 0 | 0 |
| serializer_test.go | 0 | 2 | 0 | 2 | 0 | 2 | 0 | 2 |
| soft_delete_test.go | 1 | 3 | 0 | 0 | 1 | 3 | 0 | 0 |
| sql_builder_test.go | 2 | 9 | 0 | 0 | 2 | 9 | 0 | 0 |
| submodel_test.go | 0 | 1 | 0 | 0 | 0 | 1 | 0 | 0 |
| table_test.go | 3 | 2 | 0 | 0 | 3 | 2 | 0 | 0 |
| transaction_test.go | 3 | 7 | 0 | 1 | 3 | 7 | 0 | 1 |
| update_belongs_to_test.go | 0 | 0 | 0 | 1 | 0 | 0 | 0 | 1 |
| update_has_many_test.go | 0 | 1 | 0 | 0 | 0 | 1 | 0 | 0 |
| update_has_one_test.go | 0 | 1 | 0 | 0 | 0 | 1 | 0 | 0 |
| update_many2many_test.go | 0 | 1 | 0 | 0 | 0 | 1 | 0 | 0 |
| update_test.go | 6 | 15 | 0 | 1 | 6 | 15 | 0 | 1 |
| upsert_test.go | 1 | 6 | 0 | 0 | 1 | 6 | 0 | 0 |
| **total** | **88** | **263** | **20** | **27** | **84** | **267** | **20** | **27** |

### Crashes (the same 27 on both servers)

Only **2** of these are fatal and cannot be recovered: the `serializer:json` stack overflow.
The other 25 are panics. Ten of those happen inside the driver (callback_create.go:317, :371,
:455 and executor.go:358). The rest happen in the test itself, after the driver returned empty
or zero results that the test then indexes or dereferences.

| Test | First panic line | Bucket / cause |
|---|---|---|
| `TestClauseAssociationSetCreateWithBelongsTo` | panic: reflect: call of reflect.Value.Field on map Value | A A-MAP |
| `TestClauseAssociationSetCreateWithMultipleAssociations` | panic: reflect: call of reflect.Value.Field on map Value | A A-MAP |
| `TestClauseAssociationSetCreateWithOpCreate` | panic: reflect: call of reflect.Value.Field on map Value | A A-MAP |
| `TestClauseAssociationSetUpdateMultipleOwners` | panic: reflect: call of reflect.Value.Field on map Value | A A-MAP |
| `TestCreateFromMap` | panic: reflect: call of reflect.Value.Field on map Value | A A-MAP |
| `TestCreateInvalidSlice` | panic: reflect: call of reflect.Value.Field on zero Value | A A-ERRSEM |
| `TestDifferentTypeWithoutDeclaredLength` | panic: runtime error: invalid memory address or nil pointer dereference | B B-SQLTYPE |
| `TestEmbeddedPointerTypeStruct` | panic: reflect: Field index out of range | A A-EMBED |
| `TestEmbeddedStruct` | panic: reflect: Field index out of range | A A-EMBED |
| `TestFind` | panic: reflect: call of reflect.Value.Type on zero Value | A A-MAP |
| `TestGenericsScanUUID` | panic: runtime error: index out of range [0] with length 0 | C C-UINTID |
| `TestGenericsSetCreate` | panic: reflect: call of reflect.Value.Field on map Value | A A-MAP |
| `TestHasManyAssociationUnscoped` | panic: runtime error: index out of range [0] with length 0 | B B-SQLTYPE |
| `TestJoinArgsWithDB` | panic: runtime error: invalid memory address or nil pointer dereference | B B-JOIN |
| `TestJoinOn` | panic: runtime error: invalid memory address or nil pointer dereference | B B-JOIN |
| `TestManyToManyPreloadForNestedPointer` | panic: runtime error: invalid memory address or nil pointer dereference | C C-UINTID |
| `TestMigrateWithDefaultValue` | panic: runtime error: invalid memory address or nil pointer dereference | A A-MIGRATOR |
| `TestNestedPreloadWithConds` | panic: runtime error: slice bounds out of range [:2] with capacity 0 | C C-UINTID |
| `TestPrefixedPreloadDuplication` | panic: runtime error: invalid memory address or nil pointer dereference | C C-UINTID |
| `TestPreloadWithConds` | panic: runtime error: slice bounds out of range [:2] with capacity 0 | C C-UINTID |
| `TestPreloadWithDiffModel` | panic: reflect: call of reflect.Value.Field on string Value | A A-EMBED |
| `TestPreparedStmtDeadlock` | panic: runtime error: invalid memory address or nil pointer dereference | A A-SQLDB |
| `TestSaveWithHooks` | panic: runtime error: invalid memory address or nil pointer dereference | B B-SQLTYPE |
| `TestSerializer` | runtime: goroutine stack exceeds 1000000000-byte limit | A A-SERIALIZER |
| `TestSerializerAssignFirstOrCreate` | runtime: goroutine stack exceeds 1000000000-byte limit | A A-SERIALIZER |
| `TestTransactionOnClosedConn` | panic: runtime error: invalid memory address or nil pointer dereference | A A-SQLDB |
| `TestUpdateBelongsTo` | panic: runtime error: invalid memory address or nil pointer dereference | C C-UINTID |

## Triage

Every failing or crashing test is put in exactly one bucket, according to its **first**
failure. Counts: v3.3.2 / v4.0.2.

| Bucket | Meaning | Tests |
|---|---|---:|
| **A** | Driver bug that a SurrealDB driver should support | 104 / 104 |
| **B** | Not applicable to SurrealDB (SQL-only feature or SQL dialect text) | 61 / 61 |
| **C** | Design gap: `gorm.Model`'s `uint` auto-increment id vs RecordID ids | 121 / 121 |
| **D** | Other / unclear | 4 / 8 |

**Caveat: buckets record the first failure only.** A test filed under one cause often has more
failures queued behind it. For example, 41 tests first fail on `DROP TABLE IF EXISTS` (A-DROPTABLE). In a
throwaway experiment that gave the driver a native `Migrator.DropTable` (`REMOVE TABLE IF EXISTS`;
not committed), only 3 of those 41 passed. Most of the rest then failed on C, so they were
re-filed under C. Read each count as "tests this cause blocks first", not "tests that pass once
it is fixed".

### C — `uint` auto-increment ids (121 tests)

`gorm.Model` declares `ID uint` with auto-increment. The driver creates records with random
RecordIDs (`users:qbp8oh3ksjkm3v0h2lwz`) and never writes a numeric id back, so `ID` stays `0`.
Every test that looks a record up by id, or relies on foreign keys, therefore fails. That covers
belongs-to, has-one, has-many, many2many, polymorphic, preload, association mode, Save/Update by
primary key and FindInBatches. The C tests are nearly the whole of `associations_*`, `preload_*`,
`update_*`, `delete_test` and `hooks_test`.

**How many would flip if `uint` ids were supported:** 121 is the upper bound. A realistic estimate
is **about 60–90**, for these reasons:

- Many C tests would next hit an A cause. Association tests often `Preload(clause.Associations)`
  (A-FETCHALL), create through maps (A-MAP) or use `sql.NullInt64` FKs (A-VALUER).
  `preload_suits_test` also goes through `DropTable` (A-DROPTABLE).
- The DropTable experiment showed this kind of masking clearly (41 blocked, 3 passed).
- Tests that only need "create, then find by id" would flip immediately. That is about a third
  of the C list: `TestCreate`, `TestCreateInBatches*`, `TestDelete`, `TestUpdate*`,
  `TestFillSmallerStruct`, `TestSoftDelete` and the `TestGenerics*` CRUD tests.

**Implementation path (SurrealDB v3+):**

- For an integer primary key with `autoIncrement` (or `gorm.Model`), define a sequence per table
  (`DEFINE SEQUENCE <table>_id`) and create the record as
  `CREATE type::record($tb, sequence::nextval('<table>_id'))`, or generate the id client-side.
- Write the integer back into the struct.
- Map `WHERE id = ?` and `id IN ?` on integer keys to record ids `users:1`.
- Store integer foreign keys as plain ints, so that `user_id = 1` keeps working without
  record-link conversion.

Record ids can be integers, and `users:1` round-trips through `types.ParseRecordID`.

C tests: `TestAssociationMany2ManyReplaceMap`, `TestBelongsToAssociation`, `TestBelongsToAssociationForSlice`, `TestBulkCreatePtrDataWithAssociations`, `TestBulkCreateWithAssociations`, `TestCallbacksWithErrors`, `TestClauseAssociationSetCreateWithManyToMany`, `TestClauseAssociationSetUpdateAndDelete`, `TestClauseAssociationSetUpdateAndDeleteBelongsTo`, `TestClauseAssociationSetUpdateAndDeleteHasOne`, `TestClauseAssociationSetUpdateAndDeleteMany2Many`, `TestClauseAssociationSetUpdateAndDeleteManyOwnersBelongsTo`, `TestClauseAssociationSetUpdateAndDeleteManyOwnersHasMany`, `TestClauseAssociationSetUpdateAndDeleteManyOwnersMany2Many`, `TestClauseAssociationSetUpdateBelongsToCreateValues`, `TestClauseAssociationSetUpdateHasManyClear`, `TestClauseAssociationSetUpdateHasOneCreateValues`, `TestClauseAssociationSetUpdateHasOneUnlink`, `TestClauseAssociationSetUpdateManyToManyClear`, `TestClauseAssociationSetUpdateManyToManyCreateWithSet`, `TestClauseAssociationSetUpdateManyToManyUnlink`, `TestClauseAssociationSetUpdateMixedFieldAndAssociation`, `TestClauseAssociationSetUpdatePolymorphicCreate`, `TestClauseAssociationSetUpdatePolymorphicTools`, `TestClauseAssociationSetUpdateWithMultipleAssociations`, `TestClauseAssociationSetUpdateWithOpCreate`, `TestClauseAssociationSetUpdateWithOpCreateValues`, `TestClauseAssociationSetUpdateWithOpUnlink`, `TestCompositePrimaryKeysAssociations`, `TestCreate`, `TestCreateInBatches`, `TestCreateInBatchesWithDefaultSize`, `TestCreateWithAssociations`, `TestCustomizeField`, `TestDelete`, `TestDeleteAssociationsWithUnscoped`, `TestDeleteSliceWithAssociations`, `TestDeleteWithAssociations`, `TestDeleteWithTable`, `TestDuplicateMany2ManyAssociation`, `TestFailedToSaveAssociationShouldRollback`, `TestFillSmallerStruct`, `TestFindInBatchesWithOffsetLimit`, `TestFullSaveAssociations`, `TestGenericsCreate`, `TestGenericsCreateInBatches`, `TestGenericsDelete`, `TestGenericsNestedPreloads`, `TestGenericsPreloads`, `TestGenericsScanUUID`, `TestGenericsScopes`, `TestGenericsSetUpdate`, `TestGenericsWithResult`, `TestHasManyAssociation`, `TestHasManyAssociationForSlice`, `TestHasOneAssociation`, `TestHasOneAssociationForSlice`, `TestHasOneAssociationWithSelect`, `TestInlineCondDelete`, `TestMany2ManyAssociation`, `TestMany2ManyAssociationForSlice`, `TestMany2ManyDuplicateBelongsToAssociation`, `TestManyToManyPreloadForNestedPointer`, `TestManyToManyPreloadForPointer`, `TestManyToManyPreloadWithMultiPrimaryKeys`, `TestManyToManyWithCustomizedForeignKeys`, `TestManyToManyWithCustomizedForeignKeys2`, `TestManyToManyWithMultiPrimaryKeys`, `TestMigrateAutoIncrement`, `TestNamedPolymorphic`, `TestNestedManyToManyPreload`, `TestNestedManyToManyPreload2`, `TestNestedManyToManyPreload3`, `TestNestedManyToManyPreload3ForStruct`, `TestNestedPreload1`, `TestNestedPreload10`, `TestNestedPreload12`, `TestNestedPreload2`, `TestNestedPreload3`, `TestNestedPreload4`, `TestNestedPreload5`, `TestNestedPreload6`, `TestNestedPreload7`, `TestNestedPreload8`, `TestNestedPreload9`, `TestNestedPreloadWithConds`, `TestNilPointerSlice`, `TestOmitWithUpdate`, `TestOmitWithUpdateColumn`, `TestOmitWithUpdateWithMap`, `TestPolymorphicHasManyAssociation`, `TestPolymorphicHasManyAssociationForSlice`, `TestPolymorphicHasOne`, `TestPolymorphicHasOneAssociation`, `TestPolymorphicHasOneAssociationForSlice`, `TestPrefixedPreloadDuplication`, `TestPreloadEmptyData`, `TestPreloadManyToManyCallbacks`, `TestPreloadWithConds`, `TestReturningWithNullToZeroValues`, `TestRunCallbacks`, `TestSaveHasManyCircularReference`, `TestSelectWithCreate`, `TestSelectWithUpdate`, `TestSelectWithUpdateWithMap`, `TestSetColumn`, `TestSingleTableHasManyAssociation`, `TestSingleTableHasManyAssociationForSlice`, `TestSingleTableMany2ManyAssociation`, `TestSingleTableMany2ManyAssociationForSlice`, `TestSoftDelete`, `TestSoftDeleteZeroValue`, `TestUpdate`, `TestUpdateBelongsTo`, `TestUpdateColumn`, `TestUpdateHasManyAssociations`, `TestUpdateHasOne`, `TestUpdateMany2ManyAssociations`, `TestUpdates`, `TestUpdatesTableWithIgnoredValues`, `TestUpdatesWithBlankValues`

### A — driver bugs, ranked by number of tests (first failure)

1. **A-MAP** — 10 tests. map[string]any as a Create value or as a Find/First destination. `Model(&T{}).Create(map)`, `Table(t).Create(map)`, association `Append(map)` and `clause.Set` creates panic with `reflect: call of reflect.Value.Field on map Value` (callback_create.go:371) or fail with `failed to unmarshal create result: json: Unmarshal(non-pointer map[string]interface {})`. `First(map)` returns nil values.
   - Tests: `TestAssociationMany2ManyAppendMap`, `TestAssociationMany2ManyAppendMap_GenericFile`, `TestClauseAssociationSetCreateWithBelongsTo`, `TestClauseAssociationSetCreateWithMultipleAssociations`, `TestClauseAssociationSetCreateWithOpCreate`, `TestClauseAssociationSetUpdateMultipleOwners`, `TestCreateFromMap`, `TestCreateFromMapWithTable`, `TestFind`, `TestGenericsSetCreate`
2. **A-ERRSEM** — 9 tests. GORM error semantics are missing: no `ErrMissingWhereClause` on a global Update/Delete, no error for an empty or invalid slice in Create (`TestCreateInvalidSlice` panics: `reflect.Value.Field on zero Value`, callback_create.go:317), no `ErrModelValueRequired`, no error for an invalid association name or for HasMany Replace with a struct value, no error for Rollback after Commit, and no error when a transaction context times out.
   - Tests: `TestBlockGlobalDelete`, `TestBlockGlobalUpdate`, `TestClauseAssociationSetUpdateInvalidAssociation`, `TestCreateEmptySlice`, `TestCreateInvalidSlice`, `TestHasManyAssociationReplaceWithStructValue`, `TestQueryError`, `TestTransactionRaiseErrorOnRollbackAfterCommit`, `TestTransactionWithDefaultTimeout`
3. **A-MIGRATOR** — 8 tests. Migrator methods that fall back to GORM's SQL migrator or are missing. `AlterColumn` sends `ALTER TABLE .. ALTER COLUMN`; `DropIndex` sends `DROP INDEX .. ON`; `ColumnTypes`/`GetTables` return nothing (`TestMigrateWithDefaultValue` hits a nil column type and panics); `IgnoreRelationshipsWhenMigrating` is not honoured. SurrealQL has equivalents: `DEFINE FIELD OVERWRITE`, `REMOVE INDEX`, `INFO FOR DB/TABLE`.
   - Tests: `TestAlterColumnDataType`, `TestMigrate`, `TestMigrateColumnOrder`, `TestMigrateColumns`, `TestMigrateIgnoreRelations`, `TestMigrateIndexes`, `TestMigrateWithDefaultValue`, `TestMigrateWithUniqueIndexAndUnique`
4. **A-ROW** — 7 tests. `Row()`, `Rows()`, `Scan()`, `ScanRows()` and generics `Row`/`Scan` with `Table()`+`Select()` return `sql: no rows in result set` or zero-filled structs.
   - Tests: `TestGenericsRow`, `TestRow`, `TestRows`, `TestScan`, `TestScanRows`, `TestScanRowsNullValuesScanToFieldDefault`, `TestScanToEmbedded`
5. **A-SQLDB** — 7 tests. `DB.DB()` returns `gorm.ErrInvalidDB` because ConnPool is the Dialector, which is neither a *sql.DB nor a `GetDBConnector`. This breaks PrepareStmt mode (`invalid transaction`), `sqlDB.Close()` and `SetMaxOpenConns` (nil-pointer panics). The driver already builds a database/sql connector (sqldriver.go), so it could return it through `GetDBConn()`.
   - Tests: `TestPreparedStmtClose`, `TestPreparedStmtConcurrentClose`, `TestPreparedStmtDeadlock`, `TestPreparedStmtFromTransaction`, `TestPreparedStmtLruFromTransaction`, `TestTransaction`, `TestTransactionOnClosedConn`
6. **A-DRYRUN** — 6 tests. DryRun Create/Update and `gorm.Expr` values produce empty SQL and vars. `ToSQL`/`Dialector.Explain` do not interpolate the `$pN` placeholders.
   - Tests: `TestCreateFromSubQuery`, `TestDryRun`, `TestExplainSQL`, `TestGORMValuer`, `TestGenericsToSQL`, `TestToSQL`
7. **A-FETCHALL** — 6 tests. `Preload(clause.Associations)` emits `FETCH ~~~as~~~` because GORM's placeholder is never expanded (parse error `Unexpected token ~`).
   - Tests: `TestConcurrentMany2ManyAssociation`, `TestEmbedPreload`, `TestNestedPreload`, `TestNestedPreloadWithUnscoped`, `TestOmitWithCreate`, `TestPreloadWithAssociations`
8. **A-PK** — 6 tests. Non-`id` and custom-type primary keys are not mapped to record ids. OnConflict/Save upserts keyed by a string PK insert duplicates (`TestUpsert`: 5 rows with code `upsert`); OnConflict DoNothing fails with `record ... already exists`; a custom-type PK lookup returns not found; and an update keyed by a non-`id` PK sends `UPDATE animals SET .. WHERE ` (empty WHERE).
   - Tests: `TestCreateOnConflictWithDefaultNull`, `TestCustomizedTypePrimaryKey`, `TestGenericsUpsert`, `TestNonStdPrimaryKeyAndDefaultValues`, `TestUpsert`, `TestUpsertWithSave`
9. **A-SOFTDEL-OR** — 6 tests. The soft-delete predicate is appended without parenthesising the user's OR conditions. The result is `WHERE a OR b AND (deleted_at IS NULL OR deleted_at IS NONE)`, and a lone `.Or()` gives `(deleted_at ...) OR role = $p1`. **Queries return soft-deleted rows and updates touch too many rows**: `TestUpdateColumnsSkipsAssociations` updated 57 rows instead of 1. This is a semantic bug.
   - Tests: `TestCombineStringConditions`, `TestCount`, `TestDeletedAtOneOr`, `TestOr`, `TestOrWithAllFields`, `TestUpdateColumnsSkipsAssociations`
10. **A-SELECT** — 5 tests. `Select()`/`Omit()` column projection is ignored and the query is always `SELECT *`, so omitted fields are filled anyway.
   - Tests: `TestFillSmallerStructWithAllFields`, `TestOmit`, `TestOmitWithAllFields`, `TestSelect`, `TestSubModel`
11. **A-VALUER** — 5 tests. `driver.Valuer`, `sql.Null*` and custom struct values are sent as raw structs instead of their `Value()`. Example error: `Expected none | int but found { Int64: 18, Valid: true }`.
   - Tests: `TestEmbeddedScanValuer`, `TestInvalidValuer`, `TestNestedPreload11`, `TestScannerValuer`, `TestScannerValuerWithFirstOrCreate`
12. **A-EMBED** — 4 tests. Embedded structs. The create result is written back with `FieldByIndex(StructField.Index)`, which panics for embedded and pointer-embedded structs (`reflect: Field index out of range`, callback_create.go:455); an anonymous embedded struct in a result type panics in executor.go:358; and embedded tag overrides such as `primaryKey` are ignored.
   - Tests: `TestEmbeddedPointerTypeStruct`, `TestEmbeddedStruct`, `TestEmbeddedTagSetting`, `TestPreloadWithDiffModel`
13. **A-RAW** — 4 tests. `Raw(sql).Scan/Find` and named-arg Raw append a second, generated SELECT to the raw SQL. Example: `select * from users WHERE id = $p1SELECT * FROM users ...`.
   - Tests: `TestNamedArg`, `TestQueryRaw`, `TestRaw`, `TestSubQueryWithRaw`
14. **A-SERIALIZER** — 4 tests. `gorm:"serializer:..."` fields. Create with `serializer:json` causes a fatal goroutine stack overflow (callback_create.go:418, not recoverable). Other serializers hit coerce errors (`Expected string but found NONE`) or are not found on read.
   - Tests: `TestSerializer`, `TestSerializerAssignFirstOrCreate`, `TestSerializerWithAnyType`, `TestSerializerZeroValue`
15. **A-DEFAULT** — 3 tests. `default:` tag literals are passed through verbatim (`DEFAULT '18'`, `DEFAULT 'NULL'`), causing coerce errors; setting NULL on a non-`option<>` field fails.
   - Tests: `TestDefaultValue`, `TestQueryResetNullValue`, `TestScanNullValue`
16. **A-DROPTABLE** — 3 tests. `Migrator.DropTable` is not implemented, so GORM's generic migrator sends `DROP TABLE IF EXISTS` (parse error). This is the first error in 37 tests, but a native `REMOVE TABLE` (tried in a throwaway experiment) made only 3 of them pass; the others then hit C or other A causes.
   - Tests: `TestCreateWithAutoIncrementCompositeKey`, `TestMigrateDonotAlterColumn`, `TestMigrateWithColumnComment`
17. **A-GROUP** — 3 tests. `Group()` together with `Count()` emits `GROUP BY x GROUP ALL` (`Missing group idiom`); `Group()` + aggregate `Select()` + `Row()` returns nothing; HAVING on a subquery finds nothing.
   - Tests: `TestCountWithGroup`, `TestGroupBy`, `TestSubQueryWithHaving`
18. **A-NOT** — 2 tests. `Not()` emits `NOT a = b`, which is invalid SurrealQL (it needs `!(a = b)`).
   - Tests: `TestNot`, `TestNotWithAllFields`
19. **A-TABLE** — 2 tests. A `Table("`user`")` override with a quoted name is ignored in the generated SELECT (`FROM users`).
   - Tests: `TestTable`, `TestTableWithAllFields`
20. **A-TIME** — 2 tests. An explicit `CreatedAt` value and a `NowFunc` override are not honoured on create.
   - Tests: `TestCreateWithExistingTimestamp`, `TestCreateWithNowFuncOverride`
21. **A-UPDATE** — 2 tests. `Save`/`UpdateColumn` with `Select` do not refresh `UpdatedAt` as GORM expects.
   - Tests: `TestSave`, `TestSelectWithUpdateColumn`

### B — not applicable to SurrealDB

1. **B-JOIN** — 21 tests. `Joins()`/`InnerJoins()`, JOIN-based many2many lookups (`JOIN person_addresses ON ...`) and joined preloads. SurrealDB has no JOIN; the driver's equivalents are graph traversal and `FETCH`.
   - Tests: `TestAssociationEmptyQueryClause`, `TestFromWithJoins`, `TestGenericsJoins`, `TestGenericsNestedJoins`, `TestInnerJoins`, `TestJoinArgsWithDB`, `TestJoinConds`, `TestJoinCount`, `TestJoinOn`, `TestJoinWithOmit`, `TestJoinWithSameColumnName`, `TestJoinWithSoftDeleted`, `TestJoins`, `TestJoinsForSlice`, `TestJoinsPreload_Issue7013_RelationEmpty`, `TestJoinsWithSelect`, `TestMergeNestedPreloadWithNestedJoin`, `TestNestedJoins`, `TestNestedPreloadWithNestedJoin`, `TestNestedPreloadWithPointerJoin`, `TestOverrideJoinTable`
2. **B-LIKE** — 14 tests. Raw `Where("name like ?")` fragments. SurrealQL has no `LIKE` (it uses `string::matches`, `~` and `CONTAINS`), so raw SQL text fails to parse. This is not a GORM API, but it is very common in user code; a cheap translation in the driver would make these 14 tests reach their real assertions.
   - Tests: `TestDistinct`, `TestGenericsDistinct`, `TestGenericsFindInBatches`, `TestGenericsGroupHaving`, `TestGenericsReuse`, `TestGenericsSubQuery`, `TestGenericsWithTransaction`, `TestOffset`, `TestPluck`, `TestPluckWithSelect`, `TestQueryScannerWithSingleColumn`, `TestSubQuery`, `TestUpsertSlice`, `TestUpsertSliceWithReturning`
3. **B-SQLTEXT** — 7 tests. The test asserts on SQL dialect text that legitimately differs in SurrealQL (`... IS NULL$` vs `IS NONE`, `users.deleted_at` qualification, `? as fake` select expressions, a correlated subquery inside UPDATE SET).
   - Tests: `TestOrder`, `TestOrderWithAllFields`, `TestQueryWithTableAndConditions`, `TestQueryWithTableAndConditionsAndAllFields`, `TestSearchWithStruct`, `TestSelectWithVariables`, `TestUpdateFromSubQuery`
4. **B-FK** — 6 tests. Foreign key constraints (`OnDelete:CASCADE`, NOT NULL FK errors, `HasConstraint`, `CreateConstraint`/`DropConstraint`). SurrealDB has no relational FK constraints.
   - Tests: `TestAssociationNotNullClear`, `TestAutoMigrateSelfReferential`, `TestForeignKeyConstraints`, `TestForeignKeyConstraintsBelongsTo`, `TestMany2ManyOmitAssociations`, `TestMigrateConstraint`
5. **B-SAVEPOINT** — 4 tests. `SavePoint`/`RollbackTo` and nested transactions (`unsupported driver`). SurrealDB has no savepoints.
   - Tests: `TestDeeplyNestedTransactionWithBlockAndWrappedCallback`, `TestNestedTransactionWithBlock`, `TestTransactionWithHooks`, `TestTransactionWithSavePoint`
6. **B-SQLTYPE** — 4 tests. SQL type tags such as `type:varchar(50)` (`Unexpected token .. expected a kind name`). The driver could map `varchar(n)`/`char(n)` to `string` cheaply.
   - Tests: `TestBelongsToAssociationUnscoped`, `TestDifferentTypeWithoutDeclaredLength`, `TestHasManyAssociationUnscoped`, `TestSaveWithHooks`
7. **B-ALIAS** — 2 tests. `Table("users as u")` aliases. SurrealQL has no table aliases (`The table 'u' does not exist`).
   - Tests: `TestFindInBatches`, `TestGenericsExecAndUpdate`
8. **B-DDL** — 2 tests. `RenameTable` (`ALTER TABLE .. RENAME TO`) and `CreateView`. SurrealDB has no table rename; views would be `DEFINE TABLE .. AS SELECT`, which has different semantics.
   - Tests: `TestMigrateTable`, `TestMigrateView`
9. **B-SCHEMALESS** — 1 tests. Invalid column names in raw conditions do not error, because a schemaless or unknown field is NONE in SurrealDB.
   - Tests: `TestExceptionsWithInvalidSql`

### D — other / unclear

1. **D** — 4 tests. Unclear without deeper debugging: `FirstOrCreate`/`FirstOrInit` with struct conditions and Attrs/Assign, `Table().Find` into a struct with renamed columns, and an inline map condition containing NULL.
   - Tests: `TestFindOrCreate`, `TestFindOrInitialize`, `TestMapColumns`, `TestSearchWithMap`
2. **D-V4INDEX** — 4 tests. v4.0.2 only. During AutoMigrate, `DEFINE INDEX IF NOT EXISTS ...` (for example on `deleted_at`) stalls until the 30 s context deadline (`context deadline exceeded`). 18 tests take about 30 s each on v4.0.2 and none do on v3.3.2. The likely cause is the v4 index build or wait semantics combined with the driver's fixed 30 s timeout. Needs investigation: it may make AutoMigrate on v4 slow or failing in real apps.
   - Tests: `TestMigrateIndexesWithDynamicTableName`, `TestMigrateSameEmbeddedFieldName`, `TestMigrateWithUniqueIndex`, `TestPropagateUnscoped`


## Suggested order of work

1. **A-SOFTDEL-OR** comes first, though it is not the biggest cause: it silently returns
   soft-deleted rows and updates too many rows. That is a correctness bug in normal app code
   (`Where(a).Or(b)` on any model with `DeletedAt`).
2. **C (uint ids):** the largest single gate, with 121 tests blocked first.
3. The cheap crash fixes: **A-MAP**, **A-EMBED** and **A-SERIALIZER** together are 18 tests and
   12 of the 27 crashes; **A-ERRSEM**'s `CreateInvalidSlice` panic is in the same code.
4. **A-SQLDB:** return the existing database/sql connector from `GetDBConn()`, so that `DB.DB()`
   works. That unblocks PrepareStmt mode and lets apps close the connection.
5. **A-FETCHALL**, **A-NOT**, **A-GROUP**, **A-RAW**, **A-DROPTABLE**, **A-MIGRATOR:** each is a
   small, local SQL-generation fix.
6. Optional but high value, even though it is formally B: translate `LIKE`/`ILIKE` in raw
   conditions (14 tests) and map `varchar(n)`/`char(n)` type tags to `string` (4 tests,
   3 of which crash).

## Notes

- **Fresh database per run.** GORM's `RunMigrations` drops only its own 12 tables, and other test
  tables survive between runs. With a reused database, `TestUseDBInHooks` and
  `TestUpsertWithSave` flipped between runs. `run.sh` therefore uses a new database name each time
  (`KEEP_DB=1` turns that off). With fresh databases the results were the same across two v3.3.2
  runs.
- **v4.0.2 is slower.** 18 tests take about 30 s each on v4.0.2 (D-V4INDEX); a full v4 run takes
  about 10 minutes versus about 1 minute on v3.3.2.
- **Harness adaptations** touch setup only (see `README.md`). Tests that call `DropTable` or
  `DB.DB()` themselves still go through the driver and are counted.
- **Bucket judgement calls.**
  - Raw SQL fragments (`LIKE`, `CASE WHEN`, `? as x`), JOINs, FK constraints, savepoints and SQL
    type names are B. LIKE and `varchar(n)` are noted above as cheap wins anyway.
  - Tests that compare generated SQL text are A when the SurrealQL is semantically wrong or
    empty (OR precedence, missing projection, empty DryRun SQL, uninterpolated Explain), and B
    when the text only differs in dialect (`IS NONE`, unqualified columns).

## Appendix: every failing test

The first failure message comes from the v4.0.2 run; v3.3.2 differs only in the 4 v4-only tests.

| Test | Bucket | Cause | First failure |
|---|---|---|---|
| `TestAlterColumnDataType` | A | A-MIGRATOR | postgres_test.go:252: failed to alter column from string to int, got error surrealdb query: Parse error: Unexpected token ALTER, expected the query to end |
| `TestAssociationEmptyQueryClause` | B | B-JOIN | associations_test.go:338: Failed to migrate, got error: surrealdb query: Parse error: Unexpected token TABLE, expected Eof |
| `TestAssociationMany2ManyAppendMap` | A | A-MAP | associations_test.go:409: append map: failed to unmarshal create result: json: Unmarshal(non-pointer map[string]interface {}) |
| `TestAssociationMany2ManyAppendMap_GenericFile` | A | A-MAP | association_generics_test.go:653: append map: failed to unmarshal create result: json: Unmarshal(non-pointer map[string]interface {}) |
| `TestAssociationMany2ManyReplaceMap` | C | C-UINTID | associations_test.go:14: invalid Languages count before replace, expects: 1 got 0 |
| `TestAssociationNotNullClear` | B | B-FK | associations_test.go:69: No error occurred during clearind not null association |
| `TestAutoMigrateSelfReferential` | B | B-FK | migrate_test.go:139: Failed to find has one constraint between people and managers |
| `TestBelongsToAssociation` | C | C-UINTID | helper_test.go:200: Manager's foreign key should be saved |
| `TestBelongsToAssociationForSlice` | C | C-UINTID | associations_test.go:14: invalid Company count , expects: 3 got 0 |
| `TestBelongsToAssociationUnscoped` | B | B-SQLTYPE | associations_belongs_to_test.go:293: expected 1 parents, got 0 |
| `TestBlockGlobalDelete` | A | A-ERRSEM | delete_test.go:124: should returns missing WHERE clause while deleting error |
| `TestBlockGlobalUpdate` | A | A-ERRSEM | update_test.go:246: should returns missing WHERE clause while updating error, got err <nil> |
| `TestBulkCreatePtrDataWithAssociations` | C | C-UINTID | helper_test.go:139: Account's foreign key should be saved |
| `TestBulkCreateWithAssociations` | C | C-UINTID | helper_test.go:139: Account's foreign key should be saved |
| `TestCallbacksWithErrors` | C | C-UINTID | hooks_test.go:171: An error from before update callbacks happened when update with invalid value |
| `TestClauseAssociationSetCreateWithBelongsTo` | A | A-MAP | panic: reflect: call of reflect.Value.Field on map Value [recovered, repanicked] |
| `TestClauseAssociationSetCreateWithManyToMany` | C | C-UINTID | association_generics_test.go:362: failed to find updated user: record not found |
| `TestClauseAssociationSetCreateWithMultipleAssociations` | A | A-MAP | panic: reflect: call of reflect.Value.Field on map Value [recovered, repanicked] |
| `TestClauseAssociationSetCreateWithOpCreate` | A | A-MAP | panic: reflect: call of reflect.Value.Field on map Value [recovered, repanicked] |
| `TestClauseAssociationSetUpdateAndDelete` | C | C-UINTID | associations_test.go:14: invalid Pets count before update/delete, expects: 1 got 0 |
| `TestClauseAssociationSetUpdateAndDeleteBelongsTo` | C | C-UINTID | associations_test.go:14: invalid Company count before, expects: 1 got 0 |
| `TestClauseAssociationSetUpdateAndDeleteHasOne` | C | C-UINTID | associations_test.go:14: invalid NamedPet count before, expects: 1 got 0 |
| `TestClauseAssociationSetUpdateAndDeleteMany2Many` | C | C-UINTID | associations_test.go:14: invalid Languages count before, expects: 2 got 0 |
| `TestClauseAssociationSetUpdateAndDeleteManyOwnersBelongsTo` | C | C-UINTID | associations_test.go:14: invalid Company count before, expects: 1 got 0 |
| `TestClauseAssociationSetUpdateAndDeleteManyOwnersHasMany` | C | C-UINTID | associations_test.go:14: invalid Pets count before, expects: 1 got 0 |
| `TestClauseAssociationSetUpdateAndDeleteManyOwnersMany2Many` | C | C-UINTID | associations_test.go:14: invalid Languages count before, expects: 2 got 0 |
| `TestClauseAssociationSetUpdateBelongsToCreateValues` | C | C-UINTID | association_generics_test.go:423: failed preload company: record not found |
| `TestClauseAssociationSetUpdateHasManyClear` | C | C-UINTID | associations_test.go:14: invalid Pets count before clear, expects: 2 got 0 |
| `TestClauseAssociationSetUpdateHasOneCreateValues` | C | C-UINTID | association_generics_test.go:937: failed to load user: record not found |
| `TestClauseAssociationSetUpdateHasOneUnlink` | C | C-UINTID | association_generics_test.go:480: load user: record not found |
| `TestClauseAssociationSetUpdateInvalidAssociation` | A | A-ERRSEM | association_generics_test.go:568: expected error for invalid association, got nil |
| `TestClauseAssociationSetUpdateManyToManyClear` | C | C-UINTID | associations_test.go:14: invalid Languages count before clear, expects: 2 got 0 |
| `TestClauseAssociationSetUpdateManyToManyCreateWithSet` | C | C-UINTID | associations_test.go:14: invalid Languages count after create language, expects: 1 got 0 |
| `TestClauseAssociationSetUpdateManyToManyUnlink` | C | C-UINTID | associations_test.go:14: invalid Languages count before unlink, expects: 2 got 0 |
| `TestClauseAssociationSetUpdateMixedFieldAndAssociation` | C | C-UINTID | association_generics_test.go:447: expected 1 row affected for field update, got 0 |
| `TestClauseAssociationSetUpdateMultipleOwners` | A | A-MAP | panic: reflect: call of reflect.Value.Field on map Value [recovered, repanicked] |
| `TestClauseAssociationSetUpdatePolymorphicCreate` | C | C-UINTID | associations_test.go:14: invalid Toys count after create toy, expects: 1 got 0 |
| `TestClauseAssociationSetUpdatePolymorphicTools` | C | C-UINTID | associations_test.go:14: invalid Tools count after create tool, expects: 1 got 0 |
| `TestClauseAssociationSetUpdateWithMultipleAssociations` | C | C-UINTID | associations_test.go:14: invalid Pets count before update, expects: 1 got 0 |
| `TestClauseAssociationSetUpdateWithOpCreate` | C | C-UINTID | associations_test.go:14: invalid Pets count before update, expects: 1 got 0 |
| `TestClauseAssociationSetUpdateWithOpCreateValues` | C | C-UINTID | association_generics_test.go:312: failed to find updated user: record not found |
| `TestClauseAssociationSetUpdateWithOpUnlink` | C | C-UINTID | associations_test.go:14: invalid Pets count before unlink, expects: 2 got 0 |
| `TestCombineStringConditions` | A | A-SOFTDEL-OR | sql_builder_test.go:267: invalid sql generated, got SELECT * FROM users WHERE (a = $p1 or b = $p2) AND (deleted_at IS NULL OR deleted_at IS NONE) |
| `TestCompositePrimaryKeysAssociations` | C | C-UINTID | multi_primary_keys_test.go:455: failed to preload, got error record not found |
| `TestConcurrentMany2ManyAssociation` | A | A-FETCHALL | utils.go:49: /home/dailaim/.cache/sgorm-conformance/conformance/gorm/associations_many2many_test.go:393: expect: <nil>, got surrealdb query: Parse error: Unexpe |
| `TestCount` | A | A-SOFTDEL-OR | count_test.go:80: Error happened when count with group, but got surrealdb query: Parse error: Missing group idiom id in statement selection |
| `TestCountWithGroup` | A | A-GROUP | count_test.go:24: Count should work, but got err surrealdb query: Parse error: Missing group idiom name in statement selection |
| `TestCreate` | C | C-UINTID | create_test.go:26: user's primary key should has value after create, got : 0 |
| `TestCreateEmptySlice` | A | A-ERRSEM | create_test.go:371: no data should be created, got <nil> |
| `TestCreateFromMap` | A | A-MAP | panic: reflect: call of reflect.Value.Field on map Value [recovered, repanicked] |
| `TestCreateFromMapWithTable` | A | A-MAP | create_test.go:739: failed to create data from map with table, got error: failed to unmarshal create result: json: Unmarshal(non-pointer map[string]interface {} |
| `TestCreateFromSubQuery` | A | A-DRYRUN | create_test.go:542: invalid insert SQL, got  |
| `TestCreateInBatches` | C | C-UINTID | create_test.go:79: failed to fill user's ID, got 0 |
| `TestCreateInBatchesWithDefaultSize` | C | C-UINTID | create_test.go:108: failed to fill user's ID, got 0 |
| `TestCreateInvalidSlice` | A | A-ERRSEM | panic: reflect: call of reflect.Value.Field on zero Value [recovered, repanicked] |
| `TestCreateOnConflictWithDefaultNull` | A | A-PK | utils.go:49: /home/dailaim/.cache/sgorm-conformance/conformance/gorm/create_test.go:610: expect: <nil>, got surrealdb query: Parse error: Unexpected token TABLE |
| `TestCreateWithAssociations` | C | C-UINTID | helper_test.go:139: Account's foreign key should be saved |
| `TestCreateWithAutoIncrementCompositeKey` | A | A-DROPTABLE | create_test.go:578: failed to migrate, got error surrealdb query: Parse error: Unexpected token TABLE, expected Eof |
| `TestCreateWithExistingTimestamp` | A | A-TIME | utils.go:37: /home/dailaim/.cache/sgorm-conformance/conformance/gorm/create_test.go:405: expect: 2016-01-01 00:00:00 -0500 -05, got 0001-01-01 00:00:00 +0000 UT |
| `TestCreateWithNowFuncOverride` | A | A-TIME | utils.go:37: /home/dailaim/.cache/sgorm-conformance/conformance/gorm/create_test.go:421: expect: 2016-01-01 00:00:00 -0500 -05, got 2026-12-22 21:53:01.57983544 |
| `TestCustomizeField` | C | C-UINTID | customize_field_test.go:116: invalid result: tests_test.CustomizeFieldStruct{Model:gorm.Model{ID:0x0, CreatedAt:time.Date(2026, time.December, 22, 21, 53, 1, 64 |
| `TestCustomizedTypePrimaryKey` | A | A-PK | query_test.go:966: No error should returns, but got record not found |
| `TestDeeplyNestedTransactionWithBlockAndWrappedCallback` | B | B-SAVEPOINT | transaction_test.go:349: Should find saved record |
| `TestDefaultValue` | A | A-DEFAULT | default_value_test.go:30: Failed to create data with default value, got error: surrealdb create: Couldn't coerce value for field age of harumphs:n70msthtrpk40q9 |
| `TestDelete` | C | C-UINTID | delete_test.go:21: user's primary key should has value after create, got : 0 |
| `TestDeleteAssociationsWithUnscoped` | C | C-UINTID | delete_test.go:169: user's Company expects: 1, got 0 |
| `TestDeleteSliceWithAssociations` | C | C-UINTID | delete_test.go:198: user's Pets expects: 10, got 0 |
| `TestDeleteWithAssociations` | C | C-UINTID | delete_test.go:145: user's Account expects: 1, got 0 |
| `TestDeleteWithTable` | C | C-UINTID | delete_test.go:91: failed to find record, got error record not found |
| `TestDeletedAtOneOr` | A | A-SOFTDEL-OR | soft_delete_test.go:99: invalid sql generated, got SELECT * FROM users WHERE (deleted_at IS NULL OR deleted_at IS NONE) OR id = $p1 |
| `TestDifferentTypeWithoutDeclaredLength` | B | B-SQLTYPE | panic: runtime error: invalid memory address or nil pointer dereference [recovered, repanicked] |
| `TestDistinct` | B | B-LIKE | utils.go:85: string expects length: 5, got 0 (expects: [distinct distinct distinct distinct-2 distinct-3], got []) |
| `TestDryRun` | A | A-DRYRUN | sql_builder_test.go:162: Failed to generate sql, got  |
| `TestDuplicateMany2ManyAssociation` | C | C-UINTID | utils.go:49: /home/dailaim/.cache/sgorm-conformance/conformance/gorm/associations_many2many_test.go:351: expect: record not found, got <nil> |
| `TestEmbedPreload` | A | A-FETCHALL | utils.go:40: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: "a1", got "" |
| `TestEmbeddedPointerTypeStruct` | A | A-EMBED | panic: reflect: Field index out of range [recovered, repanicked] |
| `TestEmbeddedScanValuer` | A | A-VALUER | embedded_struct_test.go:234: Failed to create got error surrealdb create: Couldn't coerce value for field content of hn_posts:h2m3fwvphhz65p87yldf: Expected non |
| `TestEmbeddedStruct` | A | A-EMBED | panic: reflect: Field index out of range [recovered, repanicked] |
| `TestEmbeddedTagSetting` | A | A-EMBED | embedded_struct_test.go:282: embedded struct's primary field should be rewritten |
| `TestExceptionsWithInvalidSql` | B | B-SCHEMALESS | main_test.go:21: Should got error with invalid SQL |
| `TestExplainSQL` | A | A-DRYRUN | sql_builder_test.go:202: Failed to generate sql, got UPDATE users SET age=$p1,updated_at=$p2 WHERE id = $p3 AND users.deleted_at IS NULL |
| `TestFailedToSaveAssociationShouldRollback` | C | C-UINTID | hooks_test.go:494: should got failed to save, but error is nil |
| `TestFillSmallerStruct` | C | C-UINTID | query_test.go:440: Failed to query smaller user, got error record not found |
| `TestFillSmallerStructWithAllFields` | A | A-SELECT | query_test.go:491: SQL should include selected names, but got SELECT * FROM users WHERE users.id = $p1 AND (deleted_at IS NULL OR deleted_at IS NONE) |
| `TestFind` | A | A-MAP | panic: reflect: call of reflect.Value.Type on zero Value [recovered, repanicked] |
| `TestFindInBatches` | B | B-ALIAS | query_test.go:306: Failed to batch find, got error surrealdb query: The table 'u' does not exist (query: SELECT * FROM u WHERE name = $p1 AND (deleted_at IS NUL |
| `TestFindInBatchesWithOffsetLimit` | C | C-UINTID | query_test.go:347: Failed to batch find, got error primary key required, rows affected: 2 |
| `TestFindOrCreate` | D | D | upsert_test.go:301: user should be created with search value |
| `TestFindOrInitialize` | D | D | upsert_test.go:280: user should be found and not initialized by Attrs |
| `TestForeignKeyConstraints` | B | B-FK | associations_test.go:101: failed to find profile, got error: record not found |
| `TestForeignKeyConstraintsBelongsTo` | B | B-FK | associations_test.go:158: failed to find profile, got error: record not found |
| `TestFromWithJoins` | B | B-JOIN | sql_builder_test.go:352: The second join condition is over written instead of combining |
| `TestFullSaveAssociations` | C | C-UINTID | associations_test.go:203: Failed to query saved coupon |
| `TestGORMValuer` | A | A-DRYRUN | scanner_valuer_test.go:342: Failed to generate sql, got  |
| `TestGenericsCreate` | C | C-UINTID | generics_test.go:31: no primary key found for {{0 2026-12-22 21:53:01.812623204 +0000 UTC 2026-12-22 21:53:01.812623204 +0000 UTC {0001-01-01 00:00:00 +0000 UTC |
| `TestGenericsCreateInBatches` | C | C-UINTID | generics_test.go:118: no primary key found for {{0 2026-12-22 16:53:01.813633887 -0500 -05 m=+0.727563220 2026-12-22 16:53:01.813633887 -0500 -05 m=+0.727563220 |
| `TestGenericsDelete` | C | C-UINTID | generics_test.go:285: expected 1 row deleted, got 0 |
| `TestGenericsDistinct` | B | B-LIKE | generics_test.go:723: Distinct Find failed: surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestGenericsExecAndUpdate` | B | B-ALIAS | generics_test.go:161: failed to find user, got error: surrealdb query: The table 'u' does not exist (query: SELECT * FROM u WHERE name = $p1 AND (deleted_at IS  |
| `TestGenericsFindInBatches` | B | B-LIKE | generics_test.go:318: FindInBatches failed: surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestGenericsGroupHaving` | B | B-LIKE | generics_test.go:813: Group+Having Find failed: surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestGenericsJoins` | B | B-JOIN | generics_test.go:380: Joins expected GenericsJoins, got {Model:{ID:0 CreatedAt:2026-12-22 21:53:01.813633887 +0000 UTC UpdatedAt:2026-12-22 21:53:01.813633887 + |
| `TestGenericsNestedJoins` | B | B-JOIN | generics_test.go:505: Failed to load join users, got: 0, expect: 2 |
| `TestGenericsNestedPreloads` | C | C-UINTID | generics_test.go:677: failed to nested preload user |
| `TestGenericsPreloads` | C | C-UINTID | generics_test.go:554: Preload expected GenericsPreloads_1, got {Model:{ID:0 CreatedAt:2026-12-22 21:53:01.834203835 +0000 UTC UpdatedAt:2026-12-22 21:53:01.8342 |
| `TestGenericsReuse` | B | B-LIKE | generics_test.go:924: failed to find user, got error: surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestGenericsRow` | A | A-ROW | generics_test.go:203: rawSQLUserRow scan failed: sql: no rows in result set |
| `TestGenericsScanUUID` | C | C-UINTID | panic: runtime error: index out of range [0] with length 0 [recovered, repanicked] |
| `TestGenericsScopes` | C | C-UINTID | generics_test.go:349: expected 2 results, got 0 |
| `TestGenericsSetCreate` | A | A-MAP | panic: reflect: call of reflect.Value.Field on map Value [recovered, repanicked] |
| `TestGenericsSetUpdate` | C | C-UINTID | generics_test.go:787: expected 1 row affected, got 0 |
| `TestGenericsSubQuery` | B | B-LIKE | generics_test.go:838: got error: surrealdb query: Parse error: Unexpected token an identifier expected delimiter ) |
| `TestGenericsToSQL` | A | A-DRYRUN | generics_test.go:985: ToSQL: got wrong sql with Generics API SELECT * FROM users WHERE deleted_at IS NULL OR deleted_at IS NONE LIMIT $p1 |
| `TestGenericsUpsert` | A | A-PK | generics_test.go:872: should only find only 1 languages, but got [{Code:upsert Name:Upsert} {Code:upsert Name:Upsert}] |
| `TestGenericsWithResult` | C | C-UINTID | generics_test.go:903: failed to get affected rows, got 0, should be 2 |
| `TestGenericsWithTransaction` | B | B-LIKE | generics_test.go:958: Count failed: surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestGroupBy` | A | A-GROUP | group_by_test.go:47: no error should happen, but got sql: no rows in result set |
| `TestHasManyAssociation` | C | C-UINTID | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 21:53:01.299317814 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestHasManyAssociationForSlice` | C | C-UINTID | associations_test.go:14: invalid Pets count , expects: 6 got 0 |
| `TestHasManyAssociationReplaceWithStructValue` | A | A-ERRSEM | associations_has_many_test.go:566: expected association error to be not nil |
| `TestHasManyAssociationUnscoped` | B | B-SQLTYPE | panic: runtime error: index out of range [0] with length 0 [recovered, repanicked] |
| `TestHasOneAssociation` | C | C-UINTID | helper_test.go:139: Account's foreign key should be saved |
| `TestHasOneAssociationForSlice` | C | C-UINTID | associations_test.go:14: invalid Account count , expects: 2 got 0 |
| `TestHasOneAssociationWithSelect` | C | C-UINTID | associations_test.go:14: invalid Account count , expects: 1 got 0 |
| `TestInlineCondDelete` | C | C-UINTID | delete_test.go:112: User can't be found after delete |
| `TestInnerJoins` | B | B-JOIN | utils.go:40: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: "inner-joins-1_account", got "" |
| `TestInvalidValuer` | A | A-VALUER | scanner_valuer_test.go:129: Should got no error when creating data, but got surrealdb create: Couldn't coerce value for field example_struct of scanner_valuer_s |
| `TestJoinArgsWithDB` | B | B-JOIN | panic: runtime error: invalid memory address or nil pointer dereference [recovered, repanicked] |
| `TestJoinConds` | B | B-JOIN | joins_test.go:68: should find two users using left join, but got 1 |
| `TestJoinCount` | B | B-JOIN | joins_test.go:196: Failed, got error: record not found |
| `TestJoinOn` | B | B-JOIN | panic: runtime error: invalid memory address or nil pointer dereference [recovered, repanicked] |
| `TestJoinWithOmit` | B | B-JOIN | joins_test.go:174: Should find all two pets with Join omit and should not find user's name, got [0x1b552d530c40] |
| `TestJoinWithSameColumnName` | B | B-JOIN | joins_test.go:284: wrong user id in pet |
| `TestJoinWithSoftDeleted` | B | B-JOIN | joins_test.go:215: joins NamedPet and Account should not empty:{{0 0001-01-01 00:00:00 +0000 UTC 0001-01-01 00:00:00 +0000 UTC {0001-01-01 00:00:00 +0000 UTC fa |
| `TestJoins` | B | B-JOIN | utils.go:40: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: "joins-1_account", got "" |
| `TestJoinsForSlice` | B | B-JOIN | joins_test.go:45: Failed to load join users, got: 0, expect: 3 |
| `TestJoinsPreload_Issue7013_RelationEmpty` | B | B-JOIN | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 21:56:32.102614669 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestJoinsWithSelect` | B | B-JOIN | joins_test.go:159: Should find all two pets with Join select, got [] |
| `TestMany2ManyAssociation` | C | C-UINTID | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 21:53:01.344096306 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestMany2ManyAssociationForSlice` | C | C-UINTID | associations_test.go:14: invalid Languages count , expects: 6 got 0 |
| `TestMany2ManyDuplicateBelongsToAssociation` | C | C-UINTID | utils.go:49: /home/dailaim/.cache/sgorm-conformance/conformance/gorm/associations_many2many_test.go:418: expect: record not found, got <nil> |
| `TestMany2ManyOmitAssociations` | B | B-FK |  |
| `TestManyToManyPreloadForNestedPointer` | C | C-UINTID | panic: runtime error: invalid memory address or nil pointer dereference [recovered, repanicked] |
| `TestManyToManyPreloadForPointer` | C | C-UINTID | preload_suits_test.go:1245: got {"ID":0,"Value":"Bob","Level1s":null}; want {"ID":0,"Value":"Bob","Level1s":[{"ID":0,"Value":"ru"},{"ID":0,"Value":"en"}]} |
| `TestManyToManyPreloadWithMultiPrimaryKeys` | C | C-UINTID | preload_suits_test.go:746: got {"ID":0,"LanguageCode":"ru","Value":"Bob","Level1s":null}; want {"ID":0,"LanguageCode":"ru","Value":"Bob","Level1s":[{"ID":0,"Lan |
| `TestManyToManyWithCustomizedForeignKeys` | C | C-UINTID | multi_primary_keys_test.go:187: Blog should has three tags after Append |
| `TestManyToManyWithCustomizedForeignKeys2` | C | C-UINTID | multi_primary_keys_test.go:312: Blog should has three tags after Append |
| `TestManyToManyWithMultiPrimaryKeys` | C | C-UINTID | multi_primary_keys_test.go:82: Blog should has 3 tags after Append, got 0 |
| `TestMapColumns` | D | D | query_test.go:890: Expected res.Nickname to be MapColumnsUser, but got  |
| `TestMergeNestedPreloadWithNestedJoin` | B | B-JOIN | preload_test.go:432: failed to preload and find users: surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestMigrate` | A | A-MIGRATOR | migrate_test.go:33: Failed to drop table, got error surrealdb query: Parse error: Unexpected token TABLE, expected Eof |
| `TestMigrateAutoIncrement` | C | C-UINTID | utils.go:40: /home/dailaim/.cache/sgorm-conformance/conformance/gorm/migrate_test.go:1061: expect: 1, got 0 |
| `TestMigrateColumnOrder` | A | A-MIGRATOR | migrate_test.go:927: column's number not match struct and ddl, 36 != 0 |
| `TestMigrateColumns` | A | A-MIGRATOR | migrate_test.go:682: Failed to migrate, got define index idx_column_structs_deleted_at on column_structs: surrealdb query: context deadline exceeded (query: DEF |
| `TestMigrateConstraint` | B | B-FK | migrate_test.go:813: failed to drop constraint Account, got error surrealdb query: Parse error: Unexpected token an identifier, expected COMMENT, CHANGEFEED or  |
| `TestMigrateDonotAlterColumn` | A | A-DROPTABLE | utils.go:49: /home/dailaim/.cache/sgorm-conformance/conformance/gorm/migrate_test.go:1485: expect: <nil>, got surrealdb query: Parse error: Unexpected token TAB |
| `TestMigrateIgnoreRelations` | A | A-MIGRATOR | migrate_test.go:1705: RelationModel1 should not be migrated |
| `TestMigrateIndexes` | A | A-MIGRATOR | migrate_test.go:485: Failed to drop index for user's name, got err surrealdb query: Parse error: Unexpected token INDEX, expected Eof |
| `TestMigrateIndexesWithDynamicTableName` | D | D-V4INDEX | migrate_test.go:841: AutoMigrate create table error: &fmt.wrapError{msg:"define index idx_dynamic_users_deleted_at on dynamic_users: surrealdb query: context de |
| `TestMigrateSameEmbeddedFieldName` | D | D-V4INDEX | utils.go:49: /home/dailaim/.cache/sgorm-conformance/conformance/gorm/migrate_test.go:1518: expect: define index idx_game_users_deleted_at on game_users: surreal |
| `TestMigrateTable` | B | B-DDL | migrate_test.go:442: Failed to rename table, got error surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestMigrateView` | B | B-DDL | migrate_test.go:1749: Failed to crate view, got surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestMigrateWithColumnComment` | A | A-DROPTABLE | migrate_test.go:366: Failed to drop table, got error surrealdb query: Parse error: Unexpected token TABLE, expected Eof |
| `TestMigrateWithDefaultValue` | A | A-MIGRATOR | panic: runtime error: invalid memory address or nil pointer dereference [recovered, repanicked] |
| `TestMigrateWithUniqueIndex` | D | D-V4INDEX | migrate_test.go:403: failed to migrate, got define index idx_name on user_with_unique_indices: surrealdb query: context deadline exceeded (query: DEFINE INDEX I |
| `TestMigrateWithUniqueIndexAndUnique` | A | A-MIGRATOR | migrate_test.go:2042: failed to drop table, got error: surrealdb query: Parse error: Unexpected token TABLE, expected Eof |
| `TestNamedArg` | A | A-RAW | named_argument_test.go:43: failed to update with named arg |
| `TestNamedPolymorphic` | C | C-UINTID | named_polymorphic_test.go:27: Hamster's preferred toy failed to preload |
| `TestNestedJoins` | B | B-JOIN | joins_test.go:376: Failed to load join users, got: 0, expect: 2 |
| `TestNestedManyToManyPreload` | C | C-UINTID | preload_suits_test.go:942: got {"ID":0,"Value":"Level3","Level2s":null}; want {"ID":0,"Value":"Level3","Level2s":[{"ID":0,"Value":"Bob","Level1s":[{"ID":0,"Valu |
| `TestNestedManyToManyPreload2` | C | C-UINTID | preload_suits_test.go:997: got {"ID":0,"Value":"Level3","Level2ID":{"Int64":0,"Valid":false},"Level2":null}; want {"ID":0,"Value":"Level3","Level2ID":{"Int64":0 |
| `TestNestedManyToManyPreload3` | C | C-UINTID | preload_suits_test.go:1073: got [{"ID":0,"Value":"","Level2ID":{"Int64":0,"Valid":false},"Level2":null},{"ID":0,"Value":"Level3-1","Level2ID":{"Int64":0,"Valid" |
| `TestNestedManyToManyPreload3ForStruct` | C | C-UINTID | preload_suits_test.go:1146: got [{"ID":0,"Value":"","Level2ID":{"Int64":0,"Valid":false},"Level2":{"ID":0,"Value":"","Level1s":null}},{"ID":0,"Value":"Level3-3" |
| `TestNestedPreload` | A | A-FETCHALL | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 22:00:02.734282314 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestNestedPreload1` | C | C-UINTID | preload_suits_test.go:53: got {"ID":0,"Name":"","Level2":{"ID":0,"Level1":{"ID":0,"Value":"","Level2ID":0},"Level3ID":0}}; want {"ID":0,"Name":"","Level2":{"ID" |
| `TestNestedPreload10` | C | C-UINTID | preload_suits_test.go:580: got [{"ID":0,"Value":"bar 2"},{"ID":0,"Value":"bar"}]; want [{"ID":0,"Value":"bar","LevelA3s":[{"ID":0,"Value":"qux","LevelA1ID":{"In |
| `TestNestedPreload11` | A | A-VALUER | preload_suits_test.go:620: surrealdb create: Couldn't coerce value for field level_b1_id of level_b3:luwoq55lkf2rwafzucsy: Expected none / int but found { Int64 |
| `TestNestedPreload12` | C | C-UINTID | preload_suits_test.go:690: got [{"ID":0,"Value":"c3-2","LevelC2ID":0,"LevelC2":{"ID":0,"Value":"","LevelC1":{"ID":0,"Value":"","LevelC2ID":0}}},{"ID":0,"Value": |
| `TestNestedPreload2` | C | C-UINTID | preload_suits_test.go:109: got {"ID":0,"Name":"","Level2s":null}; want {"ID":0,"Name":"","Level2s":[{"ID":0,"Level1s":[{"ID":0,"Value":"value1","Level2ID":0},{" |
| `TestNestedPreload3` | C | C-UINTID | preload_suits_test.go:152: got {"Name":"","ID":0,"Level2s":null}; want {"Name":"","ID":0,"Level2s":[{"ID":0,"Level1":{"ID":0,"Value":"value1","Level2ID":0},"Lev |
| `TestNestedPreload4` | C | C-UINTID | preload_suits_test.go:197: got {"ID":0,"Name":"","Level2":{"ID":0,"Level1s":null,"Level3ID":0}}; want {"ID":0,"Name":"","Level2":{"ID":0,"Level1s":[{"ID":0,"Val |
| `TestNestedPreload5` | C | C-UINTID | preload_suits_test.go:241: got [{"ID":0,"Name":"","Level2":{"ID":0,"Level1":{"ID":0,"Value":"","Level2ID":0},"Level3ID":0}},{"ID":0,"Name":"","Level2":{"ID":0," |
| `TestNestedPreload6` | C | C-UINTID | preload_suits_test.go:313: got [{"ID":0,"Name":"","Level2s":null},{"ID":0,"Name":"","Level2s":null},{"ID":0,"Name":"","Level2s":null},{"ID":0,"Name":"","Level2s |
| `TestNestedPreload7` | C | C-UINTID | preload_suits_test.go:367: got [{"ID":0,"Name":"","Level2s":null},{"ID":0,"Name":"","Level2s":null},{"ID":0,"Name":"","Level2s":null},{"ID":0,"Name":"","Level2s |
| `TestNestedPreload8` | C | C-UINTID | preload_suits_test.go:424: got [{"ID":0,"Name":"","Level2":{"ID":0,"Level1s":null,"Level3ID":0}},{"ID":0,"Name":"","Level2":{"ID":0,"Level1s":null,"Level3ID":0} |
| `TestNestedPreload9` | C | C-UINTID | preload_suits_test.go:518: got [{"ID":0,"Name":"","Level2":{"ID":0,"Level1s":null,"Level3ID":0},"Level2_1":{"ID":0,"Level3ID":0}},{"ID":0,"Name":"","Level2":{"I |
| `TestNestedPreloadWithConds` | C | C-UINTID | panic: runtime error: slice bounds out of range [:2] with capacity 0 [recovered, repanicked] |
| `TestNestedPreloadWithNestedJoin` | B | B-JOIN | preload_test.go:367: failed to find value, got err: record not found |
| `TestNestedPreloadWithPointerJoin` | B | B-JOIN | utils.go:49: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: &{ID:0 Join:{ID:0 Value:j1 Preload:{ID:0 Value:p1 JoinID:0} NestedID:0} ValueID:0}, got <n |
| `TestNestedPreloadWithUnscoped` | A | A-FETCHALL | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 22:00:02.749788727 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestNestedTransactionWithBlock` | B | B-SAVEPOINT | transaction_test.go:277: nested transaction returns error: unsupported driver; unsupported driver |
| `TestNilPointerSlice` | C | C-UINTID | preload_suits_test.go:1338: got 3 items, expected 2 |
| `TestNonStdPrimaryKeyAndDefaultValues` | A | A-PK | non_std_test.go:59: Update a filed to blank with a default value should occur. But got galeone |
| `TestNot` | A | A-NOT | query_test.go:550: Build NOT condition, but got SELECT * FROM users WHERE deleted_at IS NULL OR deleted_at IS NONE ORDER BY users.id LIMIT $p1 |
| `TestNotWithAllFields` | A | A-NOT | query_test.go:577: Build NOT condition, but got SELECT * FROM users WHERE users.name <> $p1 AND (deleted_at IS NULL OR deleted_at IS NONE) |
| `TestOffset` | B | B-LIKE | query_test.go:1105: Offset should work |
| `TestOmit` | A | A-SELECT | query_test.go:846: Should not have ID because only selected name, 0 |
| `TestOmitWithAllFields` | A | A-SELECT | query_test.go:861: Should not have ID because only selected name, 0 |
| `TestOmitWithCreate` | A | A-FETCHALL | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 21:53:01.590933414 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestOmitWithUpdate` | C | C-UINTID | utils.go:40: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 0x32, got 0x0 |
| `TestOmitWithUpdateColumn` | C | C-UINTID | update_test.go:516: Should only update users with name column |
| `TestOmitWithUpdateWithMap` | C | C-UINTID | utils.go:40: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 0x32, got 0x0 |
| `TestOr` | A | A-SOFTDEL-OR | query_test.go:622: Build OR condition, but got SELECT count(*) FROM users WHERE (deleted_at IS NULL OR deleted_at IS NONE) OR role = $p1 |
| `TestOrWithAllFields` | A | A-SOFTDEL-OR | query_test.go:673: Build OR condition, but got SELECT * FROM users WHERE role = $p1 OR role = $p2 AND (deleted_at IS NULL OR deleted_at IS NONE) |
| `TestOrder` | B | B-SQLTEXT | query_test.go:1023: Build Order condition, but got SELECT * FROM users WHERE deleted_at IS NULL OR deleted_at IS NONE |
| `TestOrderWithAllFields` | B | B-SQLTEXT | query_test.go:1058: Build Order condition, but got SELECT * FROM users WHERE deleted_at IS NULL OR deleted_at IS NONE ORDER BY users.age desc, users.name |
| `TestOverrideJoinTable` | B | B-JOIN | joins_table_test.go:48: Failed to find address, got error surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestPluck` | B | B-LIKE | query_test.go:710: got error when pluck name: surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestPluckWithSelect` | B | B-LIKE | query_test.go:911: got error when pluck user_age: surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestPolymorphicHasManyAssociation` | C | C-UINTID | helper_test.go:186: toys's OwnerType, expect: users, got  |
| `TestPolymorphicHasManyAssociationForSlice` | C | C-UINTID | associations_test.go:14: invalid Toys count , expects: 6 got 0 |
| `TestPolymorphicHasOne` | C | C-UINTID | helper_test.go:108: toys's OwnerType, expect: pets, got  |
| `TestPolymorphicHasOneAssociation` | C | C-UINTID | helper_test.go:108: toys's OwnerType, expect: pets, got  |
| `TestPolymorphicHasOneAssociationForSlice` | C | C-UINTID | associations_test.go:14: invalid Toy count , expects: 2 got 0 |
| `TestPrefixedPreloadDuplication` | C | C-UINTID | panic: runtime error: invalid memory address or nil pointer dereference [recovered, repanicked] |
| `TestPreloadEmptyData` | C | C-UINTID | preload_test.go:226: json marshal is not empty slice, got {"ID":0,"CreatedAt":"2026-12-22T22:00:02.744208589Z","UpdatedAt":"2026-12-22T22:00:02.744208589Z","Del |
| `TestPreloadManyToManyCallbacks` | C | C-UINTID | preload_suits_test.go:1513: Wanted callback to be called 3 times but got 1 |
| `TestPreloadWithAssociations` | A | A-FETCHALL | helper_test.go:139: Account's foreign key should be saved |
| `TestPreloadWithConds` | C | C-UINTID | panic: runtime error: slice bounds out of range [:2] with capacity 0 [recovered, repanicked] |
| `TestPreloadWithDiffModel` | A | A-EMBED | panic: reflect: call of reflect.Value.Field on string Value [recovered, repanicked] |
| `TestPreparedStmtClose` | A | A-SQLDB | prepared_stmt_test.go:218: prepared stmt can not be empty |
| `TestPreparedStmtConcurrentClose` | A | A-SQLDB | prepared_stmt_test.go:248: failed to open test connection due to invalid db |
| `TestPreparedStmtDeadlock` | A | A-SQLDB | panic: runtime error: invalid memory address or nil pointer dereference [recovered, repanicked] |
| `TestPreparedStmtFromTransaction` | A | A-SQLDB | prepared_stmt_test.go:66: Failed to start transaction, got error invalid transaction |
| `TestPreparedStmtLruFromTransaction` | A | A-SQLDB | prepared_stmt_test.go:104: Failed to start transaction, got error invalid transaction |
| `TestPropagateUnscoped` | D | D-V4INDEX | hooks_test.go:609: unscoped did not propagate |
| `TestQueryError` | A | A-ERRSEM | utils.go:49: /home/dailaim/.cache/sgorm-conformance/conformance/gorm/query_test.go:1453: expect: model value required, got <nil> |
| `TestQueryRaw` | A | A-RAW | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 17:02:04.254807196 -0500 -05 m=+543.168736519, got 0001-01-01 00:00:00 +0000 UT |
| `TestQueryResetNullValue` | A | A-DEFAULT | query_test.go:1425: failed to create:surrealdb create: Couldn't coerce value for field flag of query_reset_null_values:f7o1xclg0zej74y9lej2: Expected none / boo |
| `TestQueryScannerWithSingleColumn` | B | B-LIKE | query_test.go:1351: Failed, got error: surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestQueryWithTableAndConditions` | B | B-SQLTEXT | query_test.go:1315: invalid query SQL, got SELECT * FROM user WHERE user.name = $p1 AND (deleted_at IS NULL OR deleted_at IS NONE) |
| `TestQueryWithTableAndConditionsAndAllFields` | B | B-SQLTEXT | query_test.go:1325: invalid query SQL, got SELECT * FROM user WHERE user.name = $p1 AND (deleted_at IS NULL OR deleted_at IS NONE) |
| `TestRaw` | A | A-RAW | sql_builder_test.go:109: Invalid age, got 0 |
| `TestReturningWithNullToZeroValues` | C | C-UINTID | gorm_test.go:39: ID expects : not equal 0, got 0 |
| `TestRow` | A | A-ROW | sql_builder_test.go:24: Failed to scan age, got sql: no rows in result set |
| `TestRows` | A | A-ROW | sql_builder_test.go:68: Should found two records |
| `TestRunCallbacks` | C | C-UINTID | hooks_test.go:110: After callbacks values are not saved, [1 1 0 1 1 0 0 0 0] |
| `TestSave` | A | A-UPDATE | update_test.go:662: user's updated at should be changed, expects: 2026-12-22 22:02:10.540212305 +0000 UTC, got: 2026-12-22 22:02:10.540212305 +0000 UTC |
| `TestSaveHasManyCircularReference` | C | C-UINTID | associations_test.go:266: circular reference children save not equal children:[0x1b552d5d9280] parent.Children:[0x1b552d5d8d80 0x1b552d5d8e00] |
| `TestSaveWithHooks` | B | B-SQLTYPE | panic: runtime error: invalid memory address or nil pointer dereference [recovered, repanicked] |
| `TestScan` | A | A-ROW | scan_test.go:34: Scan into struct should work, got tests_test.result{ID:0x0, Name:"", Age:0}, should tests.User{Model:gorm.Model{ID:0x0, CreatedAt:time.Date(202 |
| `TestScanNullValue` | A | A-DEFAULT | query_test.go:1284: failed to update column age for struct, got error surrealdb query: Couldn't coerce value for field age of users:0bpw84ivz4q4iwdcts67: Expect |
| `TestScanRows` | A | A-ROW | scan_test.go:152: Should find expected results, got [] |
| `TestScanRowsNullValuesScanToFieldDefault` | A | A-ROW | scan_test.go:260: Should find zero values in struct fields, got {BoolField:true IntField:1 Int8Field:1 Int16Field:1 Int32Field:1 Int64Field:1 UIntField:1 UInt8F |
| `TestScanToEmbedded` | A | A-ROW | scan_test.go:291: Failed, expected not nil, got person nil |
| `TestScannerValuer` | A | A-VALUER | scanner_valuer_test.go:24: no error should happen when migrate scanner, valuer struct, got error define index idx_scanner_valuer_structs_deleted_at on scanner_v |
| `TestScannerValuerWithFirstOrCreate` | A | A-VALUER | scanner_valuer_test.go:86: RowsAffected should be 1 after create some record |
| `TestSearchWithMap` | D | D | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 17:00:03.976627733 -0500 -05 m=+422.890557066, got 0001-01-01 00:00:00 +0000 UT |
| `TestSearchWithStruct` | B | B-SQLTEXT | query_test.go:1167: invalid query SQL, got SELECT * FROM users WHERE users.name = $p1 AND (deleted_at IS NULL OR deleted_at IS NONE) |
| `TestSelect` | A | A-SELECT | query_test.go:804: Build Select with strings, but got SELECT * FROM users WHERE deleted_at IS NULL OR deleted_at IS NONE |
| `TestSelectWithCreate` | C | C-UINTID | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 21:53:01.587664669 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestSelectWithUpdate` | C | C-UINTID | utils.go:40: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: "select_update_new", got "" |
| `TestSelectWithUpdateColumn` | A | A-UPDATE | update_test.go:494: UpdatedAt should be changed |
| `TestSelectWithUpdateWithMap` | C | C-UINTID | utils.go:40: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: "select_update_map_new_account", got "" |
| `TestSelectWithVariables` | B | B-SQLTEXT | query_test.go:926: Should have returned at least one row |
| `TestSerializer` | A | A-SERIALIZER | runtime: goroutine stack exceeds 1000000000-byte limit |
| `TestSerializerAssignFirstOrCreate` | A | A-SERIALIZER | runtime: goroutine stack exceeds 1000000000-byte limit |
| `TestSerializerWithAnyType` | A | A-SERIALIZER | serializer_test.go:241: failed to migrate ProductWithAny, got error define index idx_product_with_anies_deleted_at on product_with_anies: surrealdb query: conte |
| `TestSerializerZeroValue` | A | A-SERIALIZER | serializer_test.go:156: no error should happen when migrate scanner, valuer struct, got error define index idx_serializer_structs_deleted_at on serializer_struc |
| `TestSetColumn` | C | C-UINTID | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 21:54:31.942968717 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestSingleTableHasManyAssociation` | C | C-UINTID | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 21:53:01.305560413 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestSingleTableHasManyAssociationForSlice` | C | C-UINTID | associations_test.go:14: invalid Team count , expects: 6 got 0 |
| `TestSingleTableMany2ManyAssociation` | C | C-UINTID | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 21:53:01.350380139 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestSingleTableMany2ManyAssociationForSlice` | C | C-UINTID | associations_test.go:14: invalid Team count , expects: 6 got 0 |
| `TestSoftDelete` | C | C-UINTID | soft_delete_test.go:27: Age soft deleted record, expects: 0, got: 0 |
| `TestSoftDeleteZeroValue` | C | C-UINTID | soft_delete_test.go:125: Pages soft deleted record, expects: 0, got: 0 |
| `TestSubModel` | A | A-SELECT | submodel_test.go:44: expected ID 0 and Age 20, got ID 0 and age |
| `TestSubQuery` | B | B-LIKE | query_test.go:1197: got error: surrealdb query: Parse error: Unexpected token an identifier expected delimiter ) |
| `TestSubQueryWithHaving` | A | A-GROUP | query_test.go:1275: Two user group should be found, instead found 0 |
| `TestSubQueryWithRaw` | A | A-RAW | query_test.go:1224: Expected to get no errors, but got surrealdb query: Parse error: Unexpected token *, expected an expression |
| `TestTable` | A | A-TABLE | table_test.go:30: Table with escape character, got SELECT * FROM users WHERE deleted_at IS NULL OR deleted_at IS NONE |
| `TestTableWithAllFields` | A | A-TABLE | table_test.go:104: Table with escape character, got SELECT * FROM users WHERE deleted_at IS NULL OR deleted_at IS NONE |
| `TestToSQL` | A | A-DRYRUN | sql_builder_test.go:376: expected: SELECT * FROM "users" WHERE id = 100 AND "users"."deleted_at" IS NULL ORDER BY age desc LIMIT 10 |
| `TestTransaction` | A | A-SQLDB | transaction_test.go:71: prepare statement and nested transaction coexist: invalid transaction |
| `TestTransactionOnClosedConn` | A | A-SQLDB | panic: runtime error: invalid memory address or nil pointer dereference [recovered, repanicked] |
| `TestTransactionRaiseErrorOnRollbackAfterCommit` | A | A-ERRSEM | transaction_test.go:177: Rollback after commit should raise error |
| `TestTransactionWithDefaultTimeout` | A | A-ERRSEM | transaction_test.go:490: should return error when transaction timeout, got error <nil> |
| `TestTransactionWithHooks` | B | B-SAVEPOINT | transaction_test.go:464: unsupported driver |
| `TestTransactionWithSavePoint` | B | B-SAVEPOINT | transaction_test.go:192: Failed to save point, got error unsupported driver |
| `TestUpdate` | C | C-UINTID | update_test.go:51: user's primary value should not zero, 0 |
| `TestUpdateBelongsTo` | C | C-UINTID | panic: runtime error: invalid memory address or nil pointer dereference [recovered, repanicked] |
| `TestUpdateColumn` | C | C-UINTID | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 17:02:09.433386114 -0500 -05 m=+548.347315447, got 0001-01-01 00:00:00 +0000 UT |
| `TestUpdateColumnsSkipsAssociations` | A | A-SOFTDEL-OR | update_test.go:530: Expected RowsAffected=1 but instead RowsAffected=57 |
| `TestUpdateFromSubQuery` | B | B-SQLTEXT | update_test.go:596: failed to update with sub query, got error surrealdb query: Couldn't coerce value for field name of users:01rdn4u4pifu8otn0alk: Expected non |
| `TestUpdateHasManyAssociations` | C | C-UINTID | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 22:02:07.374129443 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestUpdateHasOne` | C | C-UINTID | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 22:02:07.389567972 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestUpdateMany2ManyAssociations` | C | C-UINTID | utils.go:37: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: 2026-12-22 22:02:08.398183552 +0000 UTC, got 0001-01-01 00:00:00 +0000 UTC after time roun |
| `TestUpdates` | C | C-UINTID | update_test.go:146: Failed to update users |
| `TestUpdatesTableWithIgnoredValues` | C | C-UINTID | update_test.go:581: error getting an element from database: record not found |
| `TestUpdatesWithBlankValues` | C | C-UINTID | update_test.go:559: user's name should not be updated |
| `TestUpsert` | A | A-PK | upsert_test.go:28: should only find only 1 languages, but got [{Code:upsert Name:Upsert} {Code:upsert Name:Upsert} {Code:upsert Name:Upsert} {Code:upsert Name:U |
| `TestUpsertSlice` | B | B-LIKE | upsert_test.go:101: no error should happen when find languages with code, but got surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestUpsertSliceWithReturning` | B | B-LIKE | upsert_test.go:148: no error should happen when find languages with code, but got surrealdb query: Parse error: Unexpected token an identifier, expected Eof |
| `TestUpsertWithSave` | A | A-PK | utils.go:40: /home/dailaim/.g/go/src/testing/testing.go:2036: expect: "Upsert-save-1_new", got "Upsert-save-1" |
