package surrealdb

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// joinColumn is one column of a decoded joined row, in projection order.
type joinColumn struct {
	name string
	val  interface{}
}

// joinRow is one decoded row of an emulated join query.
type joinRow struct {
	cols  []joinColumn
	base  map[string]interface{} // default projection: the base row without joined data
	assoc map[string]interface{} // association join objects by relation name
}

// joinDecode assigns the result of an emulated join query (buildJoinQuerySQL)
// to the destination. It reports false when the statement is not a join
// query it decodes, so executeSQL decodes the result as usual.
func joinDecode(db *gorm.DB, d *Dialector, result interface{}) (handled bool) {
	defer func() {
		if r := recover(); r != nil {
			db.AddError(fmt.Errorf("%w: decoding the result: %v", errJoin, r))
			handled = true
		}
	}()
	v, ok := db.Statement.Settings.Load(joinPlanKey)
	if !ok {
		return false
	}
	plan := v.(*joinPlan)
	if !plan.decode || db.Statement.Dest == nil {
		return false
	}
	list, ok := result.([]interface{})
	if !ok {
		return false
	}
	rows := make([]joinRow, 0, len(list))
	for _, item := range list {
		row, ok := plan.decodeRow(d, item)
		if !ok {
			return false
		}
		rows = append(rows, row)
	}

	destVal := reflect.ValueOf(db.Statement.Dest)
	if destVal.Kind() != reflect.Pointer {
		return false
	}
	for destVal.Kind() == reflect.Pointer {
		if destVal.IsNil() {
			return false
		}
		destVal = destVal.Elem()
	}
	ctx := db.Statement.Context

	switch destVal.Kind() {
	case reflect.Struct:
		if len(rows) > 0 {
			plan.assignStruct(db, ctx, destVal, rows[0])
		}
		return true
	case reflect.Map:
		if len(rows) > 0 && destVal.Type().Key().Kind() == reflect.String {
			if destVal.IsNil() {
				destVal.Set(reflect.MakeMap(destVal.Type()))
			}
			rows[0].setMap(destVal)
		}
		return true
	case reflect.Slice:
		et := destVal.Type().Elem()
		isPtr := et.Kind() == reflect.Pointer
		if isPtr {
			et = et.Elem()
		}
		out := reflect.MakeSlice(destVal.Type(), 0, len(rows))
		for _, row := range rows {
			elem := reflect.New(et).Elem()
			switch {
			case et.Kind() == reflect.Struct && et != timeType && !reflect.PointerTo(et).Implements(scannerType):
				plan.assignStruct(db, ctx, elem, row)
			case et.Kind() == reflect.Map && et.Key().Kind() == reflect.String:
				elem.Set(reflect.MakeMap(et))
				row.setMap(elem)
			default: // Pluck: the first column
				if len(row.cols) == 0 {
					continue
				}
				pv, ok := pluckValue(et, row.cols[0].val)
				if !ok {
					continue
				}
				elem.Set(pv)
			}
			if isPtr {
				out = reflect.Append(out, elem.Addr())
			} else {
				out = reflect.Append(out, elem)
			}
		}
		destVal.Set(out)
		return true
	}
	return false
}

// decodeRow splits one result row into its columns and association objects.
func (p *joinPlan) decodeRow(d *Dialector, item interface{}) (joinRow, bool) {
	var row joinRow
	var assoc map[string]interface{}
	if p.segments != nil {
		parts, ok := item.([]interface{})
		if !ok {
			return row, false
		}
		n := len(p.segments)
		if p.assocLast && len(parts) == n+1 {
			assoc, _ = parts[n].(map[string]interface{})
		}
		for i := 0; i < n && i < len(parts); i++ {
			m, ok := parts[i].(map[string]interface{})
			if !ok {
				continue // a left join without a match: no columns
			}
			if p.segments[i].base {
				m = p.withoutJoinKeys(m)
			}
			row.cols = append(row.cols, sortedColumns(jsonNormalize(m))...)
		}
	} else {
		m, ok := item.(map[string]interface{})
		if !ok {
			return row, false
		}
		assoc = m
		row.base = jsonNormalize(p.withoutJoinKeys(m))
		row.cols = sortedColumns(row.base)
	}
	if len(p.roots) > 0 && assoc != nil {
		row.assoc = map[string]interface{}{}
		for _, n := range p.roots {
			row.assoc[n.key] = normalizeAssoc(d, n, assoc[n.key])
		}
	}
	return row, true
}

func (p *joinPlan) withoutJoinKeys(m map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(m))
	for k, v := range m {
		if !p.dropKeys[k] {
			out[k] = v
		}
	}
	return out
}

// normalizeAssoc maps the record id of an association object (and of its
// nested joins) to the plain key its model holds, then JSON-normalizes it.
func normalizeAssoc(d *Dialector, n *joinNode, v interface{}) interface{} {
	m, ok := v.(map[string]interface{})
	if !ok {
		return nil
	}
	if rid, ok := asSDKRecordID(m["id"]); ok {
		if key, ok := plainKey(rid, schemaKeyKind(n.rel.FieldSchema)); ok {
			m["id"] = key
		}
	}
	plain := make(map[string]interface{}, len(m))
	for k, val := range m {
		plain[k] = val
	}
	for _, c := range n.children {
		delete(plain, c.key)
	}
	norm := jsonNormalize(plain)
	for _, c := range n.children {
		norm[c.key] = normalizeAssoc(d, c, m[c.key])
	}
	return norm
}

// jsonNormalize round-trips m through JSON, the form assignSchemaFields reads.
func jsonNormalize(m map[string]interface{}) map[string]interface{} {
	b, err := json.Marshal(m)
	if err != nil {
		return m
	}
	var out map[string]interface{}
	if json.Unmarshal(b, &out) != nil || out == nil {
		return m
	}
	return out
}

func sortedColumns(m map[string]interface{}) []joinColumn {
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	cols := make([]joinColumn, len(names))
	for i, k := range names {
		cols[i] = joinColumn{name: k, val: m[k]}
	}
	return cols
}

func (r joinRow) setMap(mv reflect.Value) {
	et := mv.Type().Elem()
	for _, c := range r.cols {
		v := reflect.ValueOf(c.val)
		switch {
		case c.val == nil:
			mv.SetMapIndex(reflect.ValueOf(c.name), reflect.Zero(et))
		case v.Type().AssignableTo(et):
			mv.SetMapIndex(reflect.ValueOf(c.name), v)
		}
	}
}

// assignStruct sets the fields of rv from a joined row: the columns by GORM
// column name — the n-th column of a name goes to the n-th field of that
// name, as gorm.Scan does for `users.*, pets.*` — then the joined
// associations.
func (p *joinPlan) assignStruct(db *gorm.DB, ctx context.Context, rv reflect.Value, row joinRow) {
	sch := destSchema(db, rv.Type())
	if sch == nil {
		if row.base != nil {
			if b, err := json.Marshal(row.base); err == nil {
				_ = json.Unmarshal(b, rv.Addr().Interface())
			}
		}
		return
	}
	if row.base != nil {
		if b, err := json.Marshal(row.base); err == nil {
			_ = json.Unmarshal(b, rv.Addr().Interface())
		}
		assignSchemaFields(ctx, sch, rv, row.base)
	} else {
		seen := map[string]int{}
		for _, c := range row.cols {
			n := seen[c.name]
			seen[c.name] = n + 1
			if f := nthField(sch, c.name, n); f != nil {
				assignSchemaFields(ctx, &schema.Schema{Fields: []*schema.Field{f}}, rv, map[string]interface{}{c.name: c.val})
			}
		}
	}
	for _, n := range p.roots {
		rel := n.rel
		if sch != db.Statement.Schema {
			r, ok := sch.Relationships.Relations[n.key]
			if !ok {
				continue
			}
			rel = r
		}
		assignJoinedAssoc(ctx, n, rel, rv, row.assoc[n.key])
	}
}

// nthField returns the n-th (0-based) readable field whose column is name,
// or the field found by name when there is only one.
func nthField(sch *schema.Schema, name string, n int) *schema.Field {
	if n == 0 {
		if f := sch.LookUpField(name); f != nil && f.Readable && f.DBName != "" {
			return f
		}
	}
	for _, f := range sch.Fields {
		if f.DBName == name && f.Readable {
			if n == 0 {
				return f
			}
			n--
		}
	}
	return nil
}

// assignJoinedAssoc sets the association field of parent from the joined
// object v (nil: no related row → zero value / nil pointer).
func assignJoinedAssoc(ctx context.Context, n *joinNode, rel *schema.Relationship, parent reflect.Value, v interface{}) {
	fv := rel.Field.ReflectValueOf(ctx, parent)
	if !fv.CanSet() {
		return
	}
	m, ok := v.(map[string]interface{})
	if !ok {
		fv.Set(reflect.Zero(fv.Type()))
		return
	}
	target := fv
	if fv.Kind() == reflect.Pointer {
		nv := reflect.New(fv.Type().Elem())
		fv.Set(nv)
		target = nv.Elem()
	} else {
		target.Set(reflect.Zero(target.Type()))
	}
	if target.Kind() != reflect.Struct {
		return
	}
	assignSchemaFields(ctx, rel.FieldSchema, target, m)
	for _, c := range n.children {
		assignJoinedAssoc(ctx, c, c.rel, target, m[c.key])
	}
}
