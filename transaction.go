package surrealdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/surrealdb/surrealdb.go/v2"
	sdkModels "github.com/surrealdb/surrealdb.go/v2/pkg/models"
	"gorm.io/gorm"

	TypesM "github.com/dailaim/surrealdb-gorm/v2/types"
)

// ============================================================================
// surrealTx — GORM-compatible native interactive transaction (SurrealDB v3+)
// ============================================================================

// surrealTx wraps a real *surrealdb.Transaction and implements gorm.ConnPool +
// gorm.TxCommitter.
//
// Every statement (read or write) is executed immediately against the open
// transaction on the WebSocket connection, so read-your-own-writes works
// transparently.
//
// Requires SurrealDB v3+ and a WebSocket connection.
//
// Like *sql.Tx, the transaction is bound to the context it was started with
// (gorm's Begin passes Statement.Context, with Config.DefaultTransactionTimeout
// applied): when that context ends before Commit/Rollback, the transaction is
// rolled back and every later use of it fails. Commit or Rollback on a finished
// transaction returns an error wrapping sql.ErrTxDone.
//
// Every Begin is matched by a commit or a cancel on the server: an interactive
// transaction left open holds server resources and blocks DDL such as
// DEFINE INDEX. Besides Commit and Rollback, the transaction is cancelled when
//   - its context ends (see above);
//   - it is dropped without Commit/Rollback (e.g. a failed test, a forgotten
//     tx := db.Begin()): a finalizer cancels it once it is garbage collected;
//   - the connection is closed through db.DB().Close() (open transactions are
//     cancelled first).
type surrealTx struct {
	dialector *Dialector
	ctx       context.Context
	sdkTx     *surrealdb.Transaction
	state     *txState

	spMu       sync.Mutex
	savepoints []savepoint // emulated savepoints, oldest first (savepoint.go)
	failed     error       // set by abort: the transaction was cancelled by the driver

	stmtMu sync.Mutex
	stmts  []*sql.Stmt // statements rebound to this transaction by StmtContext
}

// txState is the part of a transaction shared with its context watcher and
// its finalizer. It must not reference the surrealTx, so that an abandoned
// surrealTx can be garbage collected (and its finalizer run).
type txState struct {
	dialector *Dialector
	sdkTx     *surrealdb.Transaction
	done      chan struct{} // closed once the transaction is finished
	doneOnce  sync.Once
}

var (
	_ gorm.ConnPool    = (*surrealTx)(nil)
	_ gorm.TxCommitter = (*surrealTx)(nil)
	_ gorm.Tx          = (*surrealTx)(nil)
	_ sql.Result       = driverResult{}
)

// newSurrealTx wraps sdkTx, registers it as open on d, starts the watcher that
// rolls it back if ctx ends first, and sets the finalizer that rolls it back
// if it is dropped while still open.
func newSurrealTx(d *Dialector, ctx context.Context, sdkTx *surrealdb.Transaction) *surrealTx {
	if ctx == nil {
		ctx = context.Background()
	}
	st := &txState{dialector: d, sdkTx: sdkTx, done: make(chan struct{})}
	d.openTxs.Store(sdkTx, struct{}{})
	if ctx.Done() != nil {
		go st.watch(ctx)
	}
	t := &surrealTx{dialector: d, ctx: ctx, sdkTx: sdkTx, state: st}
	runtime.SetFinalizer(t, func(t *surrealTx) { go t.state.cancel() })
	return t
}

// watch rolls the transaction back when ctx ends before it finishes.
func (st *txState) watch(ctx context.Context) {
	select {
	case <-ctx.Done():
		st.cancel()
	case <-st.done:
	}
}

// cancel rolls the transaction back on the server, if still open, and marks
// it finished.
func (st *txState) cancel() {
	if !st.sdkTx.IsClosed() {
		cctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = st.sdkTx.Cancel(cctx)
		cancel()
	}
	st.finish()
}

// finish marks the transaction as finished: it stops the watcher and removes
// it from the Dialector's open transactions.
func (st *txState) finish() {
	st.doneOnce.Do(func() {
		close(st.done)
		if st.dialector != nil {
			st.dialector.openTxs.Delete(st.sdkTx)
		}
	})
}

// finish marks the transaction as finished.
func (t *surrealTx) finish() { t.state.finish() }

// errDone is returned for any use of a finished transaction. It wraps
// sql.ErrTxDone and, when the transaction ended because its context did, the
// context error too.
func (t *surrealTx) errDone() error {
	if err := t.ctx.Err(); err != nil {
		return fmt.Errorf("surrealdb: %w: %w", sql.ErrTxDone, err)
	}
	return fmt.Errorf("surrealdb: %w", sql.ErrTxDone)
}

// usable returns errDone when the transaction can no longer run statements.
func (t *surrealTx) usable() error {
	if err := t.abortErr(); err != nil {
		return err
	}
	if t.sdkTx.IsClosed() || t.ctx.Err() != nil {
		return t.errDone()
	}
	return nil
}

// abort cancels the transaction on the server because the driver could not
// keep its guarantees (a failed RollbackTo): every later statement and Commit
// fail with err.
func (t *surrealTx) abort(err error) {
	t.stmtMu.Lock()
	if t.failed == nil {
		t.failed = err
	}
	t.stmtMu.Unlock()
	t.state.cancel()
}

// abortErr returns the error the transaction was aborted with, if any.
func (t *surrealTx) abortErr() error {
	t.stmtMu.Lock()
	defer t.stmtMu.Unlock()
	if t.failed == nil {
		return nil
	}
	return fmt.Errorf("surrealdb: %w: %w", sql.ErrTxDone, t.failed)
}

// release drops what the transaction keeps on the client once it finished:
// savepoint snapshots and rebound statements.
func (t *surrealTx) release() {
	t.spMu.Lock()
	t.savepoints = nil
	t.spMu.Unlock()
	t.stmtMu.Lock()
	stmts := t.stmts
	t.stmts = nil
	t.stmtMu.Unlock()
	for _, s := range stmts {
		_ = s.Close()
	}
}

// SDKTx returns the underlying *surrealdb.Transaction so that callbacks
// (createCallback, executeSQL, etc.) can use the SDK functions directly.
func (t *surrealTx) SDKTx() *surrealdb.Transaction { return t.sdkTx }

// — gorm.ConnPool interface —

// ExecContext executes a write statement immediately on the open transaction.
//
// It applies the same rewrites as Dialector.ExecContext (edge INSERT intercept,
// UPDATE id-strip, DELETE FROM translation) so that operations issued inside a
// transaction behave identically to those on the shared connection.
func (t *surrealTx) ExecContext(ctx context.Context, query string, args ...interface{}) (sql.Result, error) {
	if err := t.usable(); err != nil {
		return nil, err
	}

	// Intercept INSERT INTO <edge_table> generated by GORM's many2many handler
	// and translate it into a native RELATE on the open transaction.
	upperQuery := strings.ToUpper(strings.TrimSpace(query))
	if strings.HasPrefix(upperQuery, "INSERT INTO") {
		rest := strings.TrimSpace(query[len("INSERT INTO"):])
		tbl := strings.FieldsFunc(rest, func(r rune) bool {
			return r == ' ' || r == '(' || r == '`' || r == '"'
		})
		if len(tbl) > 0 {
			if registeredName, ok := t.dialector.FindEdgeTable(tbl[0]); ok && len(args) >= 2 {
				inID := extractRecordID(args[0])
				outID := extractRecordID(args[1])
				if inID != nil && outID != nil {
					rel := &surrealdb.Relationship{
						In:       *inID,
						Out:      *outID,
						Relation: sdkModels.Table(registeredName),
					}
					if _, err := surrealdb.InsertRelation[interface{}](ctx, t.sdkTx, rel); err != nil {
						return nil, &Error{Op: "relate", Query: query, Err: err}
					}
					return driverResult{Rows: 1}, nil
				}
			}
		}
	}

	query = rewriteExecSQL(query)

	params := make(map[string]interface{})
	for i, v := range args {
		params[fmt.Sprintf("p%d", i+1)] = TypesM.ToSDKValue(v)
	}
	results, err := surrealdb.Query[interface{}](ctx, t.sdkTx, query, params)
	if err != nil {
		return nil, &Error{Op: "exec", Query: query, Err: err}
	}
	var count int64
	if len(*results) > 0 {
		r := (*results)[0]
		if r.Status != "OK" {
			return nil, newStatusError("exec", query, r.Status, r.Result)
		}
	}
	return driverResult{Rows: count}, nil
}

// QueryContext executes a query immediately on the open transaction and
// returns real *sql.Rows. Reads see all writes made earlier in the same
// transaction. It backs tx.Raw(...).Rows()/Scan(...) and tx.Model(...).Rows().
//
// It reuses the Dialector's database/sql layer (sqldriver.go), so results are
// shaped and rewritten exactly as outside a transaction; the SDK transaction
// travels in the context.
func (t *surrealTx) QueryContext(ctx context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	if err := t.usable(); err != nil {
		return nil, err
	}
	if t.dialector == nil || t.dialector.sqlDB == nil {
		return nil, errors.New("surrealdb: connection not initialized")
	}
	return t.dialector.sqlDB.QueryContext(withSDKTx(ctx, t.sdkTx), query, args...)
}

// QueryRowContext is QueryContext for a single row; it backs tx.Raw(...).Row().
// Errors (including a closed transaction) surface from Row.Scan.
func (t *surrealTx) QueryRowContext(ctx context.Context, query string, args ...interface{}) *sql.Row {
	if t.dialector == nil || t.dialector.sqlDB == nil {
		return nil
	}
	return t.dialector.sqlDB.QueryRowContext(withSDKTx(ctx, t.sdkTx), query, args...)
}

// PrepareContext prepares query on the driver's database/sql layer, bound to
// this transaction. SurrealDB has no server-side prepared statements: the
// statement only keeps the text and runs it when executed.
func (t *surrealTx) PrepareContext(ctx context.Context, query string) (*sql.Stmt, error) {
	if err := t.usable(); err != nil {
		return nil, err
	}
	return t.prepare(ctx, query)
}

func (t *surrealTx) prepare(ctx context.Context, query string) (*sql.Stmt, error) {
	if t.dialector == nil || t.dialector.sqlDB == nil {
		return nil, errors.New("surrealdb: connection not initialized")
	}
	stmt, err := t.dialector.sqlDB.PrepareContext(withSDKTx(ctx, t.sdkTx), query)
	if err == nil {
		rememberStmtQuery(stmt, query)
	}
	return stmt, err
}

// StmtContext implements gorm.Tx, which gorm's PrepareStmt mode requires of a
// transaction: like *sql.Tx.StmtContext it returns stmt bound to this
// transaction (a statement cached by gorm may have been prepared outside it,
// or in an earlier transaction). The returned statement is closed when the
// transaction ends.
func (t *surrealTx) StmtContext(ctx context.Context, stmt *sql.Stmt) *sql.Stmt {
	query, ok := stmtQuery(stmt)
	if !ok {
		return stmt
	}
	bound, err := t.prepare(ctx, query)
	if err != nil {
		return stmt
	}
	t.stmtMu.Lock()
	t.stmts = append(t.stmts, bound)
	t.stmtMu.Unlock()
	return bound
}

// — gorm.TxCommitter interface —

// Commit commits the transaction, making all changes visible to other
// sessions. Like *sql.Tx it fails with an error wrapping sql.ErrTxDone when
// the transaction already finished (committed, rolled back, or its context
// ended).
func (t *surrealTx) Commit() error {
	defer t.release()
	if err := t.abortErr(); err != nil {
		return err
	}
	if t.sdkTx.IsClosed() {
		return t.errDone()
	}
	err := t.sdkTx.Commit(t.ctx)
	if err == nil || t.sdkTx.IsClosed() {
		t.finish()
	}
	if err != nil && t.ctx.Err() != nil {
		return t.errDone()
	}
	return wrapError("commit", "", err)
}

// Rollback cancels the transaction, discarding all changes. Like *sql.Tx it
// fails with an error wrapping sql.ErrTxDone when the transaction already
// finished (e.g. Rollback after Commit).
func (t *surrealTx) Rollback() error {
	defer t.release()
	if t.abortErr() != nil {
		return nil // already cancelled by the driver (see abort)
	}
	if t.sdkTx.IsClosed() {
		return t.errDone()
	}
	err := t.sdkTx.Cancel(context.WithoutCancel(t.ctx))
	t.finish()
	return wrapError("rollback", "", err)
}

// ============================================================================
// Raw Transaction helper (surrealdb.Transaction)
// ============================================================================

// Tx is a SurrealDB transaction builder for raw SurrealQL.
// Statements added via Exec are sent atomically in a single
// BEGIN TRANSACTION / COMMIT TRANSACTION block.
type Tx struct {
	stmts  []string
	params map[string]interface{}
	err    error
	n      int
}

// Exec adds a SurrealQL statement to the pending transaction.
// Named placeholders ($name) are automatically namespaced across statements.
func (t *Tx) Exec(query string, params map[string]interface{}) {
	if t.err != nil {
		return
	}
	for k, v := range params {
		newKey := fmt.Sprintf("tx%d_%s", t.n, k)
		re := regexp.MustCompile(`\$` + regexp.QuoteMeta(k) + `([^a-zA-Z0-9_]|$)`)
		query = re.ReplaceAllString(query, "$$"+newKey+"$1")
		t.params[newKey] = TypesM.ToSDKValue(v)
	}
	t.n++
	t.stmts = append(t.stmts, query)
}

// Err returns the first error recorded during Exec, if any.
func (t *Tx) Err() error { return t.err }

// Transaction runs fn inside a SurrealDB atomic transaction using raw SurrealQL.
// All statements added via tx.Exec are collected and sent as a single query.
//
// Usage:
//
//	err := surrealdb.Transaction(db, func(tx *surrealdb.Tx) error {
//	    tx.Exec("UPDATE accounts SET balance -= $amt WHERE owner = $owner",
//	        map[string]any{"amt": 100, "owner": "alice"})
//	    tx.Exec("UPDATE accounts SET balance += $amt WHERE owner = $owner",
//	        map[string]any{"amt": 100, "owner": "bob"})
//	    return tx.Err()
//	})
func Transaction(db *gorm.DB, fn func(tx *Tx) error) error {
	d, ok := db.Dialector.(*Dialector)
	if !ok || d.Conn == nil {
		return fmt.Errorf("surrealdb: connection not initialized")
	}

	ctx := context.Background()
	if db.Statement != nil && db.Statement.Context != nil {
		ctx = db.Statement.Context
	}

	tx := &Tx{params: make(map[string]interface{})}

	if err := fn(tx); err != nil {
		return err
	}
	if tx.err != nil {
		return tx.err
	}
	if len(tx.stmts) == 0 {
		return nil
	}

	all := make([]string, 0, len(tx.stmts)+2)
	all = append(all, "BEGIN TRANSACTION;")
	for _, stmt := range tx.stmts {
		stmt = strings.TrimRight(stmt, " \t\r\n")
		if !strings.HasSuffix(stmt, ";") {
			stmt += ";"
		}
		all = append(all, stmt)
	}
	all = append(all, "COMMIT TRANSACTION;")
	fullQuery := strings.Join(all, "\n")

	results, err := surrealdb.Query[interface{}](ctx, d.Conn, fullQuery, tx.params)
	if err != nil {
		return &Error{Op: "transaction", Query: fullQuery, Err: err}
	}
	for i, r := range *results {
		if r.Status != "OK" {
			return &Error{Op: "transaction", Query: fullQuery, Status: r.Status,
				Detail: fmt.Sprintf("statement %d failed: %v", i, r.Result)}
		}
	}
	return nil
}
