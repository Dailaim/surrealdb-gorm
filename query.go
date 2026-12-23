package surrealdb

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/surrealdb/surrealdb.go/v2"
	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"github.com/surrealdb/surrealdb.go/v2/surrealcbor"
	"gorm.io/gorm"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// ============================================================================
// Raw SurrealQL with typed, per-statement results (surrealdb.Query)
//
// db.Raw(...).Scan / .Rows hand the FIRST statement's result over as GORM
// rows: right for scanning records into structs, lossy for everything else
// (a one-element array and its element look the same, record ids become
// text, NONE and NULL are both nil, later statements are dropped). Query is
// the escape hatch for advanced SurrealQL: every statement's result, with the
// SurrealDB types the SDK decodes.
// ============================================================================

// StatementResult is the outcome of one statement of a [Query].
//
// Result holds the statement's value with the types the surrealdb.go SDK
// decodes (github.com/surrealdb/surrealdb.go/v2/pkg/models), with two
// differences: an int is always int64 (the SDK gives uint64 when it is not
// negative), and NONE is kept apart from NULL:
//
//	SurrealDB          Go value in Result
//	array              []any (a one-element array stays an array)
//	object             map[string]any
//	record id          models.RecordID (the key keeps its type: person:1 has
//	                   key int64(1), person:⟨1⟩ key "1")
//	int                int64
//	float              float64
//	decimal            models.DecimalString
//	datetime           models.CustomDateTime
//	duration           models.CustomDuration
//	uuid               models.UUID
//	bytes              []byte
//	NULL               nil
//	NONE               models.None (models.CustomNil{}), distinct from NULL
//
// SurrealDB 4 sized numbers (connections negotiate cbor.2) keep their kind:
// u8 is uint8, i16 int16, ..., u64 uint64, f32 float32, f16 models.Float16.
//
// Use [ResultAs] to decode it into a Go type instead (a struct, []int,
// *types.RecordID, time.Time, ...).
type StatementResult struct {
	// Status is SurrealDB's status of the statement: "OK" or "ERR".
	Status string
	// Time is how long the statement took on the server.
	Time time.Duration
	// Result is the statement's value (see above); nil when it failed.
	Result any
	// Err is why the statement failed, nil when Status is "OK". It is a
	// *surrealdb.Error: match it with errors.Is and the sentinel errors
	// (ErrRecordExists, ErrThrown, ErrQueryTimeout, ErrTableNotFound, ...).
	Err error

	raw cbor.RawMessage // the statement's value as received, for ResultAs
}

// QueryResults holds one [StatementResult] per statement of a [Query], in
// order. It is a plain slice: index it, range over it, take its len.
type QueryResults []StatementResult

// Err joins the errors of the statements that failed, each prefixed with its
// index ("results[1]: ..."), or returns nil when every statement succeeded.
// errors.Is matches the sentinel errors through it.
func (r QueryResults) Err() error {
	var errs []error
	for i, s := range r {
		if s.Err != nil {
			errs = append(errs, fmt.Errorf("results[%d]: %w", i, s.Err))
		}
	}
	return errors.Join(errs...)
}

// Query runs raw SurrealQL — one statement or many, separated by `;` — and
// returns the result of every statement, typed as SurrealDB sent it (see
// [StatementResult]). Use it for SurrealQL that GORM's rows and structs cannot
// express: multi-statement scripts (LET, IF, BEGIN ... COMMIT blocks),
// RETURN of arrays and scalars, graph traversals, record ids and NONE that
// must keep their types. To scan records into structs, use db.Raw(...).Scan.
//
// vars binds $name parameters; values are converted like any other bound
// parameter (time.Time, types.RecordID, types.Duration, types.Decimal, ...,
// nested in maps and slices included). vars may be nil.
//
// The context comes from db (db.WithContext(ctx)). Called with the tx handle
// inside db.Transaction(...) (or on db.Begin()), the statements run inside
// that transaction and see its uncommitted writes.
//
// Errors come in two kinds:
//
//   - the returned error: the call itself failed (connection error, SurrealQL
//     parse error, finished transaction, cancelled context); no statement ran
//     and the results are nil.
//
//   - StatementResult.Err: that statement failed; the others still ran
//     (unless they are in the same BEGIN ... COMMIT block). results.Err()
//     joins them.
//
//     res, err := surrealdb.Query(db.WithContext(ctx),
//     "LET $p = CREATE person CONTENT $data; RETURN $p.id; SELECT count() FROM person GROUP ALL",
//     map[string]any{"data": map[string]any{"name": "Ana"}})
//     if err != nil {
//     return err // nothing ran
//     }
//     if err := res.Err(); err != nil {
//     return err // a statement failed; errors.Is(err, surrealdb.ErrRecordExists) ...
//     }
//     id := res[1].Result.(models.RecordID)
func Query(db *gorm.DB, sql string, vars map[string]any) (QueryResults, error) {
	d, err := dialectorOf(db)
	if err != nil {
		return nil, err
	}
	ctx := context.Background()
	if db.Statement != nil && db.Statement.Context != nil {
		ctx = db.Statement.Context
	}
	params := make(map[string]any, len(vars))
	for k, v := range vars {
		params[k] = TypesM.ToSDKValue(v)
	}

	begin := time.Now()
	res, err := runQuery(ctx, db, d, sql, params)
	if db.Logger != nil {
		db.Logger.Trace(ctx, begin, func() (string, int64) { return sql, -1 }, err)
	}
	return res, err
}

// runQuery sends sql on the open transaction of db, if any, otherwise on the
// shared connection, and converts the SDK's results.
func runQuery(ctx context.Context, db *gorm.DB, d *Dialector, sql string, params map[string]any) (QueryResults, error) {
	var (
		raw *[]surrealdb.QueryResult[cbor.RawMessage]
		err error
	)
	if txConn, ok := queryTx(db); ok {
		if uerr := txConn.usable(); uerr != nil {
			return nil, uerr
		}
		raw, err = surrealdb.Query[cbor.RawMessage](ctx, txConn.SDKTx(), sql, params)
	} else {
		if d.Conn == nil {
			return nil, fmt.Errorf("surrealdb: connection not initialized")
		}
		raw, err = surrealdb.Query[cbor.RawMessage](ctx, d.Conn, sql, params)
	}
	if raw == nil {
		// The SDK returns results only when the call succeeded; a failed
		// statement is then in the results (and joined into err).
		if err == nil {
			return QueryResults{}, nil
		}
		return nil, wrapError("query", sql, err)
	}
	out := make(QueryResults, len(*raw))
	for i, r := range *raw {
		out[i] = StatementResult{Status: r.Status, Time: parseServerTime(r.Time)}
		if r.Error != nil || r.Status != "OK" {
			msg := ""
			if r.Error != nil {
				msg = r.Error.Message
			}
			out[i].Err = &Error{Op: "query", Query: sql, Status: r.Status, Detail: msg, Err: r.Error}
			continue
		}
		val, derr := decodeQueryValue(r.Result)
		if derr != nil {
			return nil, &Error{Op: "query", Query: sql, Err: fmt.Errorf("decode result %d: %w", i, derr)}
		}
		out[i].Result = val
		out[i].raw = r.Result
	}
	return out, nil
}

// queryTx returns the interactive transaction db's statement runs in, also
// when gorm's PrepareStmt mode wraps it. Query runs its text directly: there
// is no prepared statement to reuse for ad-hoc SurrealQL.
func queryTx(db *gorm.DB) (*surrealTx, bool) {
	if db == nil || db.Statement == nil {
		return nil, false
	}
	pool := db.Statement.ConnPool
	for {
		switch p := pool.(type) {
		case *gorm.PreparedStmtTX:
			pool = p.Tx
			continue
		case *gorm.PreparedStmtDB:
			pool = p.ConnPool
			continue
		case *surrealTx:
			return p, true
		}
		return nil, false
	}
}

// parseServerTime parses SurrealDB's statement time ("1.2ms", "35.6µs").
func parseServerTime(s string) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0
	}
	return d
}

// rawItems decodes one level of a CBOR array or map into raw items.
var rawItems = func() cbor.DecMode {
	dm, err := cbor.DecOptions{
		MaxArrayElements: math.MaxInt32,
		MaxMapPairs:      math.MaxInt32,
		MaxNestedLevels:  65535,
	}.DecMode()
	if err != nil {
		panic(err)
	}
	return dm
}()

// queryCodec decodes statement values. Connections to SurrealDB 4 negotiate
// cbor.2, so the values may carry its tags (sized numbers, ...); a cbor.2
// decoder also reads plain CBOR.
var queryCodec = surrealcbor.NewV2()

const (
	// cborNoneTag is the first byte of SurrealDB's NONE: tag 6 around null.
	cborNoneTag = 0xc6
	// cborU64Tag is the head of a cbor.2 u64 (tag 186).
	cborU64Tag0, cborU64Tag1 = 0xd8, 0xba
)

// u64Value marks an integer that SurrealDB sent as a u64 (cbor.2 tag 186), so
// normalizeNumbers keeps it unsigned.
type u64Value uint64

// decodeQueryValue decodes a statement's value with the SDK's CBOR decoder,
// keeping NONE apart from NULL and plain integers as int64.
func decodeQueryValue(raw cbor.RawMessage) (any, error) {
	v, err := decodeKeepingNone(raw)
	if err != nil {
		return nil, err
	}
	return normalizeNumbers(v), nil
}

// decodeKeepingNone decodes raw with the SDK's CBOR decoder, keeping NONE as
// models.None (the SDK decodes NONE to nil, which would make it
// indistinguishable from NULL) and marking cbor.2 u64 values.
func decodeKeepingNone(raw cbor.RawMessage) (any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if !bytes.Contains(raw, []byte{cborNoneTag}) && !bytes.Contains(raw, []byte{cborU64Tag0, cborU64Tag1}) {
		var v any
		err := queryCodec.Unmarshal(raw, &v)
		return v, err
	}
	switch raw[0] >> 5 {
	case 4: // array
		var items []cbor.RawMessage
		if err := rawItems.Unmarshal(raw, &items); err == nil {
			out := make([]any, len(items))
			for i, it := range items {
				v, err := decodeKeepingNone(it)
				if err != nil {
					return nil, err
				}
				out[i] = v
			}
			return out, nil
		}
	case 5: // map (SurrealDB objects have text keys)
		var items map[string]cbor.RawMessage
		if err := rawItems.Unmarshal(raw, &items); err == nil {
			out := make(map[string]any, len(items))
			for k, it := range items {
				v, err := decodeKeepingNone(it)
				if err != nil {
					return nil, err
				}
				out[k] = v
			}
			return out, nil
		}
	case 6: // tag
		if raw[0] == cborNoneTag {
			return sdkModels.None, nil
		}
		if len(raw) > 1 && raw[0] == cborU64Tag0 && raw[1] == cborU64Tag1 {
			var u uint64
			if err := queryCodec.Unmarshal(raw, &u); err != nil {
				return nil, err
			}
			return u64Value(u), nil
		}
	}
	var v any
	err := queryCodec.Unmarshal(raw, &v)
	return v, err
}

// normalizeNumbers turns plain CBOR integers, which the decoder gives as
// uint64 when non-negative, into SurrealDB's int (int64), in arrays, objects
// and record id keys. A cbor.2 u64 stays uint64, and the other sized numbers
// of SurrealDB 4 (int8 ... uint32, float32 for f32, models.Float16) keep the
// type the decoder gave them.
func normalizeNumbers(v any) any {
	switch x := v.(type) {
	case uint64:
		if x <= math.MaxInt64 {
			return int64(x)
		}
	case u64Value:
		return uint64(x)
	case []any:
		for i := range x {
			x[i] = normalizeNumbers(x[i])
		}
	case map[string]any:
		for k := range x {
			x[k] = normalizeNumbers(x[k])
		}
	case sdkModels.RecordID:
		x.ID = normalizeNumbers(x.ID)
		return x
	}
	return v
}

// ResultAs decodes the value of one statement into T with the SDK's CBOR
// decoder — as surrealdb.go's Query[T] would — so T can be a struct (fields
// matched by `json`/`cbor` tag), a slice, a map, *types.RecordID,
// models.RecordID, time.Time, a number type, ... NONE and NULL decode to T's
// zero value. A failed statement returns its Err.
//
//	res, err := surrealdb.Query(db, "RETURN [1, 2, 3]; SELECT * FROM person", nil)
//	nums, err := surrealdb.ResultAs[[]int](res[0])
//	people, err := surrealdb.ResultAs[[]Person](res[1])
func ResultAs[T any](r StatementResult) (T, error) {
	var out T
	if r.Err != nil {
		return out, r.Err
	}
	raw := r.raw
	if raw == nil {
		if r.Result == nil {
			return out, nil
		}
		// A StatementResult built by hand: encode its value first.
		b, err := queryCodec.Marshal(r.Result)
		if err != nil {
			return out, fmt.Errorf("surrealdb: ResultAs: encode %T: %w", r.Result, err)
		}
		raw = b
	}
	if err := queryCodec.Unmarshal(raw, &out); err != nil {
		return out, fmt.Errorf("surrealdb: ResultAs: decode into %T: %w", out, err)
	}
	return out, nil
}

// QueryAs runs sql like [Query] and decodes the result of its LAST statement
// into T (see [ResultAs]) — the shape of most scripts: LET / UPDATE / DEFINE
// statements followed by the RETURN or SELECT whose value you want. It fails
// when the call fails or when any statement failed (the joined errors of
// [QueryResults.Err]).
//
//	ids, err := surrealdb.QueryAs[[]models.RecordID](db,
//		"SELECT VALUE id FROM person WHERE age > $min", map[string]any{"min": 18})
//	total, err := surrealdb.QueryAs[int](db, "RETURN count(SELECT * FROM person)", nil)
func QueryAs[T any](db *gorm.DB, sql string, vars map[string]any) (T, error) {
	var zero T
	res, err := Query(db, sql, vars)
	if err != nil {
		return zero, err
	}
	if err := res.Err(); err != nil {
		return zero, err
	}
	if len(res) == 0 {
		return zero, nil
	}
	return ResultAs[T](res[len(res)-1])
}
