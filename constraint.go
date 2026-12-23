package surrealdb

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/surrealdb/surrealdb.go/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// Foreign key constraints.
//
// SurrealDB has no FOREIGN KEY. The migrator emulates the constraints GORM
// declares for relationships (belongs-to, has-one, has-many, many2many join
// tables; tag `constraint:OnUpdate:CASCADE,OnDelete:SET NULL`) with events,
// named like GORM's constraints so HasConstraint / DropConstraint work:
//
//   - on the table that holds the foreign key, an event named after the
//     constraint (fk_<table>_<relation>) THROWs when a row is created, or its
//     foreign key changed, while no referenced row exists. Like SQL's MATCH
//     SIMPLE, a NULL/NONE foreign key column skips the check. The failure is
//     ErrForeignKeyViolation (and gorm.ErrForeignKeyViolated).
//   - on the referenced table, an event named <constraint>__parent runs the
//     OnDelete / OnUpdate action: CASCADE deletes or updates the referencing
//     rows, SET NULL and SET DEFAULT set their key to NONE (a DEFAULT clause
//     then applies), RESTRICT and NO ACTION THROW while rows still refer to
//     it. It is only defined when the tag asks for an action: without one,
//     deleting a referenced row is allowed (SQL would refuse it).
//
// Events run inside the writing statement's transaction, so a violation rolls
// the statement back. Schema clauses (ASSERT/VALUE/DEFAULT) are not used: on
// SurrealDB 4 they must not write, events may. Rows written before the
// constraint was defined are not checked. Record-link foreign keys
// (types.RecordID / record<T>) are checked with record::exists and get their
// delete action from the field's native REFERENCE clause instead.
//
// Each event carries the constraint as JSON in its COMMENT, so DropTable and
// RenameTable find and rewrite the events of other tables that refer to the
// table they change.

// fkCommentPrefix starts the COMMENT of every foreign key event.
const fkCommentPrefix = "gorm foreign key "

// fkParentSuffix names the event on the referenced table.
const fkParentSuffix = "__parent"

// foreignKey is a foreign key constraint as the migrator emulates it.
type foreignKey struct {
	Name       string   `json:"name"`
	Table      string   `json:"table"`
	Columns    []string `json:"columns"`
	RefTable   string   `json:"refTable"`
	RefColumns []string `json:"refColumns"`
	// RefKey is set when the referenced columns are exactly the referenced
	// table's primary key: entry j is the index into Columns of the j-th part
	// of the record key, so the parent is found with record::exists.
	RefKey []int `json:"refKey,omitempty"`
	// IDPart is set when the referenced table has a composite record key that
	// includes the `id` column but the constraint refers to only part of it
	// (tags(id) of tags:[1, 'ZH']): the position of `id` in the record key.
	IDPart *int `json:"idPart,omitempty"`
	// IntKey marks columns that hold a string referencing an integer key.
	IntKey     []bool `json:"intKey,omitempty"`
	RecordLink bool   `json:"recordLink,omitempty"`
	OnDelete   string `json:"onDelete,omitempty"`
	OnUpdate   string `json:"onUpdate,omitempty"`
}

// normalizeFKAction upper-cases a GORM OnDelete/OnUpdate setting and checks
// that it is one the migrator emulates.
func normalizeFKAction(a string) (string, error) {
	a = strings.ToUpper(strings.Join(strings.Fields(a), " "))
	switch a {
	case "", "CASCADE", "SET NULL", "SET DEFAULT", "RESTRICT", "NO ACTION":
		return a, nil
	}
	return "", fmt.Errorf("unsupported foreign key action %q", a)
}

// newForeignKey builds the emulation of a GORM relationship constraint whose
// foreign key columns live on table.
func newForeignKey(d *Dialector, c *schema.Constraint, table string) (*foreignKey, error) {
	if len(c.ForeignKeys) == 0 || len(c.ForeignKeys) != len(c.References) {
		return nil, fmt.Errorf("constraint %s has no foreign key columns", c.Name)
	}
	fk := &foreignKey{Name: c.Name, Table: table, RefTable: c.ReferenceSchema.Table}
	if c.ReferenceSchema == c.Schema {
		fk.RefTable = table // self-reference: honour a db.Table override
	}
	var err error
	if fk.OnDelete, err = normalizeFKAction(c.OnDelete); err != nil {
		return nil, fmt.Errorf("constraint %s: %w", c.Name, err)
	}
	if fk.OnUpdate, err = normalizeFKAction(c.OnUpdate); err != nil {
		return nil, fmt.Errorf("constraint %s: %w", c.Name, err)
	}
	intKey := false
	for i, f := range c.ForeignKeys {
		ref := c.References[i]
		fk.Columns = append(fk.Columns, f.DBName)
		fk.RefColumns = append(fk.RefColumns, ref.DBName)
		// Go kinds, not DataType: GORM gives a foreign key its reference's
		// DataType, while a Go string is still stored as a string.
		isInt := f.IndirectFieldType.Kind() == reflect.String && isIntegerKind(ref.IndirectFieldType.Kind())
		fk.IntKey = append(fk.IntKey, isInt)
		intKey = intKey || isInt
	}
	if !intKey {
		fk.IntKey = nil
	}
	if len(c.ForeignKeys) == 1 && (isRecordIDField(c.ForeignKeys[0]) ||
		(d != nil && strings.Contains(d.DataTypeOf(c.ForeignKeys[0]), "record"))) {
		fk.RecordLink = true
		return fk, nil
	}
	if pk := c.ReferenceSchema.PrimaryFields; len(pk) == len(c.References) && !hasRecordIDPrimaryKey(c.ReferenceSchema) {
		for _, p := range pk {
			idx := -1
			for i, ref := range c.References {
				if ref == p {
					idx = i
				}
			}
			if idx < 0 {
				fk.RefKey = nil
				break
			}
			fk.RefKey = append(fk.RefKey, idx)
		}
	}
	if fk.RefKey == nil {
		if p, ok := schemaKeyKind(c.ReferenceSchema).compositeIDIndex(); ok {
			fk.IDPart = &p
		}
	}
	return fk, nil
}

// comment is the COMMENT clause that identifies the events of fk.
func (fk *foreignKey) comment() string {
	b, _ := json.Marshal(fk)
	return "COMMENT " + surrealString(fkCommentPrefix+string(b))
}

// keyPart returns the position of column i in the referenced record key, or
// -1 when the referenced columns are not the record key.
func (fk *foreignKey) keyPart(i int) int {
	for j, c := range fk.RefKey {
		if c == i {
			return j
		}
	}
	return -1
}

// refValue is the SurrealQL value of referenced column i of the record in
// variable v ("$before", "$after") or, with v "", of the current row.
func (fk *foreignKey) refValue(v string, i int) string {
	col := fk.RefColumns[i]
	if col != "id" {
		if v == "" {
			return quoteIdent(col)
		}
		return v + "." + quoteIdent(col)
	}
	id := "id"
	if v != "" {
		id = v + ".id"
	}
	expr := "record::id(" + id + ")"
	if p := fk.keyPart(i); len(fk.RefKey) > 1 && p >= 0 {
		expr += fmt.Sprintf("[%d]", p)
	} else if fk.IDPart != nil {
		expr += fmt.Sprintf("[%d]", *fk.IDPart)
	}
	return expr
}

// childValue is foreign key column i of the record in variable v, cast to the
// referenced column's type.
func (fk *foreignKey) childValue(v string, i int) string {
	expr := v + "." + quoteIdent(fk.Columns[i])
	if i < len(fk.IntKey) && fk.IntKey[i] {
		expr = "<int> " + expr
	}
	return expr
}

// toChild converts a referenced value to the type of foreign key column i.
func (fk *foreignKey) toChild(i int, expr string) string {
	if i < len(fk.IntKey) && fk.IntKey[i] {
		return "<string> " + expr
	}
	return expr
}

// childEvent is the DEFINE EVENT that checks new and changed rows of the
// referencing table.
func (fk *foreignKey) childEvent() string {
	var changed, present []string
	for i, col := range fk.Columns {
		c := quoteIdent(col)
		changed = append(changed, fmt.Sprintf("$before.%s != $after.%s", c, c))
		present = append(present, fmt.Sprintf("$after.%s != NONE AND $after.%s != NULL", c, c))
		if i < len(fk.IntKey) && fk.IntKey[i] {
			// A Go string key left empty means "no reference".
			present = append(present, fmt.Sprintf("$after.%s != ''", c))
		}
	}
	when := fmt.Sprintf("$event != 'DELETE' AND ($event = 'CREATE' OR %s) AND %s",
		strings.Join(changed, " OR "), strings.Join(present, " AND "))

	var missing string
	switch {
	case fk.RecordLink:
		missing = fmt.Sprintf("!record::exists($after.%s)", quoteIdent(fk.Columns[0]))
	case len(fk.RefKey) == 1:
		missing = fmt.Sprintf("!record::exists(type::record(%s, %s))", surrealString(fk.RefTable), fk.childValue("$after", fk.RefKey[0]))
	case len(fk.RefKey) > 1:
		parts := make([]string, len(fk.RefKey))
		for j, i := range fk.RefKey {
			parts[j] = fk.childValue("$after", i)
		}
		missing = fmt.Sprintf("!record::exists(type::record(%s, [%s]))", surrealString(fk.RefTable), strings.Join(parts, ", "))
	default:
		conds := make([]string, len(fk.Columns))
		for i := range fk.Columns {
			conds[i] = fk.refValue("", i) + " = " + fk.childValue("$after", i)
		}
		missing = fmt.Sprintf("array::len(SELECT VALUE id FROM %s WHERE %s LIMIT 1) = 0",
			quoteIdent(fk.RefTable), strings.Join(conds, " AND "))
	}
	msg := fmt.Sprintf("foreign key constraint %s violated: %s(%s) refers to a missing %s row",
		fk.Name, fk.Table, strings.Join(fk.Columns, ", "), fk.RefTable)
	return fmt.Sprintf("DEFINE EVENT OVERWRITE %s ON %s WHEN %s THEN { IF %s { THROW %s } } %s",
		quoteIdent(fk.Name), quoteIdent(fk.Table), when, missing, surrealString(msg), fk.comment())
}

// childFilter matches the referencing rows of the referenced record in
// variable v.
func (fk *foreignKey) childFilter(v string) string {
	conds := make([]string, len(fk.Columns))
	for i, col := range fk.Columns {
		conds[i] = quoteIdent(col) + " = " + fk.toChild(i, fk.refValue(v, i))
	}
	return strings.Join(conds, " AND ")
}

// action is the SurrealQL that applies a delete ("$before" only) or update
// action to the referencing rows.
func (fk *foreignKey) action(a string, update bool) string {
	child := quoteIdent(fk.Table)
	where := fk.childFilter("$before")
	switch a {
	case "CASCADE":
		if !update {
			return fmt.Sprintf("DELETE %s WHERE %s;", child, where)
		}
		sets := make([]string, len(fk.Columns))
		for i, col := range fk.Columns {
			sets[i] = quoteIdent(col) + " = " + fk.toChild(i, fk.refValue("$after", i))
		}
		return fmt.Sprintf("UPDATE %s SET %s WHERE %s;", child, strings.Join(sets, ", "), where)
	case "SET NULL", "SET DEFAULT":
		sets := make([]string, len(fk.Columns))
		for i, col := range fk.Columns {
			sets[i] = quoteIdent(col) + " = NONE"
		}
		return fmt.Sprintf("UPDATE %s SET %s WHERE %s;", child, strings.Join(sets, ", "), where)
	case "RESTRICT", "NO ACTION":
		msg := fmt.Sprintf("foreign key constraint %s violated: %s row is still referenced from %s", fk.Name, fk.RefTable, fk.Table)
		return fmt.Sprintf("IF array::len(SELECT VALUE id FROM %s WHERE %s LIMIT 1) > 0 { THROW %s };", child, where, surrealString(msg))
	}
	return ""
}

// parentEvent is the DEFINE EVENT that applies the OnDelete / OnUpdate action
// on the referenced table, or "" when the constraint has no action.
func (fk *foreignKey) parentEvent() string {
	if fk.RecordLink {
		return ""
	}
	onDelete := fk.action(fk.OnDelete, false)
	onUpdate := ""
	var keyChanged []string
	for i, col := range fk.RefColumns {
		if col != "id" { // record ids never change
			keyChanged = append(keyChanged, fmt.Sprintf("%s != %s", fk.refValue("$before", i), fk.refValue("$after", i)))
		}
	}
	if len(keyChanged) > 0 {
		onUpdate = fk.action(fk.OnUpdate, true)
	}
	var when []string
	if onDelete != "" {
		when = append(when, "$event = 'DELETE'")
	}
	if onUpdate != "" {
		when = append(when, fmt.Sprintf("($event = 'UPDATE' AND (%s))", strings.Join(keyChanged, " OR ")))
	}
	var then string
	switch {
	case onDelete != "" && onUpdate != "":
		then = fmt.Sprintf("{ IF $event = 'DELETE' { %s } ELSE { %s } }", onDelete, onUpdate)
	case onDelete != "":
		then = "{ " + onDelete + " }"
	case onUpdate != "":
		then = "{ " + onUpdate + " }"
	default:
		return ""
	}
	return fmt.Sprintf("DEFINE EVENT OVERWRITE %s ON %s WHEN %s THEN %s %s",
		quoteIdent(fk.Name+fkParentSuffix), quoteIdent(fk.RefTable), strings.Join(when, " OR "), then, fk.comment())
}

// parseForeignKeyEvent returns the foreign key an event definition emulates,
// or nil for any other event.
func parseForeignKeyEvent(def string) *foreignKey {
	tokens := splitTopLevel(def)
	for i := len(tokens) - 2; i >= 0; i-- {
		if tokens[i] != "COMMENT" {
			continue
		}
		text, ok := unquoteLiteral(tokens[i+1])
		if !ok || !strings.HasPrefix(text, fkCommentPrefix) {
			return nil
		}
		var fk foreignKey
		if json.Unmarshal([]byte(strings.TrimPrefix(text, fkCommentPrefix)), &fk) != nil || fk.Name == "" {
			return nil
		}
		return &fk
	}
	return nil
}

// fkEvent is a foreign key event found in the database.
type fkEvent struct {
	Table string // table the event is defined on
	Name  string
	FK    *foreignKey
}

// foreignKeyEvents lists the foreign key events of every table.
func (m Migrator) foreignKeyEvents() ([]fkEvent, error) {
	tables, err := m.GetTables()
	if err != nil || len(tables) == 0 {
		return nil, err
	}
	conn, err := m.conn()
	if err != nil {
		return nil, err
	}
	var q strings.Builder
	for _, t := range tables {
		fmt.Fprintf(&q, "INFO FOR TABLE %s;\n", quoteIdent(t))
	}
	type info struct {
		Events map[string]string `json:"events"`
	}
	res, err := surrealdb.Query[info](m.ctx(), conn, q.String(), nil)
	if err != nil {
		return nil, wrapError("query", q.String(), err)
	}
	var out []fkEvent
	for i, r := range *res {
		if i >= len(tables) {
			break
		}
		names := make([]string, 0, len(r.Result.Events))
		for name := range r.Result.Events {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			if fk := parseForeignKeyEvent(r.Result.Events[name]); fk != nil {
				out = append(out, fkEvent{Table: tables[i], Name: name, FK: fk})
			}
		}
	}
	return out, nil
}

// defineForeignKey defines (or redefines) the events of a relationship
// constraint whose foreign key columns live on table.
func (m Migrator) defineForeignKey(c *schema.Constraint, table string) error {
	if c == nil || c.Schema == nil || c.ReferenceSchema == nil {
		return nil
	}
	if isEdgeModel(c.Schema.ModelType) || isEdgeModel(c.ReferenceSchema.ModelType) {
		return nil // edges link records natively (in/out)
	}
	d, _ := m.DB.Dialector.(*Dialector)
	fk, err := newForeignKey(d, c, table)
	if err != nil {
		return err
	}
	existing, err := m.getExistingTables()
	if err != nil {
		return err
	}
	// DEFINE EVENT on a missing table would create it schemaless.
	for _, t := range []struct {
		name string
		sch  *schema.Schema
	}{{fk.Table, c.Schema}, {fk.RefTable, c.ReferenceSchema}} {
		if _, ok := existing[t.name]; !ok {
			if err := m.createTable(&gorm.Statement{DB: m.DB, Table: t.name, Schema: t.sch}); err != nil {
				return err
			}
			existing[t.name] = ""
		}
	}
	if err := m.DB.Exec(fk.childEvent()).Error; err != nil {
		return fmt.Errorf("define foreign key %s on %s: %w", fk.Name, fk.Table, err)
	}
	if ev := fk.parentEvent(); ev != "" {
		if err := m.DB.Exec(ev).Error; err != nil {
			return fmt.Errorf("define foreign key %s on %s: %w", fk.Name, fk.RefTable, err)
		}
		return nil
	}
	// The constraint lost its actions: drop an older parent event.
	return m.DB.Exec(fmt.Sprintf("REMOVE EVENT IF EXISTS %s ON TABLE %s",
		quoteIdent(fk.Name+fkParentSuffix), quoteIdent(fk.RefTable))).Error
}

// defineForeignKeys defines the constraints of the statement's relationships
// that live on its table, as GORM's AutoMigrate does, unless
// DisableForeignKeyConstraintWhenMigrating or IgnoreRelationshipsWhenMigrating
// is set.
func (m Migrator) defineForeignKeys(stmt *gorm.Statement) error {
	if m.DB.DisableForeignKeyConstraintWhenMigrating || m.DB.IgnoreRelationshipsWhenMigrating {
		return nil
	}
	names := make([]string, 0, len(stmt.Schema.Relationships.Relations))
	for name := range stmt.Schema.Relationships.Relations {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rel := stmt.Schema.Relationships.Relations[name]
		if rel.Field.IgnoreMigration {
			continue
		}
		if c := rel.ParseConstraint(); c != nil && c.Schema == stmt.Schema {
			if err := m.defineForeignKey(c, stmt.Table); err != nil {
				return err
			}
		}
	}
	return nil
}

// referenceOnDelete returns the OnDelete action of the relationship
// constraint whose single foreign key column is field (a record link), or "".
func referenceOnDelete(field *schema.Field) string {
	if field == nil || field.Schema == nil {
		return ""
	}
	for _, rel := range field.Schema.Relationships.Relations {
		c := rel.ParseConstraint()
		if c == nil || c.Schema != field.Schema || len(c.ForeignKeys) != 1 || c.ForeignKeys[0] != field {
			continue
		}
		if a, err := normalizeFKAction(c.OnDelete); err == nil && a != "" {
			return a
		}
	}
	return ""
}

// removeForeignKeyEvent removes a foreign key event and, for the event on the
// referencing table, the action event on the referenced table.
func (m Migrator) removeForeignKeyEvent(table, name string, fk *foreignKey) error {
	if err := m.DB.Exec(fmt.Sprintf("REMOVE EVENT IF EXISTS %s ON TABLE %s", quoteIdent(name), quoteIdent(table))).Error; err != nil {
		return err
	}
	if fk != nil && name == fk.Name {
		return m.DB.Exec(fmt.Sprintf("REMOVE EVENT IF EXISTS %s ON TABLE %s",
			quoteIdent(fk.Name+fkParentSuffix), quoteIdent(fk.RefTable))).Error
	}
	return nil
}

// dropForeignKeysOf removes, from other tables, the foreign key events that
// refer to table (dropped): like DROP TABLE ... CASCADE, constraints that
// reference it go, and so do the action events it triggered.
func (m Migrator) dropForeignKeysOf(table string) error {
	events, err := m.foreignKeyEvents()
	if err != nil {
		return err
	}
	for _, ev := range events {
		if ev.Table != table && (ev.FK.Table == table || ev.FK.RefTable == table) {
			if err := m.DB.Exec(fmt.Sprintf("REMOVE EVENT IF EXISTS %s ON TABLE %s", quoteIdent(ev.Name), quoteIdent(ev.Table))).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// constraintTarget resolves a constraint name or relationship field name of
// value like GORM does.
func (m Migrator) constraintTarget(stmt *gorm.Statement, name string) (schema.ConstraintInterface, string) {
	return m.Migrator.GuessConstraintInterfaceAndTable(stmt, name)
}

// HasConstraint reports whether the constraint exists. name is a constraint
// name (fk_users_company, uni_users_email) or the relationship / field it is
// declared on ("Company"). Foreign keys are the events described in
// constraint.go; unique constraints are UNIQUE indexes.
func (m Migrator) HasConstraint(value interface{}, name string) bool {
	var found bool
	_ = m.RunWithValue(value, func(stmt *gorm.Statement) error {
		c, table := m.constraintTarget(stmt, name)
		if c != nil {
			name = c.GetName()
		}
		defs, err := m.tableDefs(table)
		if err != nil {
			return err
		}
		switch c.(type) {
		case *schema.UniqueConstraint:
			_, found = defs.Indexes[name]
		case *schema.Constraint, *schema.CheckConstraint:
			_, found = defs.Events[name]
		default:
			_, isEvent := defs.Events[name]
			_, isIndex := defs.Indexes[name]
			found = isEvent || isIndex
		}
		return nil
	})
	return found
}

// errCheckConstraint is returned for GORM `check:` constraints, whose SQL
// expressions SurrealDB cannot evaluate.
var errCheckConstraint = errors.New("surrealdb: CHECK constraints are not supported; use gorm:\"assert:<SurrealQL>\" on the field")

// CreateConstraint creates the constraint named name (or declared on the
// relationship / field name) of value: a foreign key becomes the events
// described in constraint.go, a unique constraint a UNIQUE index. GORM
// `check:` constraints are not supported (use an `assert:` tag).
func (m Migrator) CreateConstraint(value interface{}, name string) error {
	return m.RunWithValue(value, func(stmt *gorm.Statement) error {
		c, table := m.constraintTarget(stmt, name)
		switch c := c.(type) {
		case *schema.Constraint:
			return m.defineForeignKey(c, table)
		case *schema.UniqueConstraint:
			return m.defineIndex(table, &schema.Index{Name: c.Name, Class: "UNIQUE", Fields: []schema.IndexOption{{Field: c.Field}}}, true)
		case *schema.CheckConstraint:
			return fmt.Errorf("create constraint %s: %w", c.Name, errCheckConstraint)
		}
		return nil
	})
}

// DropConstraint removes the constraint named name (or declared on the
// relationship / field name) of value.
func (m Migrator) DropConstraint(value interface{}, name string) error {
	return m.RunWithValue(value, func(stmt *gorm.Statement) error {
		c, table := m.constraintTarget(stmt, name)
		if c != nil {
			name = c.GetName()
		}
		if _, ok := c.(*schema.UniqueConstraint); ok {
			return m.DB.Exec(fmt.Sprintf("REMOVE INDEX IF EXISTS %s ON TABLE %s", quoteIdent(name), quoteIdent(table))).Error
		}
		defs, err := m.tableDefs(table)
		if err != nil {
			return err
		}
		if def, ok := defs.Events[name]; ok {
			return m.removeForeignKeyEvent(table, name, parseForeignKeyEvent(def))
		}
		if c == nil {
			if _, ok := defs.Indexes[name]; ok {
				return m.DB.Exec(fmt.Sprintf("REMOVE INDEX IF EXISTS %s ON TABLE %s", quoteIdent(name), quoteIdent(table))).Error
			}
		}
		if fkc, ok := c.(*schema.Constraint); ok {
			// The child event is gone already; still drop a leftover action event.
			d, _ := m.DB.Dialector.(*Dialector)
			if fk, err := newForeignKey(d, fkc, table); err == nil {
				return m.removeForeignKeyEvent(table, fk.Name, fk)
			}
		}
		return nil
	})
}
