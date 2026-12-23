package surrealdb

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/surrealdb/surrealdb.go/v2"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Transparent retry of write conflicts.
//
// SurrealDB transactions are optimistic: two transactions that write the same
// record conflict, and the one that commits second fails with "Transaction
// conflict: … This transaction can be retried" (ErrTransactionConflict). A SQL
// database would make the second writer wait for the lock instead. The driver
// retries where nobody else can — when it owns the whole unit of work:
//
//   - GORM's default transaction (gorm:begin_transaction, opened by the driver
//     around a create/update/delete that saves associations, see
//     beginAssociationTx): on a conflict the transaction is cancelled and the
//     whole operation (hooks, association saving, the statement) runs again
//     in a new transaction;
//   - a single statement sent outside any transaction (executeSQL): it is
//     atomic, so when it conflicts nothing was written and it is sent again.
//
// At most maxConflictRetries retries, with an exponential backoff with jitter
// (conflictBackoff), stopping early when the context ends. Statements inside a
// user transaction (db.Transaction / db.Begin) are never retried: only the
// caller knows how to redo its transaction, and a conflict there is returned
// as ErrTransactionConflict.

// maxConflictRetries bounds the retries of one operation.
const maxConflictRetries = 6

// retrySnapshotKey stores, in Statement.Settings, the statement state taken
// before the driver opened GORM's default transaction (retrySnapshot).
const retrySnapshotKey = "surrealdb:retry_snapshot"

// retrySnapshot is what a retried operation starts from again: the clauses,
// selections and build list the callbacks change while they run.
type retrySnapshot struct {
	clauses      map[string]clause.Clause
	selects      []string
	omits        []string
	buildClauses []string
	settings     map[any]any // Statement.Settings (GORM's saved-association map, instance keys…)
	attempt      int
}

// snapshotForRetry records the statement before the default transaction
// begins (called by beginAssociationTx once the transaction is open).
func snapshotForRetry(db *gorm.DB) {
	stmt := db.Statement
	snap := &retrySnapshot{
		clauses:      make(map[string]clause.Clause, len(stmt.Clauses)),
		selects:      append([]string(nil), stmt.Selects...),
		omits:        append([]string(nil), stmt.Omits...),
		buildClauses: append([]string(nil), stmt.BuildClauses...),
	}
	for k, v := range stmt.Clauses {
		snap.clauses[k] = v
	}
	if prev, ok := stmt.Settings.Load(retrySnapshotKey); ok {
		snap.attempt = prev.(*retrySnapshot).attempt
	}
	snap.settings = map[any]any{}
	started := fmt.Sprintf("%p", stmt) + "gorm:started_transaction" // db.InstanceSet's key
	stmt.Settings.Range(func(k, v any) bool {
		if k != retrySnapshotKey && k != started {
			snap.settings[k] = v
		}
		return true
	})
	stmt.Settings.Store(retrySnapshotKey, snap)
}

// isRetryableConflict reports whether err is a write conflict SurrealDB says
// can be retried.
func isRetryableConflict(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrTransactionConflict) {
		return true
	}
	var e *Error
	return !errors.As(err, &e) && errors.Is(&Error{Err: err}, ErrTransactionConflict)
}

// conflictBackoff waits before retry number attempt (0-based): 2ms·2^attempt
// plus up to as much jitter. It returns false when ctx ended first.
func conflictBackoff(ctx context.Context, attempt int) bool {
	d := time.Duration(2<<attempt) * time.Millisecond
	d += time.Duration(rand.Int64N(int64(d)))
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// commitOrRetry replaces gorm:commit_or_rollback_transaction. It commits or
// rolls back the default transaction like GORM, and when the operation failed
// on a retryable write conflict (in a statement or at commit) it cancels the
// transaction and runs the operation again through rerun (the processor's
// Execute), from the state snapshotForRetry recorded.
func commitOrRetry(rerun func(*gorm.DB)) func(*gorm.DB) {
	return func(db *gorm.DB) {
		if db.Config.SkipDefaultTransaction {
			return
		}
		if _, started := db.InstanceGet("gorm:started_transaction"); !started {
			return
		}
		if db.Error == nil {
			db.Commit()
		}
		if db.Error != nil {
			cancelDefaultTx(db)
		}
		db.Statement.ConnPool = db.ConnPool

		v, ok := db.Statement.Settings.Load(retrySnapshotKey)
		if !ok || !isRetryableConflict(db.Error) {
			return
		}
		snap := v.(*retrySnapshot)
		if snap.attempt >= maxConflictRetries || !conflictBackoff(db.Statement.Context, snap.attempt) {
			return
		}
		snap.attempt++
		stmt := db.Statement
		stmt.Clauses = make(map[string]clause.Clause, len(snap.clauses))
		for k, c := range snap.clauses {
			stmt.Clauses[k] = c
		}
		stmt.Selects = append([]string(nil), snap.selects...)
		stmt.Omits = append([]string(nil), snap.omits...)
		stmt.BuildClauses = append([]string(nil), snap.buildClauses...)
		stmt.SQL.Reset()
		stmt.Vars = nil
		db.Error = nil
		db.RowsAffected = 0
		// Settings as they were before the transaction began: GORM marks saved
		// associations there ("gorm:saved_association_map") and would skip
		// them; BeginTransaction sets its instance key again.
		stmt.Settings.Range(func(k, _ any) bool {
			if k != retrySnapshotKey {
				stmt.Settings.Delete(k)
			}
			return true
		})
		for k, v := range snap.settings {
			stmt.Settings.Store(k, v)
		}
		rerun(db)
	}
}

// cancelDefaultTx rolls the failed default transaction back (a conflict at
// commit leaves it open on the server); errors are ignored, the operation
// already failed.
func cancelDefaultTx(db *gorm.DB) {
	if tx, ok := txFromStatement(db); ok {
		_ = tx.Rollback()
		return
	}
	if r, ok := db.Statement.ConnPool.(gorm.TxCommitter); ok {
		_ = r.Rollback()
	}
}

// queryRetrying sends one statement outside a transaction, retrying it when it
// fails on a retryable write conflict (see the file comment). Only a query
// whose results are all errors is retried, so nothing it wrote is repeated.
func queryRetrying(db *gorm.DB, conn *surrealdb.DB, sql string, params map[string]interface{}) (*[]surrealdb.QueryResult[interface{}], error) {
	ctx := db.Statement.Context
	if ctx == nil {
		ctx = context.Background()
	}
	for attempt := 0; ; attempt++ {
		results, err := surrealdb.Query[interface{}](ctx, conn, sql, params)
		conflict := isRetryableConflict(err)
		if err == nil && results != nil && len(*results) > 0 {
			conflict = true
			for _, r := range *results {
				if r.Status == "OK" || !isRetryableConflict(newStatusError("query", sql, r.Status, r.Result)) {
					conflict = false
					break
				}
			}
		}
		if !conflict || attempt >= maxConflictRetries || !conflictBackoff(ctx, attempt) {
			return results, err
		}
	}
}
