package surrealdb

import (
	"context"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/surrealdb/surrealdb.go/v2"
	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// ============================================================================
// database/sql/driver layer
//
// *sql.Rows and *sql.Row are concrete types with no public constructor, so the
// only way to return real rows from Dialector.QueryContext / QueryRowContext is
// to implement a database/sql driver and open a *sql.DB with sql.OpenDB.
//
// This layer is ADDITIVE: the normal GORM callbacks (Create/Query/Update/Delete)
// still run through executeSQL and the SDK directly. It backs the raw-row
// paths — db.Raw(sql).Rows(), db.ScanRows, LIVE SELECT / SHOW CHANGES scanning —
// and is the *sql.DB that gorm's db.DB() returns (Dialector.GetDBConn): Ping,
// Close (closes the SurrealDB connection) and Stats work; pool settings
// (SetMaxOpenConns, ...) only bound this layer, since every sdConn shares the
// Dialector's single multiplexed WebSocket connection. Inside
// db.Transaction(...) the same layer is used, with the SDK transaction passed
// through the context (withSDKTx).
// ============================================================================

// sdConnector is a database/sql driver.Connector backed by an existing
// SurrealDB connection owned by the Dialector.
//
// It is also an io.Closer: sql.DB.Close (the *sql.DB returned by gorm's
// db.DB()) closes the SurrealDB connection, as it would for any SQL driver.
type sdConnector struct {
	dialector *Dialector
}

func (c *sdConnector) Connect(_ context.Context) (driver.Conn, error) {
	if c.dialector == nil || c.dialector.Conn == nil {
		return nil, fmt.Errorf("surrealdb: connection not initialized")
	}
	return &sdConn{dialector: c.dialector}, nil
}

func (c *sdConnector) Driver() driver.Driver { return sdDriver{} }

// Close rolls back the interactive transactions still open on the
// Dialector's SurrealDB connection, then closes it. database/sql calls it
// once, from sql.DB.Close.
func (c *sdConnector) Close() error {
	if c.dialector == nil || c.dialector.Conn == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c.dialector.cancelOpenTxs(ctx)
	return c.dialector.Conn.Close(ctx)
}

// sdDriver exists to satisfy driver.Connector.Driver(). Open is unused because
// connections are created via sql.OpenDB(connector), not sql.Open(name, dsn).
type sdDriver struct{}

func (sdDriver) Open(string) (driver.Conn, error) {
	return nil, fmt.Errorf("surrealdb: use sql.OpenDB with a connector, not sql.Open")
}

// sdConn wraps the shared SurrealDB connection. It implements QueryerContext and
// ExecerContext so database/sql never needs Prepare, and NamedValueChecker so
// GORM's custom argument types pass through untouched (we convert them to
// SDK-native CBOR values ourselves via ToSDKValue).
type sdConn struct {
	dialector *Dialector
}

// Prepare returns a statement that keeps only the query text: SurrealDB has
// no server-side prepared statements. It exists so *sql.DB.Prepare and gorm's
// PrepareStmt mode work.
func (c *sdConn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

// PrepareContext is Prepare, binding the statement to the SDK transaction
// carried by ctx (see withSDKTx), if any.
func (c *sdConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if c.dialector == nil || c.dialector.Conn == nil {
		return nil, fmt.Errorf("surrealdb: connection not initialized")
	}
	tx, _ := ctx.Value(sdkTxCtxKey{}).(*surrealdb.Transaction)
	return &sdStmt{conn: c, query: query, tx: tx}, nil
}

// Ping checks that the SurrealDB connection answers a trivial query.
func (c *sdConn) Ping(ctx context.Context) error {
	if c.dialector == nil || c.dialector.Conn == nil {
		return driver.ErrBadConn
	}
	if _, err := surrealdb.Query[interface{}](ctx, c.dialector.Conn, "RETURN true", nil); err != nil {
		return &Error{Op: "ping", Err: err}
	}
	return nil
}

// sdStmt is a "prepared" statement: the query text, run through the owning
// sdConn on every execution (on tx when it was prepared inside one).
type sdStmt struct {
	conn  *sdConn
	query string
	tx    *surrealdb.Transaction
}

func (s *sdStmt) Close() error { return nil }

// NumInput returns -1: database/sql does not check the argument count.
func (s *sdStmt) NumInput() int { return -1 }

// ctx routes an execution: to the transaction carried by the execution's
// context, else to the one the statement was prepared in, if any.
func (s *sdStmt) ctx(ctx context.Context) context.Context {
	if tx, ok := ctx.Value(sdkTxCtxKey{}).(*surrealdb.Transaction); ok && tx != nil {
		return ctx
	}
	if s.tx != nil {
		return withSDKTx(ctx, s.tx)
	}
	return ctx
}

func (s *sdStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	return s.conn.ExecContext(s.ctx(ctx), s.query, args)
}

func (s *sdStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	return s.conn.QueryContext(s.ctx(ctx), s.query, args)
}

func (s *sdStmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.ExecContext(context.Background(), namedValues(args))
}

func (s *sdStmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.QueryContext(context.Background(), namedValues(args))
}

func namedValues(args []driver.Value) []driver.NamedValue {
	out := make([]driver.NamedValue, len(args))
	for i, v := range args {
		out[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return out
}

func (c *sdConn) Close() error { return nil }

func (c *sdConn) Begin() (driver.Tx, error) {
	return nil, fmt.Errorf("surrealdb: transactions are handled by gorm.ConnPoolBeginner, not database/sql")
}

// CheckNamedValue accepts every argument as-is. Without this, database/sql would
// reject GORM's non-standard argument types (e.g. *types.RecordID) before they
// reach us.
func (c *sdConn) CheckNamedValue(*driver.NamedValue) error { return nil }

func (c *sdConn) params(args []driver.NamedValue) map[string]interface{} {
	params := make(map[string]interface{}, len(args))
	for _, a := range args {
		key := a.Name
		if key == "" {
			key = fmt.Sprintf("p%d", a.Ordinal)
		}
		params[key] = TypesM.ToSDKValue(a.Value)
	}
	return params
}

// sdkTxCtxKey is the context key under which surrealTx passes its SDK
// transaction to the database/sql layer, so raw-row reads issued inside
// db.Transaction(...) run on that transaction instead of the shared connection.
type sdkTxCtxKey struct{}

// withSDKTx returns ctx carrying tx for sdConn to route queries through.
func withSDKTx(ctx context.Context, tx *surrealdb.Transaction) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, sdkTxCtxKey{}, tx)
}

// run executes query on the transaction carried by ctx (see withSDKTx), or on
// the shared connection when there is none.
func (c *sdConn) run(ctx context.Context, query string, params map[string]interface{}) (*[]surrealdb.QueryResult[interface{}], error) {
	if tx, ok := ctx.Value(sdkTxCtxKey{}).(*surrealdb.Transaction); ok && tx != nil {
		return surrealdb.Query[interface{}](ctx, tx, query, params)
	}
	return surrealdb.Query[interface{}](ctx, c.dialector.Conn, query, params)
}

// runDirect runs a statement built by a driver callback (see runStatement):
// the query is already final SurrealQL and the arguments are named SDK
// values, so both are sent unchanged, and the full results go to sink.
func (c *sdConn) runDirect(ctx context.Context, sink *directResults, query string, args []driver.NamedValue) error {
	params := make(map[string]interface{}, len(args))
	for _, a := range args {
		params[a.Name] = a.Value
	}
	results, err := c.run(ctx, query, params)
	sink.res = results
	return err
}

func (c *sdConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.dialector == nil || c.dialector.Conn == nil {
		return nil, fmt.Errorf("surrealdb: connection not initialized")
	}
	if sink, ok := directResultsOf(ctx); ok {
		return newRows(nil), c.runDirect(ctx, sink, query, args)
	}
	params := c.params(args)
	query = rewriteSQLText(query, params)
	results, err := c.run(ctx, query, params)
	if err != nil {
		return nil, &Error{Op: "query", Query: query, Err: err}
	}
	if results == nil || len(*results) == 0 {
		return newRows(nil), nil
	}
	res := (*results)[0]
	if res.Status != "OK" {
		return nil, newStatusError("query", query, res.Status, res.Result)
	}
	// users:5 → 5 for tables keyed by a plain value (autoincrement.go), so
	// the id scans into a uint / string field.
	result := c.dialector.unwrapRecordKeys(res.Result, keyUnknown)
	if plan, ok := ctx.Value(rawJoinRowsCtxKey{}).(*joinPlan); ok {
		return segmentRows(plan, result), nil // raw SQL join (raw_join.go)
	}
	return newRowsFor(query, result), nil
}

func (c *sdConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.dialector == nil || c.dialector.Conn == nil {
		return nil, fmt.Errorf("surrealdb: connection not initialized")
	}
	if sink, ok := directResultsOf(ctx); ok {
		return driverResult{}, c.runDirect(ctx, sink, query, args)
	}
	params := c.params(args)
	query = rewriteSQLText(query, params)
	results, err := c.run(ctx, query, params)
	if err != nil {
		return nil, &Error{Op: "exec", Query: query, Err: err}
	}
	var n int64
	if results != nil && len(*results) > 0 {
		res := (*results)[0]
		if res.Status != "OK" {
			return nil, newStatusError("exec", query, res.Status, res.Result)
		}
		n = int64(countResult(res.Result))
	}
	return driverResult{Rows: n}, nil
}

// sdRows implements driver.Rows over a SurrealDB result set. Column names are
// derived from the keys of the first document (schemaless documents), or a
// single "value" column when the rows are scalars.
type sdRows struct {
	columns []string
	rows    []interface{}
	idx     int
	flat    bool // rows are positional value lists (segmentRows)
}

// newRows normalizes a SurrealDB result (usually []interface{} of maps, but also
// a single map or scalar) into an sdRows.
func newRows(result interface{}) *sdRows {
	r := &sdRows{}
	switch v := result.(type) {
	case nil:
		return r
	case []interface{}:
		r.rows = v
	case []map[string]interface{}:
		r.rows = make([]interface{}, len(v))
		for i := range v {
			r.rows[i] = v[i]
		}
	case map[string]interface{}:
		r.rows = []interface{}{v}
	default:
		r.rows = []interface{}{v}
	}
	if len(r.rows) > 0 {
		if m, ok := r.rows[0].(map[string]interface{}); ok {
			cols := make([]string, 0, len(m))
			for k := range m {
				cols = append(cols, k)
			}
			sort.Strings(cols)
			r.columns = cols
		} else {
			r.columns = []string{"value"}
		}
	}
	return r
}

func (r *sdRows) Columns() []string { return r.columns }

func (r *sdRows) Close() error { return nil }

func (r *sdRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	row := r.rows[r.idx]
	r.idx++

	if r.flat {
		r.nextFlat(row, dest)
		return nil
	}
	if m, ok := row.(map[string]interface{}); ok {
		for i, col := range r.columns {
			if i >= len(dest) {
				break
			}
			dest[i] = toDriverValue(m[col])
		}
		return nil
	}

	// Scalar row → single "value" column.
	if len(dest) > 0 {
		dest[0] = toDriverValue(row)
	}
	return nil
}

// toDriverValue coerces an arbitrary Go value returned by the SDK into a type
// database/sql accepts as a driver.Value. Scalars pass through (normalized to
// int64/float64); everything else (records, nested objects, arrays) is
// JSON-encoded so custom sql.Scanner types and GORM can decode it.
func toDriverValue(v interface{}) driver.Value {
	switch x := v.(type) {
	case nil:
		return nil
	case bool:
		return x
	case string:
		return x
	case []byte:
		return x
	case time.Time:
		return x
	case sdkModels.CustomDateTime:
		// SurrealDB datetimes decode to this SDK type; hand them over as
		// time.Time so they scan into time.Time fields (e.g. created_at).
		return x.Time
	case *sdkModels.CustomDateTime:
		if x == nil {
			return nil
		}
		return x.Time
	case sdkModels.RecordID:
		// Record ids become their SurrealQL text (`table:id`), which
		// types.RecordID.Scan parses back and string columns can hold.
		return TypesM.RecordID{RecordID: x}.String()
	case *sdkModels.RecordID:
		if x == nil {
			return nil
		}
		return TypesM.RecordID{RecordID: *x}.String()
	case int:
		return int64(x)
	case int8:
		return int64(x)
	case int16:
		return int64(x)
	case int32:
		return int64(x)
	case int64:
		return x
	case uint:
		return uintDriverValue(uint64(x))
	case uint8:
		return int64(x)
	case uint16:
		return int64(x)
	case uint32:
		return int64(x)
	case uint64:
		return uintDriverValue(x)
	case float32:
		return float64(x)
	case float64:
		return x
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprintf("%v", x)
		}
		return b
	}
}

// uintDriverValue converts an unsigned integer to a driver.Value. database/sql
// has no unsigned type: a value above math.MaxInt64 (a u64 from SurrealDB 4)
// goes as its decimal text, which still scans into uint64, string and decimal
// destinations, instead of wrapping around to a negative int64.
func uintDriverValue(u uint64) driver.Value {
	if u > math.MaxInt64 {
		return strconv.FormatUint(u, 10)
	}
	return int64(u)
}

// countResult reports how many records a result value represents.
func countResult(result interface{}) int {
	switch v := result.(type) {
	case nil:
		return 0
	case []interface{}:
		return len(v)
	case []map[string]interface{}:
		return len(v)
	default:
		return 1
	}
}
