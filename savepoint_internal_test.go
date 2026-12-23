package surrealdb

import (
	"testing"

	"github.com/fxamacker/cbor/v2"
)

// detEnc encodes maps with sorted keys. The server sends each record with a
// stable key order, which the snapshot diff relies on; cbor.Marshal of a Go map
// uses random order, so the same row could differ byte-wise between two
// snapshots and show up as a spurious update.
var detEnc, _ = cbor.CoreDetEncOptions().EncMode()

func spTable(t *testing.T, relation, normal bool, rows ...map[string]any) *tableSnapshot {
	t.Helper()
	ts := &tableSnapshot{relation: relation, normal: normal, rows: map[string]cbor.RawMessage{}}
	for _, r := range rows {
		raw, err := detEnc.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		id, err := recordIDBytes(raw)
		if err != nil {
			t.Fatal(err)
		}
		ts.rows[id] = raw
		ts.order = append(ts.order, id)
	}
	return ts
}

func TestDiffSnapshots(t *testing.T) {
	target := &dbSnapshot{tables: map[string]*tableSnapshot{
		"a": spTable(t, false, false,
			map[string]any{"id": "a1", "v": 1},
			map[string]any{"id": "a2", "v": 2},
			map[string]any{"id": "a3", "v": 3},
			map[string]any{"id": "e1", "in": "a1", "out": "a2"}),
		"rel": spTable(t, true, false, map[string]any{"id": "r1", "x": 1}),
		"n":   spTable(t, false, true, map[string]any{"id": "n1", "in": 1, "out": 2}),
	}}
	cur := &dbSnapshot{tables: map[string]*tableSnapshot{
		"a": spTable(t, false, false,
			map[string]any{"id": "a1", "v": 1},  // unchanged
			map[string]any{"id": "a2", "v": 20}, // changed
			map[string]any{"id": "a4", "v": 4}), // created; a3 and e1 deleted
		"new": spTable(t, false, false, map[string]any{"id": "x1"}), // new table
	}}
	d := diffSnapshots(target, cur)
	if d.empty {
		t.Fatal("diff is empty")
	}
	if len(d.del) != 2 || len(d.upd) != 1 || len(d.ins) != 2 || len(d.rel) != 2 {
		t.Fatalf("del=%d upd=%d ins=%d rel=%d, want 2 1 2 2", len(d.del), len(d.upd), len(d.ins), len(d.rel))
	}
	// a3 and n1 (TYPE NORMAL, even with in/out) are plain inserts; e1 (in/out
	// in a TYPE ANY table) and r1 (TYPE RELATION) are edges.
	ids := func(rows []cbor.RawMessage) map[string]bool {
		out := map[string]bool{}
		for _, r := range rows {
			var m map[string]any
			_ = cbor.Unmarshal(r, &m)
			out[m["id"].(string)] = true
		}
		return out
	}
	if in := ids(d.ins); !in["a3"] || !in["n1"] {
		t.Errorf("ins = %v", in)
	}
	if rel := ids(d.rel); !rel["e1"] || !rel["r1"] {
		t.Errorf("rel = %v", rel)
	}
	if d := diffSnapshots(target, target); !d.empty {
		t.Error("diff of a snapshot with itself is not empty")
	}
}
