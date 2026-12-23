package surrealdb

import (
	"context"
	"database/sql"
	"runtime"
	"sync"
	"unicode"
	"weak"

	"github.com/surrealdb/surrealdb.go/v2"
	"gorm.io/gorm"
)

// ============================================================================
// gorm PrepareStmt mode (gorm.Config.PrepareStmt / Session{PrepareStmt: true})
//
// SurrealDB has no server-side prepared statements: a prepared statement of
// the driver is the SurrealQL text, run with its parameters on every
// execution. In PrepareStmt mode the statements the driver's callbacks build
// (queries, updates, deletes, raw SQL, inserts with allocated ids) are run
// through gorm's statement cache (*gorm.PreparedStmtDB / *gorm.PreparedStmtTX)
// like with any SQL driver, so the cache holds one entry per distinct
// statement text and gorm's cache settings (PrepareStmtMaxSize,
// PrepareStmtTTL, Close) apply. The statement runs unchanged — it is already
// SurrealQL — and its full SurrealDB result is handed back to the callback.
// Operations the driver sends as SDK RPC calls rather than SurrealQL text
// (CREATE of a single record, bulk INSERT, RELATE of edges) do not go through
// the cache.
// ============================================================================

// preparedQueries maps every *sql.Stmt prepared by the driver to its query, so
// surrealTx.StmtContext can bind a cached statement to a transaction.
var preparedQueries sync.Map // weak.Pointer[sql.Stmt] → string

func rememberStmtQuery(stmt *sql.Stmt, query string) {
	wp := weak.Make(stmt)
	preparedQueries.Store(wp, query)
	runtime.AddCleanup(stmt, func(wp weak.Pointer[sql.Stmt]) { preparedQueries.Delete(wp) }, wp)
}

func stmtQuery(stmt *sql.Stmt) (string, bool) {
	if stmt == nil {
		return "", false
	}
	v, ok := preparedQueries.Load(weak.Make(stmt))
	if !ok {
		return "", false
	}
	return v.(string), true
}

// directResults receives the SurrealDB results of a statement run through
// database/sql for a driver callback (see runStatement).
type directResults struct {
	res *[]surrealdb.QueryResult[interface{}]
}

type directResultsCtxKey struct{}

func directResultsOf(ctx context.Context) (*directResults, bool) {
	r, ok := ctx.Value(directResultsCtxKey{}).(*directResults)
	return r, ok && r != nil
}

// preparedPool returns the PrepareStmt connection of the statement that
// unwrapPreparedStmt set aside, if the session uses PrepareStmt mode.
func preparedPool(db *gorm.DB) (gorm.ConnPool, bool) {
	if db == nil || db.Statement == nil {
		return nil, false
	}
	v, ok := db.Statement.Settings.Load(preparedConnPoolKey)
	if !ok {
		return nil, false
	}
	pool, ok := v.(gorm.ConnPool)
	return pool, ok && pool != nil
}

// runStatement runs a SurrealQL statement built by a driver callback: on the
// open transaction of the statement, if any, otherwise on the shared
// connection; in PrepareStmt mode through gorm's statement cache. It returns
// the SurrealDB results of every statement in query.
func runStatement(db *gorm.DB, d *Dialector, query string, params map[string]interface{}) (*[]surrealdb.QueryResult[interface{}], error) {
	ctx := db.Statement.Context
	if ctx == nil {
		ctx = context.Background()
	}
	txConn, inTx := txFromStatement(db)
	if pool, ok := preparedPool(db); ok && namedParams(params) {
		sink := &directResults{}
		ctx = context.WithValue(ctx, directResultsCtxKey{}, sink)
		if inTx {
			if err := txConn.usable(); err != nil {
				return nil, err
			}
			ctx = withSDKTx(ctx, txConn.sdkTx)
		}
		args := make([]interface{}, 0, len(params))
		for k, v := range params {
			args = append(args, sql.Named(k, v))
		}
		rows, err := pool.QueryContext(ctx, query, args...)
		if rows != nil {
			_ = rows.Close()
		}
		if err != nil {
			return nil, err
		}
		if sink.res == nil {
			sink.res = &[]surrealdb.QueryResult[interface{}]{}
		}
		return sink.res, nil
	}
	if inTx {
		return surrealdb.Query[interface{}](ctx, txConn.SDKTx(), query, params)
	}
	// Outside a transaction a statement whose every result is a retryable
	// write conflict is re-run (tx_retry.go); nothing can apply twice.
	return queryRetrying(db, d.Conn, query, params)
}

// namedParams reports whether every parameter name is valid for sql.Named
// (begins with a letter).
func namedParams(params map[string]interface{}) bool {
	for k := range params {
		r := []rune(k)
		if len(r) == 0 || !unicode.IsLetter(r[0]) {
			return false
		}
	}
	return true
}
