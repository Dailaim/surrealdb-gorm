// Package surrealdb is a GORM v2 driver for SurrealDB. It maps GORM models,
// queries, migrations, associations and transactions onto native SurrealQL,
// and adds helpers for what SurrealDB has beyond SQL: record ids, record
// links, graph edges (RELATE), live queries, events, analyzers, changefeeds
// and files.
//
// Supported servers: SurrealDB v3.3+ and v4.x, over WebSocket. The driver uses
// the official surrealdb.go/v2 SDK (CBOR).
//
//	go get github.com/dailaim/surrealdb-gorm/v2@v2.0.0
//
//	import (
//		surrealdb "github.com/dailaim/surrealdb-gorm/v2"
//		"github.com/dailaim/surrealdb-gorm/v2/models"
//		"github.com/dailaim/surrealdb-gorm/v2/types"
//	)
//
// # Connecting
//
// Open takes a DSN; New takes a [Config] (keeps credentials out of URLs):
//
//	db, err := gorm.Open(surrealdb.Open(
//		"ws://localhost:8000/rpc?namespace=app&database=app&username=root&password=root",
//	), &gorm.Config{})
//
// The namespace and database are created if missing. The connection
// auto-reconnects after transient WebSocket drops (see
// [Config.ReconnectInterval]). Contexts come from db.WithContext(ctx); every
// helper in this package takes a *gorm.DB.
//
// # Models
//
// Embed [models.BaseModel] for an id (*types.RecordID), CreatedAt, UpdatedAt
// and soft delete. Tables are SCHEMALESS unless the model implements
// [models.SchemaFull]. Create the schema with db.AutoMigrate.
//
//	type User struct {
//		models.BaseModel
//		Name  string `json:"name"`
//		Email string `json:"email" gorm:"uniqueIndex"`
//	}
//
//	func (User) SchemaFull() bool { return true } // optional
//
// After db.Create(&u), u.ID holds the generated record id (users:…). Look a
// record up with db.First(&u, "id = ?", id).
//
// gorm.Model (an integer auto-increment ID) works as-is, alongside BaseModel
// models: the record id is the integer (users:1), allocated from a per-table
// SurrealDB sequence (<table>_id_seq) in the same statement as the insert and
// written back to u.ID. db.First(&u, 1), Where("id IN ?", ids),
// Delete(&User{}, 1), plain integer foreign keys, association saving and
// Preload of belongs-to / has-one / has-many / many2many relations behave as
// with GORM on SQL. Use gorm.Model for portable GORM code, BaseModel for
// SurrealDB-native ids, record links and graph edges.
//
// # Record ids
//
// Never build "table:id" strings by hand. Use [types.NewRecordID] (any id
// value, no escaping needed), [types.ParseRecordID] (SurrealQL text form) or
// [types.MustRecordID] (constants and tests), and pass the *types.RecordID as
// a query parameter:
//
//	id := types.NewRecordID("users", "john-doe") // users:⟨john-doe⟩
//	db.First(&u, "id = ?", id)
//
// # Record links
//
// A field of type [types.Link][T] is a record<T> reference; [types.SliceLink][T]
// is array<record<T>>. Set Link.ID to write it. db.Preload("Field") becomes a
// SurrealDB FETCH and fills Link.Data with the linked record.
//
// # Graph edges
//
// An edge is a model embedding [models.Edge][In, Out] (id, in, out) or
// [models.EdgeBaseModel][In, Out] (adds timestamps and soft delete). Do not
// also embed BaseModel. AutoMigrate defines it as TYPE RELATION FROM In TO Out.
// Create edges with db.Create(&edge) (typed, with extra fields), with GORM
// many2many associations, or with [Relate], which runs RELATE directly:
//
//	edge, err := surrealdb.Relate(db, alice.ID, "follows", bob.ID,
//		map[string]any{"since": time.Now()})
//
// # SurrealDB-specific schema
//
// [MigratorOf] returns the driver's [Migrator]: GORM's migrator plus
// DefineEvent, DefineAnalyzer (and ready-made analyzers), AlterTable,
// AlterField, changefeeds, DefineBucket, DefineParam, DefineFunction,
// DefineSequence, DefineUser and generic Define/Remove. Struct tags cover
// UNIQUE, FULLTEXT and HNSW indexes, computed VALUE fields, ASSERT, FLEXIBLE
// and field PERMISSIONS.
//
//	m := surrealdb.MigratorOf(db)
//	err := m.DefineEvent("users", "audit", surrealdb.EventOptions{
//		When: "$event = 'UPDATE'",
//		Then: "CREATE audit SET user = $value.id, at = time::now()",
//	})
//
// # Live queries
//
// [Live] starts a LIVE SELECT and returns a [LiveQuery]; read
// [LiveNotification] values from Notifications and call Close (or cancel the
// context) to stop it.
//
// # Files
//
// [types.File] is a pointer to a file in a bucket (SurrealDB v4, or v3 with
// --allow-experimental files). Define the bucket with Migrator.DefineBucket and
// move bytes with [PutFile], [GetFile], [FileHead], [ListFiles], [CopyFile],
// [RenameFile], [DeleteFile] and [FileExists].
//
// # Raw SurrealQL
//
// db.Raw(...).Scan loads the first statement's result into structs or values.
// For SurrealQL that rows cannot express (multi-statement scripts, RETURN of
// arrays, record ids and NONE that keep their types), [Query] returns one
// [StatementResult] per statement with SurrealDB's types and a per-statement
// Err; [QueryAs] and [ResultAs] decode results into Go types.
//
//	res, err := surrealdb.Query(db, "RETURN [3]; RETURN person:1", nil)
//	if err == nil {
//		err = res.Err() // the statements that failed, if any
//	}
//
// # Transactions
//
// db.Transaction(func(tx *gorm.DB) error { ... }) runs a native interactive
// SurrealDB transaction: every call made on tx (including Relate(tx, ...))
// is atomic and sees its own writes. [Transaction] is the alternative for a
// batch of raw SurrealQL statements sent as one BEGIN/COMMIT block.
//
// # Errors
//
// Query failures are *[Error] values. Test the kind with errors.Is and the
// sentinels — [ErrUniqueViolation], [ErrRecordExists], [ErrSchemaViolation],
// [ErrParse], [ErrPermission], [ErrTransactionConflict], [ErrThrown],
// [ErrQueryTimeout], [ErrTableNotFound], [ErrNotExecuted] — never by matching
// message text. A missing row from First/Take/Last is gorm.ErrRecordNotFound.
//
//	if errors.Is(db.Create(&u).Error, surrealdb.ErrUniqueViolation) { ... }
//
// # Gotchas
//
//   - Without ORDER BY rows come back in no particular order; Find/Take with
//     Limit return an arbitrary subset. Use db.Order(...) for deterministic
//     results (First and Last order by id).
//   - Raw queries use ? placeholders: db.Raw("SELECT VALUE name FROM users WHERE age > ?", 18).
//     A slice bound to ? expands to a list (a, b, c), as IN ? needs.
//   - time.Duration is stored as int nanoseconds; use [types.Duration] for a
//     native SurrealDB duration field. Use [types.DateTime], [types.Decimal],
//     [types.UUID] and the geometry types for the other native types.
//   - MTREE vector indexes no longer exist in SurrealDB v3+; use class:HNSW.
//   - The connection is a single WebSocket (no pool); it is safe for
//     concurrent use but requests are serialized.
package surrealdb
