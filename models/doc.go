// Package models provides the structs to embed in GORM models stored in
// SurrealDB:
//
//   - BaseModel: ID (*types.RecordID), CreatedAt, UpdatedAt and soft delete.
//     Embed it in every regular (node) model.
//
//   - Edge[In, Out]: a graph edge table (ID, In, Out), created as
//     TYPE RELATION FROM In TO Out. EdgeBaseModel[In, Out] adds timestamps and
//     soft delete. Embed one of them instead of BaseModel, never both.
//
//   - SchemaFull: implement it (returning true) to create the table SCHEMAFULL;
//     tables are SCHEMALESS by default.
//
//     type User struct {
//     models.BaseModel
//     Name string
//     }
//
//     type Follows struct {
//     models.EdgeBaseModel[User, User]
//     Since time.Time
//     }
//
//     edge := Follows{EdgeBaseModel: models.NewEdgeBaseModel[User, User](alice.ID, bob.ID)}
//     err := db.Create(&edge).Error
package models
