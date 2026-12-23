package surrealdb

import (
	"database/sql/driver"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/schema"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// Integer auto-increment primary keys (gorm.Model).
//
// A model whose primary key is an integer field with GORM's auto-increment
// flag — gorm.Model's `ID uint gorm:"primarykey"`, or any
// `ID int|int64|uint... gorm:"primaryKey;autoIncrement"` — is stored at the
// record id `table:N`: the record id IS the integer (record_key.go maps every
// integer key that way). Creating such a value with a zero ID takes N from a
// SurrealDB sequence, `<table>_id_seq` (DEFINE SEQUENCE, defined by AutoMigrate
// and, idempotently, by the create statement itself), server-side in the same
// query as the INSERT, so a batch of any size is one round trip. The integer
// is written back into the struct (or the map).
//
// Explicitly set ids are kept. The sequence never hands out an id that is
// already taken: the allocating statement skips sequence values whose record
// exists and asks for more until it has enough (so explicit ids behave like
// MySQL's AUTO_INCREMENT, not like a Postgres serial that collides later).
// Like any sequence, values are not reused after a failed or rolled-back
// create, so ids can have gaps.
//
// Reads turn the record id back into the plain key (`users:5` → 5) for tables
// whose primary key is a plain value, and `id` comparisons against plain values
// (`WHERE id = ?`, `id IN ?`, `First(&u, 5)`, `Delete(&User{}, 5)`) are
// rewritten to record ids (see mapKeyComparisons), so foreign keys stay plain
// integers (`user_id = 5`).

// sequenceName is the SurrealDB sequence that allocates the ids of table.
func sequenceName(table string) string { return table + "_id_seq" }

// autoIncrementField returns the integer auto-increment primary key of sch, or
// nil: the single primary key, or the auto-increment part of a composite key
// (GORM marks an integer `ID` in `ID + Locale` as auto-increment too; the
// record id is then `table:[id, locale]`, see compositeRecordKey).
func autoIncrementField(sch *schema.Schema) *schema.Field {
	if sch == nil || len(sch.PrimaryFields) == 0 {
		return nil
	}
	for _, f := range sch.PrimaryFields {
		if f.AutoIncrement && !isRecordIDField(f) && isIntegerKind(f.IndirectFieldType.Kind()) {
			return f
		}
	}
	return nil
}

func isIntegerKind(k reflect.Kind) bool {
	return k >= reflect.Int && k <= reflect.Uint64
}

// keyKind classifies a table by its primary key, for the read-side mapping.
type keyKind uint8

const (
	keyUnknown keyKind = iota
	keyRecord          // RecordID primary key (models.BaseModel): ids stay record ids
	keyInteger         // single integer primary key: users:5 reads as 5
	keyString          // single string primary key: users:⟨en⟩ reads as "en"

	// keyCompositeID + i: a composite primary key whose part i is the column
	// `id` (`blogs:[1, 'ZH']` for ID + Locale): the record id is the only `id`
	// such a record has, so `id` reads as part i and comparisons on `id`
	// compare record::id(id)[i] (compositeIDRefs). The other key columns are
	// stored as ordinary fields too.
	keyCompositeID keyKind = 16
)

// compositeIDIndex returns i for keyCompositeID + i.
func (k keyKind) compositeIDIndex() (int, bool) {
	if k < keyCompositeID {
		return 0, false
	}
	return int(k - keyCompositeID), true
}

// schemaKeyKind returns how sch's records are keyed. Only a single primary key
// whose column is `id` maps the record id back to a plain value; other key
// columns are stored as ordinary fields as well (record_key.go).
func schemaKeyKind(sch *schema.Schema) keyKind {
	if sch != nil && len(sch.PrimaryFields) > 1 {
		for i, f := range sch.PrimaryFields {
			if f.DBName == "id" && !isRecordIDField(f) && i < 64 {
				return keyCompositeID + keyKind(i)
			}
		}
		return keyUnknown
	}
	if sch == nil || len(sch.PrimaryFields) != 1 {
		return keyUnknown
	}
	f := sch.PrimaryFields[0]
	if isRecordIDField(f) {
		return keyRecord
	}
	if f.DBName != "id" {
		return keyUnknown
	}
	k := f.IndirectFieldType.Kind()
	switch {
	case isIntegerKind(k):
		return keyInteger
	case k == reflect.String:
		return keyString
	}
	return keyUnknown
}

// noteSchema remembers how table is keyed (see keyKind), so results and raw
// rows of that table can map record ids back to plain keys even when the
// statement that reads them has no model.
func (d *Dialector) noteSchema(sch *schema.Schema, table string) {
	if d == nil || sch == nil {
		return
	}
	if table == "" {
		table = sch.Table
	}
	if table == "" {
		return
	}
	if k := schemaKeyKind(sch); k != keyUnknown {
		if old, ok := d.keyTables.Load(table); !ok || old.(keyKind) != k {
			d.keyTables.Store(table, k)
		}
	}
}

// noteStatement calls noteSchema for the statement's model and table.
func noteStatement(db *gorm.DB) {
	if db == nil || db.Statement == nil || db.Statement.Schema == nil {
		return
	}
	if d, ok := db.Dialector.(*Dialector); ok {
		d.noteSchema(db.Statement.Schema, db.Statement.Table)
	}
}

// tableKeyKind returns what noteSchema recorded for table.
func (d *Dialector) tableKeyKind(table string) keyKind {
	if d == nil {
		return keyUnknown
	}
	if v, ok := d.keyTables.Load(table); ok {
		return v.(keyKind)
	}
	return keyUnknown
}

// statementKeyKind returns how the statement's table is keyed: by its model,
// else by what noteSchema recorded for the table.
func statementKeyKind(db *gorm.DB) keyKind {
	if k := schemaKeyKind(db.Statement.Schema); k != keyUnknown {
		return k
	}
	d, _ := db.Dialector.(*Dialector)
	return d.tableKeyKind(db.Statement.Table)
}

// asSDKRecordID returns v as an SDK record id when it is one (by value or
// pointer, SDK or types.RecordID).
func asSDKRecordID(v interface{}) (*sdkModels.RecordID, bool) {
	switch x := v.(type) {
	case sdkModels.RecordID:
		return &x, true
	case *sdkModels.RecordID:
		return x, x != nil
	case TypesM.RecordID:
		return &x.RecordID, true
	case *TypesM.RecordID:
		if x == nil {
			return nil, false
		}
		return &x.RecordID, true
	}
	return nil, false
}

// plainKey returns the key of a record id as the plain value a model field of
// kind k holds (an int64 for integer keys, the string for string keys).
func plainKey(rid *sdkModels.RecordID, k keyKind) (interface{}, bool) {
	if i, ok := k.compositeIDIndex(); ok {
		parts, isArr := rid.ID.([]interface{})
		if !isArr || i >= len(parts) {
			return nil, false
		}
		if n, err := TypesM.ToInt64(parts[i]); err == nil {
			return n, true
		}
		return parts[i], parts[i] != nil
	}
	switch k {
	case keyInteger:
		if n, err := TypesM.ToInt64(rid.ID); err == nil {
			return n, true
		}
	case keyString:
		if s, ok := rid.ID.(string); ok {
			return s, true
		}
	}
	return nil, false
}

// unwrapRecordKeys replaces, in a query result, the `id` of every record whose
// table has a plain primary key (noteSchema) with that key: {id: users:5} →
// {id: 5}. destKind, when not keyUnknown, applies to the top-level rows too
// (the destination's id field is a plain value), whatever their table. Nested
// objects (FETCHed records) are mapped by their own table. The result is
// changed in place where possible and returned.
func (d *Dialector) unwrapRecordKeys(v interface{}, destKind keyKind) interface{} {
	return d.unwrapKeys(v, destKind, 0)
}

func (d *Dialector) unwrapKeys(v interface{}, destKind keyKind, depth int) interface{} {
	if depth > 16 {
		return v
	}
	switch x := v.(type) {
	case []interface{}:
		for i := range x {
			x[i] = d.unwrapKeys(x[i], destKind, depth)
		}
		return x
	case []map[string]interface{}:
		for i := range x {
			d.unwrapKeys(x[i], destKind, depth)
		}
		return x
	case map[string]interface{}:
		if rid, ok := asSDKRecordID(x["id"]); ok {
			k := d.tableKeyKind(rid.Table)
			if _, composite := rid.ID.([]interface{}); composite && k < keyCompositeID {
				k = keyUnknown // an array id maps only through its table's composite key
			} else if (k == keyUnknown || k == keyRecord) && depth == 0 {
				k = destKind
			}
			if key, ok := plainKey(rid, k); ok {
				x["id"] = key
			}
		}
		for name, val := range x {
			switch val.(type) {
			case map[string]interface{}, []interface{}:
				x[name] = d.unwrapKeys(val, keyUnknown, depth+1)
			}
		}
		return x
	}
	return v
}

// destKeyKind returns how the destination of a query holds its `id` (keyUnknown
// when it is a RecordID or there is no such field). The statement's schema is
// used when the destination is the model; a different struct (Scan into a DTO)
// is parsed.
func destKeyKind(db *gorm.DB) keyKind {
	stmt := db.Statement
	t := reflect.TypeOf(stmt.Dest)
	for t != nil && (t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array) {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return keyUnknown
	}
	sch := stmt.Schema
	if sch == nil || sch.ModelType != t {
		parsed := &gorm.Statement{DB: db}
		if err := parsed.Parse(reflect.New(t).Interface()); err != nil || parsed.Schema == nil {
			return keyUnknown
		}
		sch = parsed.Schema
	}
	f := sch.LookUpField("id")
	if f == nil || isRecordIDField(f) {
		return keyUnknown
	}
	switch k := f.IndirectFieldType.Kind(); {
	case isIntegerKind(k):
		return keyInteger
	case k == reflect.String:
		return keyString
	}
	return keyUnknown
}

// ---------------------------------------------------------------------------
// id comparisons
// ---------------------------------------------------------------------------

// The record id is the only `id` a SurrealDB record has, so `id = 5` never
// matches anything as is. mapKeyComparisons finds `id` compared with bound
// values in a built statement and replaces integer values (and string values,
// for tables with a string key) with the record id `table:value`, the table
// being the column's qualifier or the statement's table. That covers
// First(&u, 5), Find(&us, []int{1, 2}), Where("id = ?", 5),
// Where("id IN ?", ids), Where(&User{ID: 5}), map conditions, Delete(&User{}, 5)
// and GORM's preload / association queries (`id IN (...)`). Comparisons with
// <, <=, >, >= keep working because integer record ids of one table order
// numerically.

var (
	// idCmpRe: [`table`.]`id` <op> $pN — the boundary before it is checked by hand.
	idCmpRe = regexp.MustCompile("(?:`?([A-Za-z_][A-Za-z0-9_]*)`?\\.)?`?\\b[iI][dD]\\b`?\\s*(=|!=|<>|<=|>=|<|>)\\s*\\$p(\\d+)\\b")
	// idInRe: [`table`.]`id` [NOT] IN ($p1,$p2) or [$p1, $p2].
	idInRe = regexp.MustCompile("(?:`?([A-Za-z_][A-Za-z0-9_]*)`?\\.)?`?\\b[iI][dD]\\b`?\\s+(?i:NOT\\s+)?(?i:IN)\\s*[\\(\\[]\\s*(\\$p\\d+(?:\\s*,\\s*\\$p\\d+)*)\\s*[\\)\\]]")
	// fromTableRe finds the first FROM / UPDATE / DELETE target table.
	fromTableRe = regexp.MustCompile("(?i)\\b(?:FROM|UPDATE|DELETE)\\s+(?:ONLY\\s+)?`?([A-Za-z_][A-Za-z0-9_]*)`?")
)

// mapKeyComparisons rewrites the statement's vars as described above. It is
// idempotent (mapped vars are record ids).
func mapKeyComparisons(db *gorm.DB) {
	stmt := db.Statement
	if stmt == nil || len(stmt.Vars) == 0 || stmt.SQL.Len() == 0 {
		return
	}
	d, _ := db.Dialector.(*Dialector)
	sql := stmt.SQL.String()
	table := stmt.Table
	if table == "" {
		if m := fromTableRe.FindStringSubmatch(sql); m != nil {
			table = m[1]
		}
	}
	mapVar := func(qual string, pos, idx int) {
		if idx < 1 || idx > len(stmt.Vars) {
			return
		}
		t := qual
		if t == "" {
			t = tableAt(sql, pos, table)
		}
		if t == "" {
			return
		}
		if t == stmt.Table && stmt.Schema != nil && len(stmt.Schema.PrimaryFields) > 1 {
			return // composite key: `id` is one part of an array record id
		}
		if rid := keyRecordID(d, t, stmt.Vars[idx-1]); rid != nil {
			stmt.Vars[idx-1] = rid
		}
	}
	for _, m := range idCmpRe.FindAllStringSubmatchIndex(sql, -1) {
		if !idBoundaryOK(sql, m[0]) {
			continue
		}
		qual := ""
		if m[2] >= 0 {
			qual = sql[m[2]:m[3]]
		}
		idx, _ := strconv.Atoi(sql[m[6]:m[7]])
		mapVar(qual, m[0], idx)
	}
	for _, m := range idInRe.FindAllStringSubmatchIndex(sql, -1) {
		if !idBoundaryOK(sql, m[0]) {
			continue
		}
		qual := ""
		if m[2] >= 0 {
			qual = sql[m[2]:m[3]]
		}
		for _, ph := range placeholderRe.FindAllStringSubmatch(sql[m[4]:m[5]], -1) {
			idx, _ := strconv.Atoi(ph[1])
			mapVar(qual, m[0], idx)
		}
	}
}

// tableAt returns the table an unqualified column at pos belongs to: the
// FROM table of the (sub)query that contains pos, or fallback (the
// statement's table, e.g. for UPDATE / DELETE targets).
func tableAt(sql string, pos int, fallback string) string {
	depth := 0
	for i := pos - 1; i >= 0; i-- {
		switch sql[i] {
		case ')':
			depth++
		case '(':
			if depth > 0 {
				depth--
			}
			// depth 0: leaving the enclosing group; keep looking outwards.
		case 'F', 'f':
			if depth == 0 && wordAt(sql, i, "FROM") {
				if m := fromTableRe.FindStringSubmatch(sql[i:]); m != nil {
					return m[1]
				}
			}
		}
	}
	return fallback
}

// idBoundaryOK reports whether the match at i starts a column reference (not
// the tail of `user_id`, a path `a.id` is handled by the qualifier group).
func idBoundaryOK(sql string, i int) bool {
	if i == 0 {
		return true
	}
	c := sql[i-1]
	return !isIdentByte(c) && c != '.' && c != '$' && c != '`'
}

// keyRecordID returns the record id table:v for a plain id value v, or nil
// when v stays as it is (already a record id, nil, or a type that is not a
// key of that table).
func keyRecordID(d *Dialector, table string, v interface{}) *sdkModels.RecordID {
	if v == nil {
		return nil
	}
	if _, ok := asSDKRecordID(v); ok {
		return nil
	}
	if _, isExpr := v.(clause.Expression); isExpr {
		return nil
	}
	if _, composite := d.tableKeyKind(table).compositeIDIndex(); composite {
		return nil // `id` is one part of an array id: compositeIDRefs
	}
	if valuer, ok := v.(driver.Valuer); ok { // sql.NullInt64 foreign keys
		dv, err := valuer.Value()
		if err != nil || dv == nil {
			return nil
		}
		v = dv
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		rv = rv.Elem()
	}
	switch k := rv.Kind(); {
	case isIntegerKind(k):
		if key := recordKeyValue(rv.Interface()); key != nil {
			return &sdkModels.RecordID{Table: table, ID: key}
		}
	case k == reflect.String:
		if d.tableKeyKind(table) == keyString {
			return &sdkModels.RecordID{Table: table, ID: rv.String()}
		}
	}
	return nil
}

// coerceConditionValues converts integer values compared with a string field
// in the statement's WHERE clause (clause.Eq / clause.IN on a schema column)
// to strings. GORM gives a foreign key the data type of the key it references
// but keeps the Go value: a polymorphic `OwnerID string` holds "7" for the
// owner 7, and GORM looks it up with the owner's integer id. SQL databases
// convert; SurrealDB compares 7 and "7" as different values. It also expands
// composite-key IN lists (expandMultiColumnIN), in nested groups too.
func coerceConditionValues(stmt *gorm.Statement) {
	if stmt == nil {
		return
	}
	c, ok := stmt.Clauses["WHERE"]
	if !ok {
		return
	}
	where, ok := c.Expression.(clause.Where)
	if !ok {
		return
	}
	where.Exprs = rewriteConditions(stmt, where.Exprs)
	c.Expression = where
	stmt.Clauses["WHERE"] = c
}

// rewriteConditions returns exprs (copied, nested AND / OR / NOT groups
// included) with the rewrites of coerceConditionValues and
// expandMultiColumnIN applied.
func rewriteConditions(stmt *gorm.Statement, exprs []clause.Expression) []clause.Expression {
	out := make([]clause.Expression, len(exprs))
	for i, e := range exprs {
		out[i] = rewriteCondition(stmt, e)
	}
	return out
}

func rewriteCondition(stmt *gorm.Statement, e clause.Expression) clause.Expression {
	switch x := e.(type) {
	case clause.AndConditions:
		x.Exprs = rewriteConditions(stmt, x.Exprs)
		return x
	case clause.OrConditions:
		x.Exprs = rewriteConditions(stmt, x.Exprs)
		return x
	case clause.NotConditions:
		x.Exprs = rewriteConditions(stmt, x.Exprs)
		return x
	case clause.Where:
		x.Exprs = rewriteConditions(stmt, x.Exprs)
		return x
	case clause.IN:
		if cols, ok := x.Column.([]clause.Column); ok {
			return expandMultiColumnIN(cols, x.Values)
		}
		if f := stringFieldOf(stmt, x.Column); f != nil {
			vals := make([]interface{}, len(x.Values))
			for j, v := range x.Values {
				vals[j] = v
				if s, ok := integerAsString(v); ok {
					vals[j] = s
				}
			}
			x.Values = vals
		}
		return x
	case clause.Eq:
		if f := stringFieldOf(stmt, x.Column); f != nil {
			if s, ok := integerAsString(x.Value); ok {
				x.Value = s
			}
		}
		return x
	}
	return e
}

// expandMultiColumnIN rewrites a composite-key IN, which GORM builds as
// `(a, b) IN ((1, 2), (3, 4))` (not SurrealQL), into
// `(a = 1 AND b = 2) OR (a = 3 AND b = 4)`. An empty list matches nothing.
func expandMultiColumnIN(cols []clause.Column, values []interface{}) clause.Expression {
	var ors []clause.Expression
	for _, v := range values {
		tuple, ok := v.([]interface{})
		if !ok || len(tuple) != len(cols) {
			return clause.IN{Column: cols, Values: values}
		}
		ands := make([]clause.Expression, len(cols))
		for i, col := range cols {
			ands[i] = clause.Eq{Column: col, Value: tuple[i]}
		}
		ors = append(ors, clause.And(ands...))
	}
	if len(ors) == 0 {
		return clause.Expr{SQL: "false"}
	}
	if len(ors) == 1 {
		return ors[0]
	}
	return clause.Or(ors...)
}

// stringFieldOf returns the schema field a condition column names when it
// holds a Go string, or nil.
func stringFieldOf(stmt *gorm.Statement, col interface{}) *schema.Field {
	if stmt.Schema == nil {
		return nil
	}
	var name, table string
	switch c := col.(type) {
	case clause.Column:
		if c.Raw {
			return nil
		}
		name, table = c.Name, c.Table
	case string:
		name = c
	default:
		return nil
	}
	if table != "" && table != clause.CurrentTable && table != stmt.Table {
		return nil
	}
	f := stmt.Schema.LookUpField(name)
	if f == nil || f.DBName == "" || f.IndirectFieldType.Kind() != reflect.String {
		return nil
	}
	return f
}

// integerAsString formats an integer value (of any integer kind) as a string.
func integerAsString(v interface{}) (string, bool) {
	rv := reflect.ValueOf(v)
	switch {
	case !rv.IsValid():
		return "", false
	case rv.Kind() >= reflect.Int && rv.Kind() <= reflect.Int64:
		return strconv.FormatInt(rv.Int(), 10), true
	case rv.Kind() >= reflect.Uint && rv.Kind() <= reflect.Uint64:
		return strconv.FormatUint(rv.Uint(), 10), true
	}
	return "", false
}

// ---------------------------------------------------------------------------
// aggregates over id
// ---------------------------------------------------------------------------

// idAggregateRe matches an SQL aggregate over the bare id column.
var idAggregateRe = regexp.MustCompile("(?i)\\b(max|min|sum|avg)\\s*\\(\\s*(?:`?[A-Za-z_][A-Za-z0-9_]*`?\\.)?`?id`?\\s*\\)")

// rewriteIDAggregates makes max(id), min(id), sum(id) and avg(id) work on a
// table with integer keys: they aggregate record::id(id), the integer, not the
// record id (math::max over record ids is -Inf / NONE).
func rewriteIDAggregates(sql string) string {
	if !strings.Contains(strings.ToLower(sql), "id") {
		return sql
	}
	return idAggregateRe.ReplaceAllString(sql, "$1(record::id(id))")
}

// ---------------------------------------------------------------------------
// allocation on create
// ---------------------------------------------------------------------------

// maxAllocAttempts bounds the allocation retries; each retry doubles the number
// of sequence values asked for, so even a long run of explicitly taken ids is
// skipped in a few round trips.
const maxAllocAttempts = 24

// insertWithSequence inserts rows into table, giving every row whose slot is
// set an id from the table's sequence (see the file comment). rows that
// already carry their record id (rows[i]["id"]) keep it. extraKey is the
// primary key column when it is not `id` (it gets the integer too). It returns
// the records the INSERT returned and, per row, the allocated id (0 when the
// row had its own).
func insertWithSequence(db *gorm.DB, d *Dialector, table, extraKey string, rows []map[string]interface{}, need []bool, oc clause.OnConflict, hasConflict bool, sch *schema.Schema) ([]interface{}, []int64, error) {
	slots := make([]int, len(rows)) // index into the allocated ids; -1: the row has its own id
	n := 0
	for i := range rows {
		slots[i] = -1
		if need[i] {
			slots[i] = n
			n++
		}
	}
	params := map[string]interface{}{
		"sg_rows": rows,
		"sg_slot": slots,
		"sg_seq":  sequenceName(table),
		"sg_tb":   table,
		"sg_need": n,
	}
	insert, err := insertSQL(sch, table, oc, hasConflict, params)
	if err != nil {
		return nil, nil, err
	}
	keyExt := "{id: $sg_free[$sg_slot[$i]]}"
	if extraKey != "" && extraKey != "id" {
		keyExt = fmt.Sprintf("{id: $sg_free[$sg_slot[$i]], %s: $sg_free[$sg_slot[$i]]}", quoteIdent(extraKey))
	}
	if key := compositeRecordKey(sch, extraKey); key != "" {
		keyExt = "{id: type::record($sg_tb, " + key + ")}"
		if extraKey != "id" {
			keyExt = fmt.Sprintf("{id: type::record($sg_tb, %s), %s: $sg_free[$sg_slot[$i]]}", key, quoteIdent(extraKey))
		}
	}
	query := fmt.Sprintf("DEFINE SEQUENCE IF NOT EXISTS %s START 1;\n"+
		"LET $sg_free = array::repeat(0, $sg_ask).map(|$x| sequence::nextval($sg_seq)).filter(|$v| !record::exists(type::record($sg_tb, $v)));\n"+
		"LET $data = $sg_rows.map(|$r, $i| IF $sg_slot[$i] < 0 { $r } ELSE { $r.extend(%s) });\n"+
		"IF $sg_free.len() >= $sg_need { %s } ELSE { NONE };\n"+
		"$sg_free;",
		quoteIdent(sequenceName(table)), keyExt, insert)

	ask := n
	for attempt := 0; attempt < maxAllocAttempts; attempt++ {
		params["sg_ask"] = ask
		setCreateLog(db.Statement, inlineParams(query, params, false))
		res, err := execTxQuery(db, d, query, params)
		if err != nil {
			return nil, nil, err
		}
		if res == nil || len(*res) < 2 {
			return nil, nil, fmt.Errorf("surrealdb: id allocation for %s returned %d results", table, lenResults(res))
		}
		for _, r := range *res {
			if r.Status != "OK" {
				return nil, nil, newStatusError("insert", query, r.Status, r.Result)
			}
		}
		inserted := (*res)[len(*res)-2].Result
		free := asRecordList((*res)[len(*res)-1].Result)
		if inserted == nil || len(free) < n {
			ask *= 2 // ids taken by explicit keys: ask for more
			continue
		}
		ids := make([]int64, len(rows))
		for i := range rows {
			if need[i] {
				ids[i], _ = TypesM.ToInt64(free[slots[i]])
			}
		}
		return asRecordList(inserted), ids, nil
	}
	return nil, nil, fmt.Errorf("surrealdb: could not allocate %d ids from sequence %s: the values it returned are taken", n, sequenceName(table))
}

// createMapDests returns the map values of a map create (one map, a pointer
// to one, or a slice of them), so allocated ids can be written into them like
// GORM does for maps.
func createMapDests(dest interface{}) []map[string]interface{} {
	switch v := dest.(type) {
	case map[string]interface{}:
		return []map[string]interface{}{v}
	case *map[string]interface{}:
		if v != nil {
			return []map[string]interface{}{*v}
		}
	case []map[string]interface{}:
		return v
	case *[]map[string]interface{}:
		if v != nil {
			return *v
		}
	}
	return nil
}

func lenResults[T any](res *[]T) int {
	if res == nil {
		return 0
	}
	return len(*res)
}

// reportResult fills the result of gorm.WithResult() (generics API) with the
// statement's RowsAffected, as GORM's own callbacks do.
func reportResult(db *gorm.DB) {
	if db.Statement != nil && db.Statement.Result != nil {
		db.Statement.Result.RowsAffected = db.RowsAffected
		db.Statement.Result.Result = driverResult{Rows: db.RowsAffected}
	}
}
