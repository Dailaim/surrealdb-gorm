package surrealdb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/fxamacker/cbor/v2"
	"github.com/surrealdb/surrealdb.go/v2"
	"gorm.io/gorm"
)

// ============================================================================
// Savepoints (gorm.SavePointerDialectorInterface)
//
// SurrealDB has no SAVEPOINT / ROLLBACK TO. GORM needs them for nested
// db.Transaction calls (and for tx.SavePoint / tx.RollbackTo), so the driver
// emulates them inside the open interactive transaction:
//
//   - SavePoint reads every record of every table of the database inside the
//     transaction (a snapshot of the state the transaction sees, own writes
//     included) and keeps it on the client, as raw CBOR.
//   - RollbackTo reads the state again and writes the difference back in the
//     same transaction: records created after the savepoint are deleted,
//     records changed or deleted after it are restored from the snapshot
//     (graph edges with INSERT RELATION). It repeats until the state equals
//     the snapshot, so effects of table events and of edge deletion caused by
//     the restore itself are undone too.
//
// Everything runs in the same interactive transaction, so other sessions never
// see the intermediate states and the final COMMIT contains exactly the writes
// that were not rolled back. If a RollbackTo cannot restore the snapshot, the
// whole transaction is cancelled and every later statement and Commit fail:
// writes that should have been rolled back are never committed.
//
// The cost is a full read of the database per savepoint, so it is bounded by
// Dialector.SavePointMaxRecords. Limits: schema changes (DEFINE/REMOVE) are
// not rolled back; restored records are written again, so fields with a
// VALUE clause (e.g. `VALUE time::now()`) are recomputed and table events and
// changefeeds see the restore writes; side effects outside the database (e.g.
// http:: calls from events) cannot be undone; records the session cannot
// SELECT are not covered (use a root, namespace or database user).
// ============================================================================

// DefaultSavePointMaxRecords is the default of Dialector.SavePointMaxRecords.
const DefaultSavePointMaxRecords = 10000

// ErrSavePointTooLarge is returned by SavePoint (and so by a nested
// db.Transaction) when the database holds more records than
// Dialector.SavePointMaxRecords allows to snapshot.
var ErrSavePointTooLarge = errors.New("surrealdb: database too large for an emulated savepoint")

// ErrSavePointsDisabled is returned by SavePoint when
// Dialector.SavePointMaxRecords is negative.
var ErrSavePointsDisabled = errors.New("surrealdb: savepoints are disabled (Dialector.SavePointMaxRecords < 0)")

var _ gorm.SavePointerDialectorInterface = (*Dialector)(nil)

// SavePoint implements gorm.SavePointerDialectorInterface: it marks a point of
// the open transaction that RollbackTo can return to. GORM calls it for every
// nested db.Transaction. See the package notes above for how it is emulated
// and its cost; with gorm.Session{DisableNestedTransaction: true} nested
// transactions run without savepoints.
func (d *Dialector) SavePoint(tx *gorm.DB, name string) error {
	t, ok := savepointTx(tx)
	if !ok {
		return errors.New("surrealdb: SavePoint needs an open transaction (db.Begin or db.Transaction)")
	}
	limit := d.SavePointMaxRecords
	if limit < 0 {
		return ErrSavePointsDisabled
	}
	if limit == 0 {
		limit = DefaultSavePointMaxRecords
	}
	return t.savePoint(statementContext(tx, t), name, limit)
}

// RollbackTo implements gorm.SavePointerDialectorInterface: it undoes every
// write of the transaction made after SavePoint(name). Savepoints created
// after it are discarded; the named one stays. If the state cannot be
// restored, the transaction is cancelled and its Commit fails.
func (d *Dialector) RollbackTo(tx *gorm.DB, name string) error {
	t, ok := savepointTx(tx)
	if !ok {
		return errors.New("surrealdb: RollbackTo needs an open transaction (db.Begin or db.Transaction)")
	}
	return t.rollbackTo(statementContext(tx, t), name)
}

// savepointTx returns the driver transaction behind tx's connection, looking
// through gorm's PrepareStmt wrappers.
func savepointTx(tx *gorm.DB) (*surrealTx, bool) {
	if tx == nil || tx.Statement == nil {
		return nil, false
	}
	pool := tx.Statement.ConnPool
	for {
		switch p := pool.(type) {
		case *surrealTx:
			return p, p != nil
		case *gorm.PreparedStmtTX:
			pool = p.Tx
		default:
			return nil, false
		}
	}
}

func statementContext(tx *gorm.DB, t *surrealTx) context.Context {
	if tx.Statement.Context != nil {
		return tx.Statement.Context
	}
	return t.ctx
}

// savepoint is one SavePoint of a transaction.
type savepoint struct {
	name string
	snap *dbSnapshot
}

// dbSnapshot is the content of every table at one point of a transaction.
type dbSnapshot struct {
	tables map[string]*tableSnapshot
}

// tableSnapshot holds the records of one table as raw CBOR, keyed by the raw
// CBOR of their id. SurrealDB encodes a value deterministically (object keys
// sorted), so equal bytes mean an unchanged record.
type tableSnapshot struct {
	relation bool // TYPE RELATION: records are graph edges
	normal   bool // TYPE NORMAL: records are never edges
	rows     map[string]cbor.RawMessage
	order    []string // keys in the server's order
}

func (t *surrealTx) savePoint(ctx context.Context, name string, limit int) error {
	if err := t.usable(); err != nil {
		return err
	}
	t.spMu.Lock()
	defer t.spMu.Unlock()
	var prev *dbSnapshot
	if n := len(t.savepoints); n > 0 {
		prev = t.savepoints[n-1].snap
	}
	snap, err := takeSnapshot(ctx, t.sdkTx, limit, prev)
	if err != nil {
		if errors.Is(err, ErrSavePointTooLarge) {
			return fmt.Errorf("savepoint %q: %w: it holds more than %d records (Dialector.SavePointMaxRecords); "+
				"SurrealDB has no native savepoints and the driver snapshots the database to emulate them. "+
				"Raise the limit, or run nested transactions without savepoints with gorm.Session{DisableNestedTransaction: true}",
				name, ErrSavePointTooLarge, limit)
		}
		return wrapError("savepoint", "", err)
	}
	t.savepoints = append(t.savepoints, savepoint{name: name, snap: snap})
	return nil
}

func (t *surrealTx) rollbackTo(ctx context.Context, name string) error {
	if err := t.usable(); err != nil {
		return err
	}
	t.spMu.Lock()
	defer t.spMu.Unlock()
	i := len(t.savepoints) - 1
	for ; i >= 0 && t.savepoints[i].name != name; i-- {
	}
	if i < 0 {
		return fmt.Errorf("surrealdb: savepoint %q does not exist", name)
	}
	if err := restoreSnapshot(ctx, t.sdkTx, t.savepoints[i].snap); err != nil {
		err = fmt.Errorf("surrealdb: rollback to savepoint %q failed, transaction cancelled: %w", name, err)
		t.abort(err)
		return err
	}
	t.savepoints = t.savepoints[:i+1]
	return nil
}

// viewDefinition matches a table defined as a view (DEFINE TABLE ... AS
// SELECT ...): its records are computed by the server and cannot be written.
var viewDefinition = regexp.MustCompile(`(?i)\bAS\s+SELECT\b`)

// takeSnapshot reads every record of every table (views excepted) through tx.
// With limit > 0 it fails with ErrSavePointTooLarge past limit records. Rows
// equal to those of prev share its memory.
func takeSnapshot(ctx context.Context, tx *surrealdb.Transaction, limit int, prev *dbSnapshot) (*dbSnapshot, error) {
	info, err := surrealdb.Query[cbor.RawMessage](ctx, tx, "INFO FOR DB", nil)
	if err != nil {
		return nil, err
	}
	if info == nil || len(*info) == 0 || (*info)[0].Status != "OK" {
		return nil, statusOf("INFO FOR DB", info)
	}
	var dbInfo struct {
		Tables map[string]string `cbor:"tables"`
	}
	if err := cbor.Unmarshal((*info)[0].Result, &dbInfo); err != nil {
		return nil, fmt.Errorf("surrealdb: decode INFO FOR DB: %w", err)
	}
	names := make([]string, 0, len(dbInfo.Tables))
	for name, def := range dbInfo.Tables {
		if !viewDefinition.MatchString(def) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	snap := &dbSnapshot{tables: make(map[string]*tableSnapshot, len(names))}
	if len(names) == 0 {
		return snap, nil
	}

	var q strings.Builder
	params := make(map[string]any, len(names)+1)
	for i, name := range names {
		fmt.Fprintf(&q, "SELECT * FROM type::table($sg_t%d)", i)
		if limit > 0 {
			q.WriteString(" LIMIT $sg_lim")
		}
		q.WriteString(";\n")
		params[fmt.Sprintf("sg_t%d", i)] = name
	}
	if limit > 0 {
		params["sg_lim"] = limit + 1
	}
	res, err := surrealdb.Query[cbor.RawMessage](ctx, tx, q.String(), params)
	if err != nil {
		return nil, err
	}
	if res == nil || len(*res) != len(names) {
		return nil, fmt.Errorf("surrealdb: snapshot returned %d results for %d tables", lenResults(res), len(names))
	}
	total := 0
	for i, name := range names {
		r := (*res)[i]
		if r.Status != "OK" {
			return nil, newStatusError("savepoint", q.String(), r.Status, decodeRaw(r.Result))
		}
		var rows []cbor.RawMessage
		if err := cbor.Unmarshal(r.Result, &rows); err != nil {
			return nil, fmt.Errorf("surrealdb: decode records of %s: %w", name, err)
		}
		total += len(rows)
		if limit > 0 && total > limit {
			return nil, ErrSavePointTooLarge
		}
		def := strings.ToUpper(dbInfo.Tables[name])
		ts := &tableSnapshot{
			relation: strings.Contains(def, "TYPE RELATION"),
			normal:   strings.Contains(def, "TYPE NORMAL"),
			rows:     make(map[string]cbor.RawMessage, len(rows)),
			order:    make([]string, 0, len(rows)),
		}
		var old *tableSnapshot
		if prev != nil {
			old = prev.tables[name]
		}
		for _, row := range rows {
			id, err := recordIDBytes(row)
			if err != nil {
				return nil, fmt.Errorf("surrealdb: record of %s: %w", name, err)
			}
			if old != nil {
				if o, ok := old.rows[id]; ok && bytes.Equal(o, row) {
					row = o
				}
			}
			if _, dup := ts.rows[id]; !dup {
				ts.order = append(ts.order, id)
			}
			ts.rows[id] = row
		}
		snap.tables[name] = ts
	}
	return snap, nil
}

// recordIDBytes returns the raw CBOR of a record's id field.
func recordIDBytes(row cbor.RawMessage) (string, error) {
	var m map[string]cbor.RawMessage
	if err := cbor.Unmarshal(row, &m); err != nil {
		return "", err
	}
	id, ok := m["id"]
	if !ok {
		return "", errors.New("no id field")
	}
	return string(id), nil
}

// isEdgeRow reports whether a record has graph edge endpoints (in and out).
func isEdgeRow(row cbor.RawMessage) bool {
	var m map[string]cbor.RawMessage
	if err := cbor.Unmarshal(row, &m); err != nil {
		return false
	}
	_, in := m["in"]
	_, out := m["out"]
	return in && out
}

// snapshotDiff is what must be written to turn the current state back into
// a snapshot.
type snapshotDiff struct {
	del   []cbor.RawMessage // ids of records created after the snapshot
	ins   []cbor.RawMessage // records deleted after the snapshot
	rel   []cbor.RawMessage // edges deleted after the snapshot
	upd   []cbor.RawMessage // records changed after the snapshot
	empty bool
}

// diffSnapshots compares the current state cur with the target snapshot.
func diffSnapshots(target, cur *dbSnapshot) snapshotDiff {
	var d snapshotDiff
	names := make([]string, 0, len(cur.tables))
	for name := range cur.tables {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		c := cur.tables[name]
		t := target.tables[name]
		for _, id := range c.order {
			if t == nil {
				d.del = append(d.del, cbor.RawMessage(id))
				continue
			}
			if _, ok := t.rows[id]; !ok {
				d.del = append(d.del, cbor.RawMessage(id))
			}
		}
	}
	names = names[:0]
	for name := range target.tables {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t := target.tables[name]
		c := cur.tables[name]
		for _, id := range t.order {
			row := t.rows[id]
			var now cbor.RawMessage
			if c != nil {
				now = c.rows[id]
			}
			switch {
			case now == nil:
				if t.relation || (!t.normal && isEdgeRow(row)) {
					d.rel = append(d.rel, row)
				} else {
					d.ins = append(d.ins, row)
				}
			case !bytes.Equal(now, row):
				d.upd = append(d.upd, row)
			}
		}
	}
	d.empty = len(d.del)+len(d.ins)+len(d.rel)+len(d.upd) == 0
	return d
}

// restorePasses bounds how often restoreSnapshot re-reads and re-applies the
// difference (events and edge deletion triggered by a pass are undone by the
// next one).
const restorePasses = 4

// restoreSnapshot writes the difference between the current state and snap
// through tx until they are equal.
func restoreSnapshot(ctx context.Context, tx *surrealdb.Transaction, snap *dbSnapshot) error {
	for pass := 0; pass < restorePasses; pass++ {
		cur, err := takeSnapshot(ctx, tx, 0, snap)
		if err != nil {
			return err
		}
		d := diffSnapshots(snap, cur)
		if d.empty {
			return nil
		}
		var q strings.Builder
		params := map[string]any{}
		if len(d.del) > 0 {
			q.WriteString("DELETE $sg_del;\n")
			params["sg_del"] = d.del
		}
		if len(d.ins) > 0 {
			q.WriteString("INSERT $sg_ins;\n")
			params["sg_ins"] = d.ins
		}
		if len(d.rel) > 0 {
			q.WriteString("INSERT RELATION $sg_rel;\n")
			params["sg_rel"] = d.rel
		}
		if len(d.upd) > 0 {
			q.WriteString("FOR $sg_r IN $sg_upd { UPDATE $sg_r.id CONTENT $sg_r; };\n")
			params["sg_upd"] = d.upd
		}
		res, err := surrealdb.Query[cbor.RawMessage](ctx, tx, q.String(), params)
		if err != nil {
			return err
		}
		if res != nil {
			for _, r := range *res {
				if r.Status != "OK" {
					return newStatusError("rollback to savepoint", q.String(), r.Status, decodeRaw(r.Result))
				}
			}
		}
	}
	return fmt.Errorf("the database did not return to the savepoint state after %d passes (table events keep changing it?)", restorePasses)
}

// statusOf reports a missing or failed single-statement result.
func statusOf(query string, res *[]surrealdb.QueryResult[cbor.RawMessage]) error {
	if res == nil || len(*res) == 0 {
		return fmt.Errorf("surrealdb: %s returned no result", query)
	}
	r := (*res)[0]
	return newStatusError("savepoint", query, r.Status, decodeRaw(r.Result))
}

// decodeRaw decodes a raw CBOR error detail for an error message.
func decodeRaw(raw cbor.RawMessage) interface{} {
	var v interface{}
	if err := cbor.Unmarshal(raw, &v); err != nil {
		return string(raw)
	}
	return v
}
