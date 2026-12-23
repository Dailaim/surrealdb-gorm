package surrealdb

import (
	"errors"
	"fmt"
	"strings"

	sdk "github.com/surrealdb/surrealdb.go/v2"
	"gorm.io/gorm"
)

// Sentinel errors for the SurrealDB failures callers most often need to react
// to. Match them with errors.Is instead of inspecting message text:
//
//	if errors.Is(db.Create(&u).Error, surrealdb.ErrUniqueViolation) {
//	    // email already taken
//	}
//
// The driver classifies the server's error (structured kind when SurrealDB
// sends one, otherwise its message) when the *Error is matched, so the
// original message stays available through Error() and errors.As.
var (
	// ErrUniqueViolation: a write collided with an existing value in a UNIQUE
	// index ("Database index `x` already contains ...").
	ErrUniqueViolation = errors.New("surrealdb: unique index violation")

	// ErrRecordExists: CREATE/INSERT of a record id that already exists
	// ("Database record `t:1` already exists").
	ErrRecordExists = errors.New("surrealdb: record already exists")

	// ErrSchemaViolation: a value did not satisfy the table schema — field type
	// coercion failed ("Couldn't coerce value for field ..."), an ASSERT failed,
	// a READONLY field changed, or an undefined field was written to a
	// SCHEMAFULL table.
	ErrSchemaViolation = errors.New("surrealdb: schema violation")

	// ErrParse: the SurrealQL statement could not be parsed.
	ErrParse = errors.New("surrealdb: SurrealQL parse error")

	// ErrPermission: the authenticated user is not allowed to run the statement
	// ("IAM error: Not enough permissions ..."). Note that table-level
	// PERMISSIONS clauses do not raise errors: SurrealDB silently filters the
	// affected records instead.
	ErrPermission = errors.New("surrealdb: permission denied")

	// ErrTransactionConflict: the transaction conflicted with a concurrent one
	// and was not committed. It is safe to retry.
	ErrTransactionConflict = errors.New("surrealdb: transaction conflict")

	// ErrForeignKeyViolation: a write broke a foreign key constraint emulated
	// by the migrator (see Migrator.CreateConstraint): the referenced row is
	// missing, or a RESTRICT row is still referenced. The error also matches
	// gorm.ErrForeignKeyViolated.
	ErrForeignKeyViolation = errors.New("surrealdb: foreign key violation")
)

// Error is a structured error returned by the SurrealDB driver. It preserves the
// operation, the SurrealQL that failed, and the status/detail reported by the
// server. Match the failure kind with errors.Is and the sentinel errors above
// (ErrUniqueViolation, ErrRecordExists, ...); use errors.As for the details:
//
//	var serr *surrealdb.Error
//	if errors.As(db.Error, &serr) {
//	    log.Printf("query failed (%s): %s\n%s", serr.Status, serr.Detail, serr.Query)
//	}
type Error struct {
	Op     string // logical operation: "query", "exec", "create", "insert", "commit", ...
	Query  string // the SurrealQL statement that failed, if available
	Status string // SurrealDB result status, e.g. "ERR"
	Detail string // server-provided detail / message
	Err    error  // underlying SDK error (RPC or statement error), if any
}

// Error implements the error interface.
func (e *Error) Error() string {
	switch {
	case e.Err != nil:
		if e.Query != "" {
			return fmt.Sprintf("surrealdb %s: %v (query: %s)", e.Op, e.Err, e.Query)
		}
		return fmt.Sprintf("surrealdb %s: %v", e.Op, e.Err)
	case e.Detail != "":
		return fmt.Sprintf("surrealdb %s: %s", e.Op, e.Detail)
	default:
		return fmt.Sprintf("surrealdb %s failed (status %s)", e.Op, e.Status)
	}
}

// Unwrap exposes the underlying SDK error for errors.Is / errors.As.
func (e *Error) Unwrap() error { return e.Err }

// Is reports whether the error belongs to the class of the sentinel target
// (ErrUniqueViolation, ErrRecordExists, ErrSchemaViolation, ErrParse,
// ErrPermission or ErrTransactionConflict).
func (e *Error) Is(target error) bool {
	if e == nil || target == nil {
		return false
	}
	kind := classifyError(e.Detail, e.Err)
	if kind == ErrForeignKeyViolation && target == gorm.ErrForeignKeyViolated {
		return true
	}
	return kind != nil && kind == target
}

// newStatusError builds an *Error for a SurrealDB statement that returned a
// non-OK status.
func newStatusError(op, query, status string, detail interface{}) *Error {
	return &Error{
		Op:     op,
		Query:  query,
		Status: status,
		Detail: fmt.Sprintf("%v", detail),
	}
}

// wrapError wraps an SDK error in an *Error so it can be matched with the
// sentinel errors. It returns nil for a nil err and leaves an *Error as is.
func wrapError(op, query string, err error) error {
	if err == nil {
		return nil
	}
	var serr *Error
	if errors.As(err, &serr) {
		return err
	}
	return &Error{Op: op, Query: query, Err: err}
}

// classifyError maps a SurrealDB failure to one of the sentinel errors, or nil
// when it is not one of the recognised classes.
//
// Structured kinds sent by the server (RPC-level errors decoded by the SDK as
// *sdk.ServerError) win; statement errors inside a query response carry only a
// message, so those are matched on the message texts returned by SurrealDB
// v3.3, v4.0 and v4.1 (identical on all three):
//
//	Database index `idx` already contains 'a', with record `t:x`           → ErrUniqueViolation
//	Database record `t:1` already exists                                     → ErrRecordExists
//	Couldn't coerce value for field `age` of `t:x`: Expected `int` but ...   → ErrSchemaViolation
//	Found 'v' for field `f`, with record `t:x`, but field must conform to: … → ErrSchemaViolation
//	Found changed value for field `f`, with record `t:x`, but field is readonly → ErrSchemaViolation
//	Found field 'f', but no such field exists for table 't'                  → ErrSchemaViolation
//	Parse error: Unexpected token ... (RPC kind "Validation")                → ErrParse
//	IAM error: Not enough permissions to perform this action                 → ErrPermission
//	... Transaction conflict: Write conflict, retry the transaction ...
//	    (RPC kind "Query", detail kind "TransactionConflict")                → ErrTransactionConflict
func classifyError(detail string, err error) error {
	var se *sdk.ServerError
	if err != nil && errors.As(err, &se) {
		switch {
		case sdk.IsTransactionConflict(err):
			return ErrTransactionConflict
		case sdk.IsParseError(err),
			se.Kind == sdk.KindValidation && strings.HasPrefix(se.Message, "Parse error"):
			return ErrParse
		case se.Kind == sdk.KindAlreadyExists:
			// SurrealDB 4.1+ also reports UNIQUE index violations with kind
			// AlreadyExists ("Database index `x` already contains ..."); 4.0 and
			// earlier sent them as internal errors matched by message below.
			if classifyMessage(se.Message) == ErrUniqueViolation {
				return ErrUniqueViolation
			}
			return ErrRecordExists
		case se.Kind == sdk.KindNotAllowed:
			return ErrPermission
		}
	}

	msg := detail
	if err != nil {
		msg += "\n" + err.Error()
	}
	return classifyMessage(strings.TrimSpace(msg))
}

// classifyMessage matches the SurrealDB error message texts listed on
// classifyError.
func classifyMessage(msg string) error {
	switch {
	case msg == "":
		return nil
	case strings.Contains(msg, "Transaction conflict"),
		strings.Contains(msg, "This transaction can be retried"):
		return ErrTransactionConflict
	case strings.Contains(msg, "foreign key constraint ") && strings.Contains(msg, " violated: "):
		return ErrForeignKeyViolation
	case strings.Contains(msg, "Database index `") && strings.Contains(msg, "already contains"):
		return ErrUniqueViolation
	case strings.Contains(msg, "Database record `") && strings.Contains(msg, "already exists"):
		return ErrRecordExists
	case strings.Contains(msg, "Couldn't coerce value for field"),
		strings.Contains(msg, "but field must conform to"),
		strings.Contains(msg, "but field is readonly"),
		strings.Contains(msg, "but no such field exists for table"):
		return ErrSchemaViolation
	case strings.Contains(msg, "Parse error:"):
		return ErrParse
	case strings.Contains(msg, "IAM error: Not enough permissions"),
		strings.Contains(msg, "Not enough permissions to perform this action"):
		return ErrPermission
	}
	return nil
}
