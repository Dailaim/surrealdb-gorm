package surrealdb

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/surrealdb/surrealdb.go/v2"
	"gorm.io/gorm"
)

// ============================================================================
// AlterTableOptions describes the clauses available in an ALTER TABLE statement.
// See: https://surrealdb.com/docs/surrealql/statements/alter/table
// ============================================================================
type AlterTableOptions struct {
	// Schema changes the table type. Only one may be true.
	SchemaFull      bool
	SchemaLess      bool
	DropComment     bool
	DropChangefeed  bool
	Compact         bool
	Changefeed      string // e.g. "1d" or "1h"
	IncludeOriginal bool   // adds INCLUDE ORIGINAL to CHANGEFEED
	Comment         string
	Permissions     string // e.g. "NONE" or "FULL" or a custom expression
}

// AlterTable executes an ALTER TABLE statement against SurrealDB.
func (m Migrator) AlterTable(table string, opts AlterTableOptions) error {
	var parts []string

	if opts.DropComment {
		parts = append(parts, "DROP COMMENT")
	}
	if opts.DropChangefeed {
		parts = append(parts, "DROP CHANGEFEED")
	}
	if opts.Compact {
		parts = append(parts, "COMPACT")
	}
	if opts.SchemaFull {
		parts = append(parts, "SCHEMAFULL")
	}
	if opts.SchemaLess {
		parts = append(parts, "SCHEMALESS")
	}
	if opts.Permissions != "" {
		parts = append(parts, fmt.Sprintf("PERMISSIONS %s", opts.Permissions))
	}
	if opts.Changefeed != "" {
		clause := fmt.Sprintf("CHANGEFEED %s", opts.Changefeed)
		if opts.IncludeOriginal {
			clause += " INCLUDE ORIGINAL"
		}
		parts = append(parts, clause)
	}
	if opts.Comment != "" {
		parts = append(parts, fmt.Sprintf("COMMENT %q", opts.Comment))
	}

	if len(parts) == 0 {
		return fmt.Errorf("no ALTER TABLE clauses provided")
	}

	sql := fmt.Sprintf("ALTER TABLE IF EXISTS `%s` %s", table, strings.Join(parts, " "))
	return m.DB.Exec(sql).Error
}

// ============================================================================
// AlterFieldOptions describes the clauses available in an ALTER FIELD statement.
// See: https://surrealdb.com/docs/surrealql/statements/alter/field
// ============================================================================
type AlterFieldOptions struct {
	// DROP clauses
	DropType      bool
	DropFlexible  bool
	DropReadonly  bool
	DropValue     bool
	DropAssert    bool
	DropDefault   bool
	DropComment   bool
	DropReference bool

	// ADD/SET clauses
	Flexible      bool
	Readonly      bool
	Reference     string // e.g. "ON DELETE UNSET" or "ON DELETE REJECT"
	Type          string // SurrealDB type: string, int, datetime, etc.
	Value         string // VALUE expression
	Assert        string // ASSERT expression
	Default       string // DEFAULT expression
	DefaultAlways bool   // DEFAULT ALWAYS @expression
	Comment       string
}

// AlterField executes an ALTER FIELD statement against SurrealDB.
func (m Migrator) AlterField(table, field string, opts AlterFieldOptions) error {
	var parts []string

	if opts.DropType {
		parts = append(parts, "DROP TYPE")
	}
	if opts.DropFlexible {
		parts = append(parts, "DROP FLEXIBLE")
	}
	if opts.DropReadonly {
		parts = append(parts, "DROP READONLY")
	}
	if opts.DropValue {
		parts = append(parts, "DROP VALUE")
	}
	if opts.DropAssert {
		parts = append(parts, "DROP ASSERT")
	}
	if opts.DropDefault {
		parts = append(parts, "DROP DEFAULT")
	}
	if opts.DropComment {
		parts = append(parts, "DROP COMMENT")
	}
	if opts.DropReference {
		parts = append(parts, "DROP REFERENCE")
	}

	if opts.Flexible {
		parts = append(parts, "FLEXIBLE")
	}
	if opts.Readonly {
		parts = append(parts, "READONLY")
	}
	if opts.Reference != "" {
		parts = append(parts, fmt.Sprintf("REFERENCE %s", opts.Reference))
	}
	if opts.Type != "" {
		parts = append(parts, fmt.Sprintf("TYPE %s", opts.Type))
	}
	if opts.Value != "" {
		parts = append(parts, fmt.Sprintf("VALUE %s", opts.Value))
	}
	if opts.Assert != "" {
		parts = append(parts, fmt.Sprintf("ASSERT %s", opts.Assert))
	}
	if opts.Default != "" {
		clause := fmt.Sprintf("DEFAULT %s", opts.Default)
		if opts.DefaultAlways {
			clause = fmt.Sprintf("DEFAULT ALWAYS %s", opts.Default)
		}
		parts = append(parts, clause)
	}
	if opts.Comment != "" {
		parts = append(parts, fmt.Sprintf("COMMENT %q", opts.Comment))
	}

	if len(parts) == 0 {
		return fmt.Errorf("no ALTER FIELD clauses provided")
	}

	sql := fmt.Sprintf("ALTER FIELD IF EXISTS `%s` ON `%s` %s", field, table, strings.Join(parts, " "))
	return m.DB.Exec(sql).Error
}

// ============================================================================
// Convenience helpers that combine ALTER TABLE / ALTER FIELD with schema introspection.
// ============================================================================

// MakeFieldReadonly adds the READONLY clause to an existing field.
func (m Migrator) MakeFieldReadonly(table, field string) error {
	return m.AlterField(table, field, AlterFieldOptions{Readonly: true})
}

// MakeFieldMutable removes the READONLY clause from an existing field.
func (m Migrator) MakeFieldMutable(table, field string) error {
	return m.AlterField(table, field, AlterFieldOptions{DropReadonly: true})
}

// ChangeFieldType updates the type of an existing field (uses OVERWRITE semantics via DROP TYPE + TYPE new).
func (m Migrator) ChangeFieldType(table, field, newType string) error {
	return m.AlterField(table, field, AlterFieldOptions{DropType: true, Type: newType})
}

// AddFieldAssert adds an ASSERT clause to an existing field.
func (m Migrator) AddFieldAssert(table, field, expression string) error {
	return m.AlterField(table, field, AlterFieldOptions{Assert: expression})
}

// DropFieldAssert removes the ASSERT clause from an existing field.
func (m Migrator) DropFieldAssert(table, field string) error {
	return m.AlterField(table, field, AlterFieldOptions{DropAssert: true})
}

// AddFieldDefault adds a DEFAULT clause to an existing field.
func (m Migrator) AddFieldDefault(table, field, expression string, always bool) error {
	return m.AlterField(table, field, AlterFieldOptions{Default: expression, DefaultAlways: always})
}

// DropFieldDefault removes the DEFAULT clause from an existing field.
func (m Migrator) DropFieldDefault(table, field string) error {
	return m.AlterField(table, field, AlterFieldOptions{DropDefault: true})
}

// SetFieldComment sets or updates the COMMENT on an existing field.
func (m Migrator) SetFieldComment(table, field, comment string) error {
	return m.AlterField(table, field, AlterFieldOptions{Comment: comment})
}

// DropFieldComment removes the COMMENT from an existing field.
func (m Migrator) DropFieldComment(table, field string) error {
	return m.AlterField(table, field, AlterFieldOptions{DropComment: true})
}

// CompactTable runs storage compaction on a table (SurrealDB v3.0+).
func (m Migrator) CompactTable(table string) error {
	return m.AlterTable(table, AlterTableOptions{Compact: true})
}

// SetTableSchemaFull converts a SCHEMALESS table to SCHEMAFULL.
func (m Migrator) SetTableSchemaFull(table string) error {
	return m.AlterTable(table, AlterTableOptions{SchemaFull: true})
}

// SetTableSchemaLess converts a SCHEMAFULL table to SCHEMALESS.
func (m Migrator) SetTableSchemaLess(table string) error {
	return m.AlterTable(table, AlterTableOptions{SchemaLess: true})
}

// SetTableChangefeed enables a changefeed on a table with the given duration (e.g. "1h", "1d").
// If includeOriginal is true, the changefeed stores reverse diffs (the state before each change).
func (m Migrator) SetTableChangefeed(table, duration string, includeOriginal bool) error {
	return m.AlterTable(table, AlterTableOptions{Changefeed: duration, IncludeOriginal: includeOriginal})
}

// DropTableChangefeed removes the changefeed from a table.
func (m Migrator) DropTableChangefeed(table string) error {
	return m.AlterTable(table, AlterTableOptions{DropChangefeed: true})
}

// ShowChanges replays changes for a table since a given timestamp or versionstamp.
// since can be a time.Time or an int (versionstamp). If limit > 0, a LIMIT clause is added.
// Usage: db.Raw(ShowChangesSQL("users", time.Now().Add(-time.Hour), 10))
func ShowChangesSQL(table string, since interface{}, limit int) string {
	var sinceStr string
	switch v := since.(type) {
	case time.Time:
		sinceStr = fmt.Sprintf("d'%s'", v.UTC().Format(time.RFC3339Nano))
	case int, int64:
		sinceStr = fmt.Sprintf("%v", v)
	case string:
		sinceStr = v
	default:
		sinceStr = fmt.Sprintf("%v", v)
	}

	sql := fmt.Sprintf("SHOW CHANGES FOR TABLE `%s` SINCE %s", table, sinceStr)
	if limit > 0 {
		sql = fmt.Sprintf("%s LIMIT %d", sql, limit)
	}
	return sql
}

// SetTableComment sets or updates the COMMENT on a table.
func (m Migrator) SetTableComment(table, comment string) error {
	return m.AlterTable(table, AlterTableOptions{Comment: comment})
}

// DropTableComment removes the COMMENT from a table.
func (m Migrator) DropTableComment(table string) error {
	return m.AlterTable(table, AlterTableOptions{DropComment: true})
}

// SetTablePermissions updates the PERMISSIONS clause on a table.
func (m Migrator) SetTablePermissions(table, permissions string) error {
	return m.AlterTable(table, AlterTableOptions{Permissions: permissions})
}

// ============================================================================
// Migration helpers not covered by AlterTable / AlterField
// ============================================================================

// ============================================================================
// Migration helpers not covered by AlterTable / AlterField
// ============================================================================

// DropField removes a field from a table (named DropField to avoid clashing
// with the inherited GORM Migrator.DropColumn).
func (m Migrator) DropField(table, column string) error {
	return m.DB.Exec(fmt.Sprintf("REMOVE FIELD IF EXISTS `%s` ON TABLE `%s`", column, table)).Error
}

// RenameField renames a field on a table. SurrealDB has no native
// "ALTER TABLE ... RENAME FIELD", so this recreates the field definition under
// the new name, copies the value on every record, unsets the old value, and
// removes the old field definition.
func (m Migrator) RenameField(table, oldName, newName string) error {
	// Recreate the field definition (preserving TYPE/ASSERT/etc.) under the new
	// name, derived from INFO FOR TABLE.
	if fields, _, err := m.tableInfo(table); err == nil {
		if def := fields[oldName]; def != "" {
			newDef := def
			for _, oldTok := range []string{"FIELD `" + oldName + "` ON", "FIELD " + oldName + " ON"} {
				if strings.Contains(newDef, oldTok) {
					newTok := "FIELD " + newName + " ON"
					if strings.Contains(oldTok, "`") {
						newTok = "FIELD `" + newName + "` ON"
					}
					newDef = strings.Replace(newDef, oldTok, newTok, 1)
					if err := m.DB.Exec(newDef).Error; err != nil {
						return err
					}
					break
				}
			}
		}
	}
	if err := m.DB.Exec(fmt.Sprintf("UPDATE `%s` SET `%s` = `%s`", table, newName, oldName)).Error; err != nil {
		return err
	}
	if err := m.DB.Exec(fmt.Sprintf("UPDATE `%s` UNSET `%s`", table, oldName)).Error; err != nil {
		return err
	}
	return m.DB.Exec(fmt.Sprintf("REMOVE FIELD IF EXISTS `%s` ON TABLE `%s`", oldName, table)).Error
}

// RemoveTableIndex removes an index from a table (named RemoveTableIndex to
// avoid clashing with the inherited GORM Migrator.DropIndex).
func (m Migrator) RemoveTableIndex(table, indexName string) error {
	return m.DB.Exec(fmt.Sprintf("REMOVE INDEX IF EXISTS `%s` ON TABLE `%s`", indexName, table)).Error
}

// RenameTable renames a table; each name is a table name or a model.
// SurrealDB has no rename, so in one transaction the table, its fields,
// indexes and events are defined under the new name, the records are copied
// keeping their ids (`old:5` becomes `new:5`), and the old table is removed.
// The id sequence of an auto-increment key continues where it was, and the
// foreign key constraints of other tables that refer to the table follow it.
// Views defined over the old table, live queries and changefeed history are
// not moved. It fails when the new table already exists.
func (m Migrator) RenameTable(oldName, newName interface{}) error {
	oldTable, err := m.tableNameOf(oldName)
	if err != nil {
		return err
	}
	newTable, err := m.tableNameOf(newName)
	if err != nil {
		return err
	}
	if oldTable == newTable {
		return nil
	}
	conn, err := m.conn()
	if err != nil {
		return err
	}
	type dbInfo struct {
		Tables    map[string]string `json:"tables"`
		Sequences map[string]string `json:"sequences"`
	}
	res, err := surrealdb.Query[dbInfo](m.ctx(), conn, "INFO FOR DB", nil)
	if err != nil || res == nil || len(*res) == 0 {
		return wrapError("query", "INFO FOR DB", err)
	}
	info := (*res)[0].Result
	tableDef, ok := info.Tables[oldTable]
	if !ok {
		return fmt.Errorf("rename table %s: table does not exist", oldTable)
	}
	if _, ok := info.Tables[newTable]; ok {
		return fmt.Errorf("rename table %s to %s: %s already exists", oldTable, newTable, newTable)
	}
	defs, err := m.tableDefs(oldTable)
	if err != nil {
		return err
	}
	fkEvents, err := m.foreignKeyEvents()
	if err != nil {
		return err
	}

	stmts := []string{retargetDefinition(tableDef, newTable)}
	for _, name := range sortedKeys(defs.Fields) {
		stmts = append(stmts, retargetDefinition(defs.Fields[name], newTable))
	}
	for _, name := range sortedKeys(defs.Indexes) {
		stmts = append(stmts, retargetDefinition(defs.Indexes[name], newTable))
	}
	if !isViewDefinition(tableDef) {
		insert := "INSERT"
		if strings.Contains(tableDef, "TYPE RELATION") {
			insert = "INSERT RELATION"
		}
		stmts = append(stmts, fmt.Sprintf("%s INTO %s (SELECT * FROM %s)", insert, quoteIdent(newTable), quoteIdent(oldTable)))
	}
	// Events after the copy, so that copying does not fire them.
	for _, name := range sortedKeys(defs.Events) {
		if parseForeignKeyEvent(defs.Events[name]) == nil {
			stmts = append(stmts, retargetDefinition(defs.Events[name], newTable))
		}
	}
	if oldSeq := sequenceName(oldTable); info.Sequences[oldSeq] != "" {
		// Read outside the transaction: sequence::nextval inside one makes
		// the COMMIT conflict with the sequence's own batch allocation.
		next, err := surrealdb.Query[int64](m.ctx(), conn, fmt.Sprintf("RETURN sequence::nextval(%s)", surrealString(oldSeq)), nil)
		if err != nil || next == nil || len(*next) == 0 {
			return wrapError("query", "sequence::nextval", err)
		}
		stmts = append(stmts,
			fmt.Sprintf("DEFINE SEQUENCE %s START %d", quoteIdent(sequenceName(newTable)), (*next)[0].Result),
			fmt.Sprintf("REMOVE SEQUENCE %s", quoteIdent(oldSeq)))
	}
	stmts = append(stmts, "REMOVE TABLE "+quoteIdent(oldTable))
	for _, ev := range fkEvents {
		if ev.FK.Table != oldTable && ev.FK.RefTable != oldTable {
			continue
		}
		fk := *ev.FK
		if fk.Table == oldTable {
			fk.Table = newTable
		}
		if fk.RefTable == oldTable {
			fk.RefTable = newTable
		}
		if ev.Name == fk.Name {
			stmts = append(stmts, fk.childEvent())
		} else if def := fk.parentEvent(); def != "" {
			stmts = append(stmts, def)
		}
	}
	for _, s := range stmts {
		if s == "" {
			return fmt.Errorf("rename table %s: cannot read its definitions", oldTable)
		}
	}
	if err := Transaction(m.DB, func(tx *Tx) error {
		for _, s := range stmts {
			tx.Exec(s, nil)
		}
		return nil
	}); err != nil {
		return err
	}
	if d, ok := m.DB.Dialector.(*Dialector); ok {
		if k, ok := d.keyTables.Load(oldTable); ok {
			d.keyTables.Store(newTable, k)
		}
	}
	return nil
}

// tableNameOf returns the table name of a model, or the name itself.
func (m Migrator) tableNameOf(value interface{}) (string, error) {
	if name, ok := value.(string); ok {
		return name, nil
	}
	var table string
	err := m.RunWithValue(value, func(stmt *gorm.Statement) error {
		table = stmt.Table
		return nil
	})
	if err == nil && table == "" {
		err = errors.New("no table name")
	}
	return table, err
}

// retargetDefinition rewrites a DEFINE TABLE / FIELD / INDEX / EVENT statement
// from INFO FOR TABLE so that it defines the same thing on table. It returns ""
// when the statement has an unexpected shape.
func retargetDefinition(def, table string) string {
	tokens := splitTopLevel(def)
	if len(tokens) < 3 || tokens[0] != "DEFINE" {
		return ""
	}
	if tokens[1] == "TABLE" {
		tokens[2] = quoteIdent(table)
		return strings.Join(tokens, " ")
	}
	for i := 3; i+1 < len(tokens); i++ {
		if tokens[i] != "ON" {
			continue
		}
		j := i + 1
		if tokens[j] == "TABLE" && j+1 < len(tokens) {
			j++
		}
		tokens[j] = quoteIdent(table)
		return strings.Join(tokens, " ")
	}
	return ""
}

// sortedKeys returns the keys of m in order.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
