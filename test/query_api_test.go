package surrealdb_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"

	"github.com/dailaim/surrealdb-gorm/v2"
	"github.com/dailaim/surrealdb-gorm/v2/types"
)

// Integration tests for surrealdb.Query / QueryAs / ResultAs (query.go).

func cleanQueryTables(t *testing.T, db *gorm.DB, tables ...string) {
	t.Helper()
	drop := func() {
		for _, tb := range tables {
			_, _ = surrealdb.Query(db, "REMOVE TABLE IF EXISTS "+tb, nil)
		}
	}
	drop()
	t.Cleanup(drop)
}

func TestQueryOneTypedResultPerStatement(t *testing.T) {
	db := quietDB(t)
	cleanQueryTables(t, db, "qa_person")

	res, err := surrealdb.Query(db, `
		RETURN [3];
		RETURN 3;
		CREATE qa_person:1 SET n = 1;
		CREATE qa_person:⟨1⟩ SET n = 2;
		SELECT VALUE id FROM qa_person ORDER BY n;
		RETURN NONE;
		RETURN NULL;
		RETURN -2;
		RETURN 1.5;
		RETURN 'text'`, nil)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if err := res.Err(); err != nil {
		t.Fatalf("statement failed: %v", err)
	}
	if len(res) != 10 {
		t.Fatalf("got %d results, want 10", len(res))
	}
	for i, r := range res {
		if r.Status != "OK" || r.Err != nil {
			t.Errorf("res[%d] = %+v", i, r)
		}
	}
	if !reflect.DeepEqual(res[0].Result, []any{int64(3)}) {
		t.Errorf("RETURN [3] = %#v, want a one-element array", res[0].Result)
	}
	if res[1].Result != int64(3) {
		t.Errorf("RETURN 3 = %#v", res[1].Result)
	}
	ids, ok := res[4].Result.([]any)
	if !ok || len(ids) != 2 {
		t.Fatalf("SELECT VALUE id = %#v", res[4].Result)
	}
	intKey, ok1 := ids[0].(sdkModels.RecordID)
	strKey, ok2 := ids[1].(sdkModels.RecordID)
	if !ok1 || !ok2 {
		t.Fatalf("record ids are %T, %T; want models.RecordID", ids[0], ids[1])
	}
	if intKey.Table != "qa_person" || intKey.ID != int64(1) {
		t.Errorf("qa_person:1 = %#v", intKey)
	}
	if strKey.Table != "qa_person" || strKey.ID != "1" {
		t.Errorf("qa_person:⟨1⟩ = %#v", strKey)
	}
	if res[5].Result != sdkModels.None {
		t.Errorf("RETURN NONE = %#v, want models.None", res[5].Result)
	}
	if res[6].Result != nil {
		t.Errorf("RETURN NULL = %#v, want nil", res[6].Result)
	}
	if res[7].Result != int64(-2) || res[8].Result != 1.5 || res[9].Result != "text" {
		t.Errorf("scalars = %T %#v, %T %#v, %T %#v", res[7].Result, res[7].Result, res[8].Result, res[8].Result, res[9].Result, res[9].Result)
	}
}

func TestQueryStatementErrorsAreTyped(t *testing.T) {
	db := quietDB(t)

	res, err := surrealdb.Query(db, `
		RETURN 1;
		THROW 'boom';
		SELECT * FROM qa_never_defined_table;
		SELECT * FROM sleep(1s) TIMEOUT 50ms;
		RETURN 2`, nil)
	if err != nil {
		t.Fatalf("Query: %v (statement failures must not fail the call)", err)
	}
	if len(res) != 5 {
		t.Fatalf("got %d results, want 5", len(res))
	}
	if res[0].Err != nil || res[0].Result != int64(1) || res[4].Err != nil || res[4].Result != int64(2) {
		t.Errorf("statements around the failures: %+v, %+v", res[0], res[4])
	}
	for i, want := range map[int]error{1: surrealdb.ErrThrown, 2: surrealdb.ErrTableNotFound, 3: surrealdb.ErrQueryTimeout} {
		if res[i].Status != "ERR" || res[i].Result != nil {
			t.Errorf("res[%d] = %+v, want status ERR and no result", i, res[i])
		}
		assertSentinel(t, res[i].Err, want)
		if _, err := surrealdb.ResultAs[int](res[i]); !errors.Is(err, want) {
			t.Errorf("ResultAs(res[%d]) = %v, want %v", i, err, want)
		}
	}
	joined := res.Err()
	for _, want := range []error{surrealdb.ErrThrown, surrealdb.ErrTableNotFound, surrealdb.ErrQueryTimeout} {
		if !errors.Is(joined, want) {
			t.Errorf("res.Err() does not match %v: %v", want, joined)
		}
	}
	if _, err := surrealdb.QueryAs[int](db, "THROW 'first'; RETURN 1", nil); !errors.Is(err, surrealdb.ErrThrown) {
		t.Errorf("QueryAs with a failed statement = %v, want ErrThrown", err)
	}
}

func TestQueryParseErrorFailsTheCall(t *testing.T) {
	db := quietDB(t)
	res, err := surrealdb.Query(db, "RETURN 1; SELEC nonsense FROM", nil)
	if res != nil {
		t.Errorf("results = %+v, want nil", res)
	}
	assertSentinel(t, err, surrealdb.ErrParse)
}

func TestQueryVariables(t *testing.T) {
	db := quietDB(t)
	when := time.Date(2026, 3, 4, 5, 6, 7, 800, time.UTC)
	rid := types.NewRecordID("qa_person", "ana")

	res, err := surrealdb.Query(db, "RETURN $when; RETURN $rid; RETURN $nested.d; RETURN type::of($dur)", map[string]any{
		"when":   when,
		"rid":    rid,
		"nested": map[string]any{"d": types.Duration{Duration: 90 * time.Second}},
		"dur":    types.Duration{Duration: time.Second},
	})
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if err := res.Err(); err != nil {
		t.Fatalf("statement failed: %v", err)
	}
	gotWhen, err := surrealdb.ResultAs[time.Time](res[0])
	if err != nil || !gotWhen.Equal(when) {
		t.Errorf("RETURN $when = %v, %v; want %v", gotWhen, err, when)
	}
	gotRID, err := surrealdb.ResultAs[*types.RecordID](res[1])
	if err != nil || gotRID == nil || gotRID.String() != rid.String() {
		t.Errorf("RETURN $rid = %v, %v; want %v", gotRID, err, rid)
	}
	if d, ok := res[2].Result.(sdkModels.CustomDuration); !ok || d.Duration != 90*time.Second {
		t.Errorf("RETURN $nested.d = %#v, want a 90s models.CustomDuration", res[2].Result)
	}
	if res[3].Result != "duration" {
		t.Errorf("type::of($dur) = %#v, want \"duration\"", res[3].Result)
	}

	// LET variables live for one call only.
	if _, err := surrealdb.Query(db, "LET $qa_leak = 1; RETURN $qa_leak", nil); err != nil {
		t.Fatalf("LET: %v", err)
	}
	res, err = surrealdb.Query(db, "RETURN $qa_leak", nil)
	if err != nil || len(res) != 1 || res[0].Result != sdkModels.None {
		t.Errorf("a LET variable leaked into the next call: %+v, %v", res, err)
	}
}

func TestQueryAs(t *testing.T) {
	db := quietDB(t)
	cleanQueryTables(t, db, "qa_people")

	nums, err := surrealdb.QueryAs[[]int](db, "RETURN [1, 2, 3]", nil)
	if err != nil || !reflect.DeepEqual(nums, []int{1, 2, 3}) {
		t.Errorf("QueryAs[[]int] = %v, %v", nums, err)
	}

	type person struct {
		ID   *types.RecordID `json:"id"`
		Name string          `json:"name"`
		Age  int             `json:"age"`
	}
	people, err := surrealdb.QueryAs[[]person](db, `
		CREATE qa_people:ana SET name = 'Ana', age = 31;
		CREATE qa_people:bo SET name = 'Bo', age = 17;
		SELECT * FROM qa_people WHERE age >= $min ORDER BY name`, map[string]any{"min": 18})
	if err != nil {
		t.Fatalf("QueryAs[[]person]: %v", err)
	}
	if len(people) != 1 || people[0].Name != "Ana" || people[0].Age != 31 ||
		people[0].ID == nil || people[0].ID.String() != "qa_people:ana" {
		t.Errorf("QueryAs[[]person] = %+v", people)
	}

	count, err := surrealdb.QueryAs[int](db, "RETURN count(SELECT * FROM qa_people)", nil)
	if err != nil || count != 2 {
		t.Errorf("QueryAs[int] = %v, %v", count, err)
	}
	if _, err := surrealdb.QueryAs[int](db, "RETURN 1; SELEC nonsense FROM", nil); !errors.Is(err, surrealdb.ErrParse) {
		t.Errorf("QueryAs with a parse error = %v, want ErrParse", err)
	}
}

func TestQueryRunsInsideTransaction(t *testing.T) {
	db := quietDB(t)
	cleanQueryTables(t, db, "qa_acc")
	if _, err := surrealdb.Query(db, "DEFINE TABLE qa_acc SCHEMALESS", nil); err != nil {
		t.Fatalf("define: %v", err)
	}
	countOutside := func() int {
		n, err := surrealdb.QueryAs[int](db, "RETURN count(SELECT * FROM qa_acc)", nil)
		if err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}

	// The second run uses gorm's PrepareStmt mode; each run adds one record.
	for committed, prepare := range []bool{false, true} {
		session := db.Session(&gorm.Session{PrepareStmt: prepare})
		err := session.Transaction(func(tx *gorm.DB) error {
			res, err := surrealdb.Query(tx, "CREATE qa_acc SET p = $p; SELECT * FROM qa_acc", map[string]any{"p": prepare})
			if err != nil {
				return err
			}
			if err := res.Err(); err != nil {
				return err
			}
			if rows, _ := res[1].Result.([]any); len(rows) != committed+1 {
				t.Errorf("prepare=%v: the transaction does not see its own write: %#v", prepare, res[1].Result)
			}
			if n := countOutside(); n != committed {
				t.Errorf("prepare=%v: uncommitted write visible outside the transaction (%d rows)", prepare, n)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("prepare=%v: transaction: %v", prepare, err)
		}
	}
	if n := countOutside(); n != 2 {
		t.Errorf("after commit: %d rows, want 2", n)
	}

	// Rolled back: the write is gone.
	err := db.Transaction(func(tx *gorm.DB) error {
		if _, err := surrealdb.Query(tx, "CREATE qa_acc SET p = 'rollback'", nil); err != nil {
			return err
		}
		return errors.New("roll back")
	})
	if err == nil || countOutside() != 2 {
		t.Errorf("rollback: err=%v, rows=%d", err, countOutside())
	}

	// A finished transaction refuses further statements.
	tx := db.Begin()
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit: %v", err)
	}
	if _, err := surrealdb.Query(tx, "RETURN 1", nil); err == nil {
		t.Error("Query on a committed transaction did not fail")
	}
}

func TestQueryTransactionBlock(t *testing.T) {
	db := quietDB(t)
	cleanQueryTables(t, db, "qa_block")
	if _, err := surrealdb.Query(db, "DEFINE TABLE qa_block SCHEMALESS", nil); err != nil {
		t.Fatalf("define: %v", err)
	}
	res, err := surrealdb.Query(db, `
		BEGIN;
		CREATE qa_block:1;
		CREATE qa_block:1;
		COMMIT;
		RETURN count(SELECT * FROM qa_block)`, nil)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if res.Err() == nil {
		t.Error("the failed block reported no error")
	}
	// The statement that failed is ErrRecordExists; the ones the block
	// abandoned are ErrNotExecuted.
	if !errors.Is(res[2].Err, surrealdb.ErrRecordExists) {
		t.Errorf("res[2].Err = %v, want ErrRecordExists", res[2].Err)
	}
	assertSentinel(t, res[1].Err, surrealdb.ErrNotExecuted)
	if last := res[len(res)-1]; last.Err != nil || last.Result != int64(0) {
		t.Errorf("after the failed block: %+v, want 0 records", last)
	}
}

func TestQueryHonorsContext(t *testing.T) {
	db := quietDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := surrealdb.Query(db.WithContext(ctx), "RETURN 1", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("Query with a cancelled context = %v, want context.Canceled", err)
	}
}

func TestQueryKeepsSurrealDBTypes(t *testing.T) {
	db := quietDB(t)
	res, err := surrealdb.Query(db, `
		RETURN d'2026-01-02T03:04:05Z';
		RETURN 1.25dec;
		RETURN u'0189e0a5-1f2b-7c3d-8e4f-5a6b7c8d9e0f';
		RETURN 90s;
		RETURN <bytes> 'hi';
		RETURN { a: NONE, b: NULL, c: [1, 2.5] }`, nil)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	if err := res.Err(); err != nil {
		t.Fatalf("statement failed: %v", err)
	}
	if dt, ok := res[0].Result.(sdkModels.CustomDateTime); !ok || !dt.Time.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("datetime = %T %#v", res[0].Result, res[0].Result)
	}
	if dec, ok := res[1].Result.(sdkModels.DecimalString); !ok || dec != "1.25" {
		t.Errorf("decimal = %T %#v", res[1].Result, res[1].Result)
	}
	if u, ok := res[2].Result.(sdkModels.UUID); !ok || u.String() != "0189e0a5-1f2b-7c3d-8e4f-5a6b7c8d9e0f" {
		t.Errorf("uuid = %T %#v", res[2].Result, res[2].Result)
	}
	if d, ok := res[3].Result.(sdkModels.CustomDuration); !ok || d.Duration != 90*time.Second {
		t.Errorf("duration = %T %#v", res[3].Result, res[3].Result)
	}
	if b, ok := res[4].Result.([]byte); !ok || string(b) != "hi" {
		t.Errorf("bytes = %T %#v", res[4].Result, res[4].Result)
	}
	want := map[string]any{"a": sdkModels.None, "b": nil, "c": []any{int64(1), 2.5}}
	if !reflect.DeepEqual(res[5].Result, want) {
		t.Errorf("object = %#v, want %#v", res[5].Result, want)
	}
}
