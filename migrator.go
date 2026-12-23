package surrealdb

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"time"

	localModels "github.com/dailaim/surrealdb-gorm/v2/models"
	"github.com/surrealdb/surrealdb.go/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/migrator"
	"gorm.io/gorm/schema"
)

// Migrator is the driver's gorm.Migrator. It translates GORM's schema
// operations into SurrealQL DEFINE / REMOVE / INFO statements and adds
// SurrealDB-specific helpers (AlterField, DefineEvent, DefineBucket, ...).
// Get it with db.Migrator() or surrealdb.MigratorOf(db).
type Migrator struct {
	migrator.Migrator
}

// indexBuildWait bounds how long DEFINE INDEX waits for the index build to
// report ready or failed. Indexes are defined CONCURRENTLY (see execIndex), so
// a build still running after this keeps going in the background.
const indexBuildWait = 2 * time.Second

// ctx returns the caller's context when one is bound to the migrator's DB,
// falling back to context.Background(). This propagates deadlines/cancellation
// into the INFO FOR ... introspection queries the migrator runs directly.
func (m Migrator) ctx() context.Context {
	if m.DB != nil && m.DB.Statement != nil && m.DB.Statement.Context != nil {
		return m.DB.Statement.Context
	}
	return context.Background()
}

// conn returns the SDK connection behind the migrator's DB.
func (m Migrator) conn() (*surrealdb.DB, error) {
	dialector, ok := m.DB.Dialector.(*Dialector)
	if !ok || dialector.Conn == nil {
		return nil, fmt.Errorf("connection not initialized")
	}
	return dialector.Conn, nil
}

// isEdgeModel reports whether the model type implements models.EdgeRelation.
func isEdgeModel(mt reflect.Type) bool {
	if mt == nil {
		return false
	}
	edgeRelType := reflect.TypeOf((*localModels.EdgeRelation)(nil)).Elem()
	return mt.Implements(edgeRelType) || reflect.PointerTo(mt).Implements(edgeRelType)
}

// AutoMigrate creates or updates the tables, fields and indexes of the given
// models. Like GORM's own AutoMigrate, models referenced through relationships
// are migrated too unless db.IgnoreRelationshipsWhenMigrating is set (fields
// tagged `gorm:"-:migration"` are always skipped).
func (m Migrator) AutoMigrate(dst ...interface{}) error {
	existingTables, err := m.getExistingTables()
	if err != nil {
		return err
	}

	for _, value := range m.ReorderModels(dst, true) {
		if name, ok := value.(string); ok {
			return fmt.Errorf("AutoMigrate needs a model, got table name %q", name)
		}
		if err := m.RunWithValue(value, func(stmt *gorm.Statement) error {
			if stmt.Schema == nil {
				return errors.New("failed to get schema")
			}
			tableName := stmt.Table
			isEdge := isEdgeModel(stmt.Schema.ModelType)

			// Always register edge tables in the in-memory registry so that
			// callbacks can detect them even when the DB table already exists
			// from a previous run.
			if isEdge {
				if d, ok := m.DB.Dialector.(*Dialector); ok {
					d.RegisterEdgeTable(tableName)
				}
			}
			if d, ok := m.DB.Dialector.(*Dialector); ok {
				d.noteSchema(stmt.Schema, tableName)
			}

			_, exists := existingTables[tableName]
			if !exists {
				if err := m.createTable(stmt); err != nil {
					return err
				}
				existingTables[tableName] = ""
			}

			// Define fields and indexes. Edge tables skip in/out/id and meta
			// fields because SurrealDB manages them.
			if err := m.defineFields(stmt, isEdge, !exists); err != nil {
				return err
			}
			if err := m.defineIndexes(stmt, exists); err != nil {
				return err
			}
			// Relationship constraints living on this table (constraint.go).
			if !isEdge {
				if err := m.defineForeignKeys(stmt); err != nil {
					return err
				}
			}
			// gorm.Model / integer auto-increment key: the id sequence.
			if autoIncrementField(stmt.Schema) != nil {
				if err := m.DB.Exec(fmt.Sprintf("DEFINE SEQUENCE IF NOT EXISTS %s START 1", quoteIdent(sequenceName(tableName)))).Error; err != nil {
					return err
				}
			}
			// For existing tables, clean up fields that no longer exist in the model.
			if exists {
				return m.removeObsoleteFields(stmt, isEdge)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// CurrentDatabase returns "surrealdb".
func (m Migrator) CurrentDatabase() (name string) {
	return "surrealdb"
}

// HasTable reports whether the table for value (a model or a table name) exists.
func (m Migrator) HasTable(value interface{}) bool {
	var tableName string
	_ = m.RunWithValue(value, func(stmt *gorm.Statement) error {
		tableName = stmt.Table
		return nil
	})

	if tableName == "" {
		return false
	}

	existingTables, err := m.getExistingTables()
	if err != nil {
		return false
	}

	_, exists := existingTables[tableName]
	return exists
}

// GetTables returns the names of all tables in the current database, sorted.
func (m Migrator) GetTables() ([]string, error) {
	existing, err := m.getExistingTables()
	if err != nil {
		return nil, err
	}
	tables := make([]string, 0, len(existing))
	for name := range existing {
		tables = append(tables, name)
	}
	sort.Strings(tables)
	return tables, nil
}

// DropTable removes the tables for the given models or table names, with all
// their records, fields and indexes (REMOVE TABLE IF EXISTS), and the id
// sequence of a model with an integer auto-increment key (or of a table given
// by name), so its ids start at 1 again. Like DROP TABLE ... CASCADE, foreign
// key constraints of other tables that refer to it are removed too. Missing
// tables are not an error.
func (m Migrator) DropTable(values ...interface{}) error {
	values = m.ReorderModels(values, false)
	for i := len(values) - 1; i >= 0; i-- {
		if err := m.RunWithValue(values[i], func(stmt *gorm.Statement) error {
			if stmt.Table == "" {
				return errors.New("DropTable: no table name")
			}
			if stmt.Schema == nil || autoIncrementField(stmt.Schema) != nil {
				if err := m.DB.Exec(fmt.Sprintf("REMOVE SEQUENCE IF EXISTS %s", quoteIdent(sequenceName(stmt.Table)))).Error; err != nil {
					return err
				}
			}
			if err := m.DB.Exec(fmt.Sprintf("REMOVE TABLE IF EXISTS `%s`", stmt.Table)).Error; err != nil {
				return err
			}
			return m.dropForeignKeysOf(stmt.Table)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (m Migrator) getExistingTables() (map[string]string, error) {
	conn, err := m.conn()
	if err != nil {
		return nil, err
	}

	type InfoForDB struct {
		Tables map[string]string `json:"tables"`
	}

	results, err := surrealdb.Query[InfoForDB](m.ctx(), conn, "INFO FOR DB", nil)
	if err != nil {
		return nil, err
	}

	if len(*results) > 0 && (*results)[0].Result.Tables != nil {
		return (*results)[0].Result.Tables, nil
	}

	return map[string]string{}, nil
}

// tableInfo returns the fields and indexes maps from INFO FOR TABLE. GORM's
// default Migrator implementations of HasColumn/HasIndex generate
// information_schema SQL that SurrealDB rejects, so these are overridden to use
// SurrealDB's native introspection.
func (m Migrator) tableInfo(table string) (fields, indexes map[string]string, err error) {
	defs, err := m.tableDefs(table)
	return defs.Fields, defs.Indexes, err
}

// tableDefinitions holds the DEFINE statements of a table from INFO FOR TABLE.
type tableDefinitions struct {
	Fields  map[string]string `json:"fields"`
	Indexes map[string]string `json:"indexes"`
	Events  map[string]string `json:"events"`
}

// tableDefs returns the field, index and event definitions of a table (empty
// maps when it does not exist).
func (m Migrator) tableDefs(table string) (tableDefinitions, error) {
	empty := tableDefinitions{Fields: map[string]string{}, Indexes: map[string]string{}, Events: map[string]string{}}
	conn, err := m.conn()
	if err != nil {
		return empty, err
	}
	res, err := surrealdb.Query[tableDefinitions](m.ctx(), conn,
		fmt.Sprintf("INFO FOR TABLE %s", quoteIdent(table)), nil)
	if err != nil || res == nil || len(*res) == 0 {
		return empty, err
	}
	defs := (*res)[0].Result
	if defs.Fields == nil {
		defs.Fields = empty.Fields
	}
	if defs.Indexes == nil {
		defs.Indexes = empty.Indexes
	}
	if defs.Events == nil {
		defs.Events = empty.Events
	}
	return defs, nil
}

// columnName resolves a struct field name or DB column name to the DB column name.
func columnName(stmt *gorm.Statement, name string) string {
	if stmt.Schema != nil {
		if f := stmt.Schema.LookUpField(name); f != nil && f.DBName != "" {
			return f.DBName
		}
	}
	return name
}

// indexName resolves an index name or the struct field name it covers to the
// index name.
func indexName(stmt *gorm.Statement, name string) string {
	if stmt.Schema != nil {
		if idx := stmt.Schema.LookIndex(name); idx != nil && idx.Name != "" {
			return idx.Name
		}
	}
	return name
}

// HasColumn reports whether the table for dst defines the given column. The
// name may be a struct field name or a DB column name.
func (m Migrator) HasColumn(dst interface{}, field string) bool {
	var found bool
	_ = m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		fields, _, err := m.tableInfo(stmt.Table)
		if err != nil {
			return err
		}
		_, found = fields[columnName(stmt, field)]
		return nil
	})
	return found
}

// AddColumn defines the field for the named struct field (or column) of dst
// (DEFINE FIELD IF NOT EXISTS).
func (m Migrator) AddColumn(dst interface{}, name string) error {
	return m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		field, err := lookUpField(stmt, name)
		if err != nil {
			return err
		}
		if field.IgnoreMigration {
			return nil
		}
		return m.execField(stmt, field, "IF NOT EXISTS", isEdgeModel(stmt.Schema.ModelType))
	})
}

// AlterColumn redefines the field for the named struct field (or column) of dst
// from the current model (DEFINE FIELD OVERWRITE): type, default, assert, ...
func (m Migrator) AlterColumn(dst interface{}, name string) error {
	return m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		field, err := lookUpField(stmt, name)
		if err != nil {
			return err
		}
		return m.execField(stmt, field, "OVERWRITE", isEdgeModel(stmt.Schema.ModelType))
	})
}

// MigrateColumn brings an existing field in line with the model by redefining
// it (DEFINE FIELD OVERWRITE).
func (m Migrator) MigrateColumn(dst interface{}, field *schema.Field, _ gorm.ColumnType) error {
	return m.AlterColumn(dst, field.DBName)
}

// DropColumn removes a field definition and its values from every record of
// the table for dst (REMOVE FIELD IF EXISTS). The name may be a struct field
// name or a DB column name.
func (m Migrator) DropColumn(dst interface{}, name string) error {
	return m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		return m.DB.Exec(fmt.Sprintf("REMOVE FIELD IF EXISTS `%s` ON TABLE `%s`", columnName(stmt, name), stmt.Table)).Error
	})
}

// lookUpField finds a schema field by struct field name or DB column name.
func lookUpField(stmt *gorm.Statement, name string) (*schema.Field, error) {
	if stmt.Schema == nil {
		return nil, errors.New("failed to get schema")
	}
	field := stmt.Schema.LookUpField(name)
	if field == nil || field.DBName == "" {
		return nil, fmt.Errorf("failed to look up field with name: %s", name)
	}
	return field, nil
}

// HasIndex reports whether the table for dst has an index with the given name.
// The name may also be the struct field name the index is declared on.
func (m Migrator) HasIndex(dst interface{}, name string) bool {
	var found bool
	_ = m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		_, indexes, err := m.tableInfo(stmt.Table)
		if err != nil {
			return err
		}
		_, found = indexes[indexName(stmt, name)]
		return nil
	})
	return found
}

// CreateIndex defines the index declared on dst under the given index name or
// struct field name.
func (m Migrator) CreateIndex(dst interface{}, name string) error {
	return m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		if stmt.Schema == nil {
			return errors.New("failed to get schema")
		}
		for _, idx := range m.schemaIndexes(stmt) {
			if idx.Name == name {
				return m.defineIndex(stmt.Table, idx, true)
			}
		}
		if idx := stmt.Schema.LookIndex(name); idx != nil {
			return m.defineIndex(stmt.Table, idx, true)
		}
		return fmt.Errorf("failed to create index with name %s", name)
	})
}

// DropIndex removes an index (REMOVE INDEX IF EXISTS). The name may be the
// index name or the struct field name it is declared on.
func (m Migrator) DropIndex(dst interface{}, name string) error {
	return m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		return m.DB.Exec(fmt.Sprintf("REMOVE INDEX IF EXISTS `%s` ON TABLE `%s`", indexName(stmt, name), stmt.Table)).Error
	})
}

// RenameIndex renames an index. SurrealDB has no rename, so the index is
// defined again under the new name from its current definition and the old
// one is removed.
func (m Migrator) RenameIndex(dst interface{}, oldName, newName string) error {
	return m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		_, indexes, err := m.tableInfo(stmt.Table)
		if err != nil {
			return err
		}
		def, ok := indexes[oldName]
		if !ok {
			return fmt.Errorf("index %s not found on %s", oldName, stmt.Table)
		}
		parsed := parseIndexDefinition(def)
		if len(parsed.Columns) == 0 {
			return fmt.Errorf("cannot parse index definition %q", def)
		}
		sql := fmt.Sprintf("DEFINE INDEX `%s` ON `%s` FIELDS %s", newName, stmt.Table, joinColumns(parsed.Columns))
		if parsed.Rest != "" {
			sql += " " + parsed.Rest
		}
		if err := m.execIndex(stmt.Table, newName, sql, true); err != nil {
			return err
		}
		return m.DB.Exec(fmt.Sprintf("REMOVE INDEX IF EXISTS `%s` ON TABLE `%s`", oldName, stmt.Table)).Error
	})
}

// GetIndexes returns the indexes defined on the table for dst.
func (m Migrator) GetIndexes(dst interface{}) ([]gorm.Index, error) {
	var result []gorm.Index
	err := m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		_, indexes, err := m.tableInfo(stmt.Table)
		if err != nil {
			return err
		}
		names := make([]string, 0, len(indexes))
		for name := range indexes {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			p := parseIndexDefinition(indexes[name])
			idx := &migrator.Index{TableName: stmt.Table, NameValue: name, ColumnList: p.Columns, OptionValue: p.Option()}
			idx.UniqueValue.Bool, idx.UniqueValue.Valid = p.Unique, true
			idx.PrimaryKeyValue.Valid = true
			result = append(result, idx)
		}
		return nil
	})
	return result, err
}

// ColumnTypes returns the fields defined on the table for dst, read from
// INFO FOR TABLE. The record id comes first (as the primary key), then the
// model's columns in struct order, then any other defined fields by name.
// Length and precision are not tracked by SurrealDB and are reported as unknown.
func (m Migrator) ColumnTypes(dst interface{}) ([]gorm.ColumnType, error) {
	var columns []gorm.ColumnType
	err := m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		existing, err := m.getExistingTables()
		if err != nil {
			return err
		}
		if _, ok := existing[stmt.Table]; !ok {
			return fmt.Errorf("table %s does not exist", stmt.Table)
		}
		fields, indexes, err := m.tableInfo(stmt.Table)
		if err != nil {
			return err
		}
		// Unique means a unique constraint (the uni_<table>_<column> index of
		// a `unique` tag), not any unique index, as in GORM's SQL dialects.
		uniqueCols := map[string]bool{}
		for name, def := range indexes {
			if p := parseIndexDefinition(def); p.Unique && len(p.Columns) == 1 &&
				name == m.DB.NamingStrategy.UniqueName(stmt.Table, p.Columns[0]) {
				uniqueCols[p.Columns[0]] = true
			}
		}

		var order []string
		seen := map[string]bool{"id": true}
		if stmt.Schema != nil {
			for _, name := range stmt.Schema.DBNames {
				if _, ok := fields[name]; ok && !seen[name] {
					order = append(order, name)
					seen[name] = true
				}
			}
		}
		var rest []string
		for name := range fields {
			if !seen[name] && !strings.ContainsAny(name, ".[") {
				rest = append(rest, name)
			}
		}
		sort.Strings(rest)
		order = append(order, rest...)

		columns = append(columns, idColumnType())
		for _, name := range order {
			columns = append(columns, fieldColumnType(name, fields[name], uniqueCols[name]))
		}
		return nil
	})
	return columns, err
}

// RenameColumn renames a column on the table for dst. Names may be struct field
// names or DB column names.
func (m Migrator) RenameColumn(dst interface{}, oldName, newName string) error {
	return m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		return m.RenameField(stmt.Table, columnName(stmt, oldName), columnName(stmt, newName))
	})
}

// CreateTable defines the tables for the given models (DEFINE TABLE). Fields
// and indexes are defined by AutoMigrate.
func (m Migrator) CreateTable(models ...interface{}) error {
	for _, model := range models {
		if err := m.RunWithValue(model, func(stmt *gorm.Statement) error {
			if stmt.Schema == nil {
				return errors.New("failed to get schema")
			}
			return m.createTable(stmt)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (m Migrator) createTable(stmt *gorm.Statement) error {
	tableName := stmt.Table
	mt := stmt.Schema.ModelType
	isEdge := isEdgeModel(mt)

	schemaClause := "SCHEMALESS"
	// Check if the model opts-in to SCHEMAFULL via the SchemaFull interface.
	schemaFullType := reflect.TypeOf((*localModels.SchemaFull)(nil)).Elem()
	if mt.Implements(schemaFullType) || reflect.PointerTo(mt).Implements(schemaFullType) {
		schemaClause = "SCHEMAFULL"
	}

	var defineSQL string
	if isEdge {
		inTable := inferEdgeEndpointTable(mt, "in")
		outTable := inferEdgeEndpointTable(mt, "out")
		if inTable != "" && outTable != "" {
			defineSQL = fmt.Sprintf("DEFINE TABLE `%s` TYPE RELATION FROM %s TO %s %s", tableName, inTable, outTable, schemaClause)
		} else {
			defineSQL = fmt.Sprintf("DEFINE TABLE `%s` TYPE RELATION %s", tableName, schemaClause)
		}
	} else {
		defineSQL = fmt.Sprintf("DEFINE TABLE `%s` %s", tableName, schemaClause)
	}

	if err := m.DB.Exec(defineSQL).Error; err != nil {
		return err
	}

	if isEdge {
		if d, ok := m.DB.Dialector.(*Dialector); ok {
			d.RegisterEdgeTable(tableName)
		}
	}
	return nil
}

// defineFields generates DEFINE FIELD statements for every schema field.
// For existing tables it uses OVERWRITE so that type changes are applied
// without needing to DROP the field first.
// Edge tables skip in/out/id and GORM meta-fields.
// Like GORM's MigrateColumn, an existing optional field is not made NOT NULL
// (its records may hold NONE); NOT NULL fields may become optional.
func (m Migrator) defineFields(stmt *gorm.Statement, isEdge bool, isNewTable bool) error {
	clause := "IF NOT EXISTS"
	var existing map[string]string
	if !isNewTable {
		clause = "OVERWRITE"
		existing, _, _ = m.tableInfo(stmt.Table)
	}
	for _, field := range stmt.Schema.Fields {
		if field.IgnoreMigration {
			continue
		}
		if def, ok := existing[field.DBName]; ok && field.NotNull && parseFieldDefinition(def).Nullable {
			relaxed := *field
			relaxed.NotNull = false
			field = &relaxed
		}
		if err := m.execField(stmt, field, clause, isEdge); err != nil {
			return err
		}
	}
	return nil
}

// execField runs the DEFINE FIELD statement for one field (no-op for fields
// SurrealDB manages itself).
func (m Migrator) execField(stmt *gorm.Statement, field *schema.Field, clause string, isEdge bool) error {
	dialector, ok := m.DB.Dialector.(*Dialector)
	if !ok {
		return fmt.Errorf("dialector not available")
	}
	sql := fieldDefinition(dialector, stmt.Table, field, clause, isEdge)
	if sql == "" {
		return nil
	}
	if err := m.DB.Exec(sql).Error; err != nil {
		return fmt.Errorf("define field %s on %s: %w", field.DBName, stmt.Table, err)
	}
	return nil
}

// fieldDefinition builds the DEFINE FIELD statement for a field, or "" when
// the field is not defined (id, edge in/out and meta fields, no DB name).
func fieldDefinition(dialector *Dialector, tableName string, field *schema.Field, clause string, isEdge bool) string {
	dbName := field.DBName
	if dbName == "" || dbName == "id" {
		return ""
	}

	// Edge tables: SurrealDB handles in/out automatically via
	// TYPE RELATION FROM ... TO ... declared in CreateTable.
	if isEdge && (dbName == "in" || dbName == "out" ||
		dbName == "created_at" || dbName == "updated_at" || dbName == "deleted_at") {
		return ""
	}

	dataType := dialector.DataTypeOf(field)
	if dataType == "" {
		return ""
	}

	// Normalise geometry sub-types to plain "geometry" because SurrealDB
	// does not accept TYPE geometry(point) etc.
	if strings.HasPrefix(dataType, "geometry(") {
		dataType = "geometry"
	}

	// Only NOT NULL fields get the strict type; everything else is
	// option<datatype> so that SurrealDB accepts NONE for absent fields.
	typeExpr := dataType
	if !field.NotNull {
		typeExpr = fmt.Sprintf("option<%s>", dataType)
	}

	// FLEXIBLE (gorm:"flexible") allows arbitrary nested content on object
	// fields; it must precede TYPE in the DEFINE FIELD statement.
	flexible := ""
	if _, ok := field.TagSettings["FLEXIBLE"]; ok {
		flexible = "FLEXIBLE "
	}

	parts := []string{
		fmt.Sprintf("DEFINE FIELD %s `%s` ON `%s` %sTYPE %s", clause, dbName, tableName, flexible, typeExpr),
	}

	// ASSERT: explicit gorm:"assert:<expr>" wins; otherwise NOT NULL fields
	// get a non-empty assertion. A string `size:` (or varchar(n)) limit is
	// enforced like VARCHAR(n) and reported back by ColumnTypes as the length.
	var asserts []string
	if assertExpr, ok := field.TagSettings["ASSERT"]; ok && assertExpr != "" {
		asserts = append(asserts, assertExpr)
	} else if field.NotNull {
		asserts = append(asserts, "$value != NONE AND $value != NULL")
	}
	if n := stringSizeLimit(field, dataType); n > 0 {
		if len(asserts) == 1 && field.TagSettings["ASSERT"] != "" {
			asserts[0] = "(" + asserts[0] + ")"
		}
		asserts = append(asserts, lengthAssert(n))
	}
	if len(asserts) > 0 {
		parts = append(parts, "ASSERT "+strings.Join(asserts, " AND "))
	}

	// REFERENCE for typed record fields (record<T> or array<record<T>>).
	// A relationship constraint's OnDelete (constraint:OnDelete:CASCADE) wins.
	if strings.Contains(dataType, "record<") {
		switch referenceOnDelete(field) {
		case "CASCADE":
			parts = append(parts, "REFERENCE ON DELETE CASCADE")
		case "SET NULL", "SET DEFAULT":
			parts = append(parts, "REFERENCE ON DELETE UNSET")
		case "RESTRICT", "NO ACTION":
			parts = append(parts, "REFERENCE ON DELETE REJECT")
		default:
			if field.NotNull {
				parts = append(parts, "REFERENCE ON DELETE REJECT")
			} else {
				parts = append(parts, "REFERENCE ON DELETE UNSET")
			}
		}
	}

	// READONLY for fields explicitly tagged with gorm:"readonly".
	if _, ok := field.TagSettings["READONLY"]; ok {
		parts = append(parts, "READONLY")
	}

	if def, ok := defaultExpr(field, dataType); ok {
		parts = append(parts, "DEFAULT "+def)
	}

	// VALUE: a computed-field expression, e.g.
	// gorm:"value:string::uppercase($value)". Raw SurrealQL.
	if valueExpr, ok := field.TagSettings["VALUE"]; ok && valueExpr != "" {
		parts = append(parts, "VALUE "+valueExpr)
	}

	// PERMISSIONS: field-level permissions, e.g. gorm:"permissions:FULL" or a
	// custom clause. Raw SurrealQL.
	if perms, ok := field.TagSettings["PERMISSIONS"]; ok && perms != "" {
		parts = append(parts, "PERMISSIONS "+perms)
	}

	if comment := field.Comment; comment != "" {
		parts = append(parts, "COMMENT "+surrealString(comment))
	}

	return strings.Join(parts, " ")
}

// removeObsoleteFields drops fields that exist in the database but are no longer
// present in the current GORM schema. It queries INFO FOR TABLE to discover
// the existing field definitions.
func (m Migrator) removeObsoleteFields(stmt *gorm.Statement, isEdge bool) error {
	fieldsMap, _, err := m.tableInfo(stmt.Table)
	if err != nil || len(fieldsMap) == 0 {
		return nil // best-effort cleanup
	}

	// Build a set of desired field names (DBName).
	desired := make(map[string]bool)
	for _, field := range stmt.Schema.Fields {
		if field.DBName != "" && !field.IgnoreMigration {
			desired[field.DBName] = true
		}
	}

	// SurrealDB always manages these automatically.
	desired["id"] = true
	if isEdge {
		desired["in"] = true
		desired["out"] = true
		desired["created_at"] = true
		desired["updated_at"] = true
		desired["deleted_at"] = true
	}

	for fieldName := range fieldsMap {
		if desired[fieldName] {
			continue
		}
		// Nested definitions (a.b, a[*]) belong to their parent field.
		if root := strings.FieldsFunc(fieldName, func(r rune) bool { return r == '.' || r == '[' }); len(root) > 0 && root[0] != fieldName && desired[root[0]] {
			continue
		}
		sql := fmt.Sprintf("REMOVE FIELD IF EXISTS `%s` ON `%s`", fieldName, stmt.Table)
		_ = m.DB.Exec(sql).Error // best-effort
	}

	return nil
}

// schemaIndexes returns the indexes declared on the model: index/uniqueIndex
// tags plus a UNIQUE index named like GORM's unique constraint
// (uni_<table>_<column>) for each `unique` field, as SQL databases create
// both for a field tagged `unique;uniqueIndex`. ColumnTypes reports a column
// as unique only for that constraint index, like GORM's SQL dialects.
func (m Migrator) schemaIndexes(stmt *gorm.Statement) []*schema.Index {
	indexes := stmt.Schema.ParseIndexes()
	for _, field := range stmt.Schema.Fields {
		if !field.Unique || field.DBName == "" || field.IgnoreMigration || field.PrimaryKey {
			continue
		}
		indexes = append(indexes, &schema.Index{
			Name:   m.DB.NamingStrategy.UniqueName(stmt.Table, field.DBName),
			Class:  "UNIQUE",
			Fields: []schema.IndexOption{{Field: field}},
		})
	}
	return indexes
}

// defineIndexes generates DEFINE INDEX statements from schema indexes.
// On an existing table (wait true), indexes that already exist are skipped:
// DEFINE INDEX IF NOT EXISTS would leave them unchanged anyway.
func (m Migrator) defineIndexes(stmt *gorm.Statement, wait bool) error {
	var existing map[string]string
	if wait {
		_, existing, _ = m.tableInfo(stmt.Table)
		// A field that is no longer `unique` loses its unique constraint.
		for _, field := range stmt.Schema.Fields {
			if field.DBName == "" || (field.Unique && !field.PrimaryKey && !field.IgnoreMigration) {
				continue
			}
			name := m.DB.NamingStrategy.UniqueName(stmt.Table, field.DBName)
			if _, ok := existing[name]; ok {
				if err := m.DB.Exec(fmt.Sprintf("REMOVE INDEX IF EXISTS %s ON TABLE %s", quoteIdent(name), quoteIdent(stmt.Table))).Error; err != nil {
					return err
				}
				delete(existing, name)
			}
		}
	}
	for _, idx := range m.schemaIndexes(stmt) {
		if _, ok := existing[idx.Name]; ok {
			continue
		}
		if err := m.defineIndex(stmt.Table, idx, wait); err != nil {
			return err
		}
	}
	return nil
}

// defineIndex defines one schema index on the table (IF NOT EXISTS).
func (m Migrator) defineIndex(tableName string, idx *schema.Index, wait bool) error {
	if idx == nil || idx.Name == "" {
		return nil
	}
	sql, err := indexDefinition(tableName, idx)
	if err != nil || sql == "" {
		return err
	}
	return m.execIndex(tableName, idx.Name, sql, wait)
}

// indexDefinition builds the DEFINE INDEX IF NOT EXISTS statement for a schema
// index, or "" when there is nothing to define (primary key, no columns).
func indexDefinition(tableName string, idx *schema.Index) (string, error) {
	// SurrealDB automatically indexes the id field; skip primary-key indexes.
	if isPrimaryKeyIndex(idx) {
		return "", nil
	}

	var fieldNames []string
	for _, opt := range idx.Fields {
		if opt.Field != nil && opt.DBName != "" {
			fieldNames = append(fieldNames, opt.DBName)
		}
	}
	if len(fieldNames) == 0 {
		return "", nil
	}
	fields := joinColumns(fieldNames)

	switch idx.Class {
	case "UNIQUE":
		return fmt.Sprintf("DEFINE INDEX IF NOT EXISTS `%s` ON `%s` FIELDS %s UNIQUE", idx.Name, tableName, fields), nil
	case "FULLTEXT":
		// SurrealDB v3+ syntax is FULLTEXT ANALYZER <name> [BM25]; the v2
		// form SEARCH ANALYZER is a parse error on v3 and v4. BM25 enables
		// search::score(). The analyzer name can be passed via the index
		// option string: "analyzer:myAnalyzer".
		analyzer := "default"
		if strings.Contains(idx.Option, "analyzer:") {
			parts := strings.Split(idx.Option, "analyzer:")
			if len(parts) > 1 {
				analyzer = strings.TrimSpace(parts[1])
			}
		}
		return fmt.Sprintf("DEFINE INDEX IF NOT EXISTS `%s` ON `%s` FIELDS %s FULLTEXT ANALYZER %s BM25", idx.Name, tableName, fields, analyzer), nil
	case "MTREE":
		// MTREE indexes were removed in SurrealDB v3; the server only
		// reports a parse error, so explain it here.
		return "", fmt.Errorf("define index %s on %s: MTREE indexes are not supported by SurrealDB v3+; use class:HNSW", idx.Name, tableName)
	case "HNSW":
		// Vector (ANN/kNN) index for embedding fields. Parameters are carried
		// in the option string as `key=value` pairs separated by spaces, e.g.
		//   gorm:"index:idx_emb,class:HNSW,option:dimension=768 dist=cosine"
		// DIMENSION is required by SurrealDB.
		return fmt.Sprintf("DEFINE INDEX IF NOT EXISTS `%s` ON `%s` FIELDS %s %s%s",
			idx.Name, tableName, fields, idx.Class, buildVectorIndexParams(idx.Option)), nil
	default:
		return fmt.Sprintf("DEFINE INDEX IF NOT EXISTS `%s` ON `%s` FIELDS %s", idx.Name, tableName, fields), nil
	}
}

// joinColumns joins column names (or nested field paths such as a.b) as a
// comma-separated list.
func joinColumns(cols []string) string {
	return strings.Join(cols, ", ")
}

// execIndex runs a DEFINE INDEX statement and waits briefly for its build.
//
// The statement is sent with CONCURRENTLY. On SurrealDB 4.0 a blocking
// DEFINE INDEX waits (up to 60 s) for the transactions that began before it
// and are still open, on any session (on v4.0.2 even a read-only one), so one
// long or abandoned transaction stalls AutoMigrate past the query timeout.
// A concurrent build returns at once; the migrator then polls INFO FOR INDEX for up to
// indexBuildWait so that a build that fails (e.g. a UNIQUE index over
// duplicate values) is reported and its definition removed. A build still
// running after that finishes in the background.
// It polls even on a new, empty table: on SurrealDB v4 a concurrent index is
// not usable until its build reports ready, and an operator that requires the
// index (full-text `@@`, kNN) fails with "There was no suitable index" when it
// runs right after AutoMigrate. On an empty table the build is ready within
// milliseconds. The wait flag is kept for callers; polling always happens.
func (m Migrator) execIndex(tableName, name, sql string, _ bool) error {
	if err := m.DB.Exec(sql + " CONCURRENTLY").Error; err != nil {
		return fmt.Errorf("define index %s on %s: %w", name, tableName, err)
	}
	conn, err := m.conn()
	if err != nil {
		return nil
	}
	deadline := time.Now().Add(indexBuildWait)
	for {
		status, msg, err := indexBuildStatus(m.ctx(), conn, tableName, name)
		if err != nil {
			return nil // INFO FOR INDEX unavailable: nothing more to check
		}
		switch status {
		case "", "ready":
			return nil
		case "error":
			_ = m.DB.Exec(fmt.Sprintf("REMOVE INDEX IF EXISTS `%s` ON TABLE `%s`", name, tableName)).Error
			if msg == "" {
				msg = "index build failed"
			}
			return fmt.Errorf("define index %s on %s: %s", name, tableName, msg)
		}
		if time.Now().After(deadline) {
			return nil
		}
		select {
		case <-m.ctx().Done():
			return nil
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// indexBuildStatus returns the lower-cased build status of an index from
// INFO FOR INDEX ("ready", "error", "indexing", ...; "" when not reported)
// and the build's error message, if any.
func indexBuildStatus(ctx context.Context, conn *surrealdb.DB, tableName, name string) (status, message string, err error) {
	res, err := surrealdb.Query[map[string]any](ctx, conn,
		fmt.Sprintf("INFO FOR INDEX `%s` ON `%s`", name, tableName), nil)
	if err != nil {
		return "", "", err
	}
	if res == nil || len(*res) == 0 {
		return "", "", nil
	}
	building, _ := (*res)[0].Result["building"].(map[string]any)
	if building == nil {
		return "", "", nil
	}
	if s, ok := building["status"].(string); ok {
		status = strings.ToLower(s)
	}
	if e, ok := building["error"].(string); ok {
		message = e
	}
	return status, message, nil
}

// buildVectorIndexParams turns an index option string of space-separated
// `key=value` pairs into the SurrealDB vector-index parameter clause, e.g.
// "dimension=4 dist=euclidean efc=150 m=12" -> " DIMENSION 4 DIST EUCLIDEAN EFC 150 M 12".
// Space separation is used because GORM reserves `;` (setting separator) and
// `,` (index sub-setting separator). Keys are emitted in SurrealDB's expected
// order; unknown keys are ignored.
func buildVectorIndexParams(option string) string {
	order := []struct{ key, keyword string }{
		{"dimension", "DIMENSION"},
		{"type", "TYPE"},
		{"dist", "DIST"},
		{"efc", "EFC"},
		{"m", "M"},
		{"capacity", "CAPACITY"},
	}
	vals := map[string]string{}
	for _, part := range strings.Fields(option) {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) == 2 {
			vals[strings.ToLower(strings.TrimSpace(kv[0]))] = strings.TrimSpace(kv[1])
		}
	}
	var b strings.Builder
	for _, o := range order {
		if v := vals[o.key]; v != "" {
			b.WriteString(" " + o.keyword + " " + v)
		}
	}
	return b.String()
}

// isPrimaryKeyIndex reports whether the index covers only the primary-key field(s).
func isPrimaryKeyIndex(idx *schema.Index) bool {
	if len(idx.Fields) != 1 {
		return false
	}
	return strings.ToLower(idx.Fields[0].DBName) == "id"
}

// inferEdgeEndpointTable asks the edge model itself for its endpoint table names.
// It relies on Edge[T, U].InTableName() / OutTableName() (via the embedded Edge).
func inferEdgeEndpointTable(modelType reflect.Type, endpoint string) string {
	if modelType.Kind() == reflect.Ptr {
		modelType = modelType.Elem()
	}
	if modelType.Kind() != reflect.Struct {
		return ""
	}

	// Create a zero value so we can call the methods inherited from Edge[T, U].
	val := reflect.New(modelType).Elem()
	if !val.CanAddr() {
		return ""
	}

	methodName := "InTableName"
	if endpoint == "out" {
		methodName = "OutTableName"
	}

	m := val.Addr().MethodByName(methodName)
	if !m.IsValid() {
		return ""
	}
	out := m.Call(nil)
	if len(out) == 1 && out[0].Kind() == reflect.String {
		return out[0].String()
	}
	return ""
}

// errViewJoin is returned by CreateView for a query with JOINs.
var errViewJoin = errors.New("surrealdb: a view reads a single table (DEFINE TABLE ... AS SELECT ... FROM one table); JOINs cannot be expressed")

// CreateView defines a SurrealDB table view, `DEFINE TABLE name AS <query>`:
// a read-only table that SurrealDB fills from the query's table, including
// the records that exist when it is defined, and keeps up to date as that
// table changes. Replace overwrites an existing view. The query must read a
// single table (WHERE, GROUP BY and computed fields are fine; JOINs, ORDER BY
// and LIMIT are not) and CheckOption is not supported (views are read-only).
func (m Migrator) CreateView(name string, option gorm.ViewOption) error {
	if option.Query == nil {
		return gorm.ErrSubQueryRequired
	}
	if option.CheckOption != "" {
		return fmt.Errorf("create view %s: CheckOption is not supported: SurrealDB views are read-only", name)
	}
	if option.Query.Statement != nil && len(option.Query.Statement.Joins) > 0 {
		return fmt.Errorf("create view %s: %w", name, errViewJoin)
	}
	var query strings.Builder
	stmt := &gorm.Statement{DB: m.DB, Context: m.ctx()}
	stmt.AddVar(&query, option.Query)
	// The query's own table qualifiers (`users`.`deleted_at`) would be field
	// paths in SurrealQL, as in any query the driver sends.
	source := option.Query.Statement.Table
	if source == "" && option.Query.Statement.Model != nil {
		s := &gorm.Statement{DB: option.Query}
		if err := s.Parse(option.Query.Statement.Model); err == nil {
			source = s.Table
		}
	}
	sql := "DEFINE TABLE "
	if option.Replace {
		sql += "OVERWRITE "
	}
	sql += quoteIdent(name) + " AS " + stripTablePrefix(query.String(), source)
	return m.DB.Exec(m.DB.Dialector.Explain(sql, stmt.Vars...)).Error
}

// DropView removes a view created by CreateView (REMOVE TABLE). A missing
// view is not an error; a table that is not a view is.
func (m Migrator) DropView(name string) error {
	existing, err := m.getExistingTables()
	if err != nil {
		return err
	}
	def, ok := existing[name]
	if !ok {
		return nil
	}
	if !isViewDefinition(def) {
		return fmt.Errorf("drop view %s: %s is a table, not a view", name, name)
	}
	return m.DB.Exec("REMOVE TABLE IF EXISTS " + quoteIdent(name)).Error
}

// isViewDefinition reports whether a DEFINE TABLE statement defines a view
// (DEFINE TABLE x ... AS SELECT ...).
func isViewDefinition(def string) bool {
	tokens := splitTopLevel(def)
	for i := 0; i+1 < len(tokens); i++ {
		if tokens[i] == "AS" && strings.EqualFold(tokens[i+1], "SELECT") {
			return true
		}
	}
	return false
}
