package surrealdb

import (
	"errors"
	"fmt"
	"testing"

	sdk "github.com/surrealdb/surrealdb.go/v2"
)

// Messages below are copied verbatim from SurrealDB v3.3.2 and v4.0.2 (both
// return the same text); see classifyError.
func TestClassifyErrorMessages(t *testing.T) {
	cases := []struct {
		name string
		msg  string
		want error
	}{
		{"unique", "Database index `pu_e` already contains 'a', with record `pu:amj8zh69cgnx8nc3hah7`", ErrUniqueViolation},
		{"exists", "Database record `pe:1` already exists", ErrRecordExists},
		{"coerce", "Couldn't coerce value for field `age` of `ps:cqsmbjwq38ux8d0z5a37`: Expected `int` but found `'x'`", ErrSchemaViolation},
		{"coerce missing", "Couldn't coerce value for field `age` of `ps:fwfl26yc2w10h4khl2rb`: Expected `int` but found `NONE`", ErrSchemaViolation},
		{"assert", "Found 'nope' for field `email`, with record `ps:uy3zepi0i3z7vmzeqw0y`, but field must conform to: $value = NONE OR string::is_email($value)", ErrSchemaViolation},
		{"readonly", "Found changed value for field `ro`, with record `px:1`, but field is readonly", ErrSchemaViolation},
		{"schemafull extra", "Found field 'bogus', but no such field exists for table 'ps'", ErrSchemaViolation},
		{"parse", "Parse error: Unexpected token `an identifier`, expected Eof\n --> [1:14]", ErrParse},
		{"iam", "IAM error: Not enough permissions to perform this action", ErrPermission},
		{"tx conflict", "There was a problem with the key-value store: Transaction conflict: Write conflict, retry the transaction. This transaction can be retried", ErrTransactionConflict},
		{"throw", "An error occurred: boom", nil},
		{"missing table", "The table 'nonexistent_tbl' does not exist", nil},
		{"empty", "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// As a statement error from the SDK (errors.Join of *QueryError) ...
			var err error
			if tc.msg != "" {
				err = errors.Join(&sdk.QueryError{Message: tc.msg})
			}
			if got := classifyError("", err); got != tc.want {
				t.Errorf("classifyError(err) = %v, want %v", got, tc.want)
			}
			// ... and as a non-OK status detail.
			if got := classifyError(tc.msg, nil); got != tc.want {
				t.Errorf("classifyError(detail) = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestClassifyErrorServerKinds(t *testing.T) {
	cases := []struct {
		name string
		err  *sdk.ServerError
		want error
	}{
		{"tx conflict", &sdk.ServerError{Code: -32009, Kind: sdk.KindQuery, Message: "There was a problem with the key-value store",
			Details: map[string]any{"kind": "TransactionConflict"}}, ErrTransactionConflict},
		{"parse (no details)", &sdk.ServerError{Code: -32000, Kind: sdk.KindValidation, Message: "Parse error: Unexpected token"}, ErrParse},
		{"parse (details)", &sdk.ServerError{Kind: sdk.KindValidation, Message: "x", Details: map[string]any{"kind": "Parse"}}, ErrParse},
		{"already exists", &sdk.ServerError{Kind: sdk.KindAlreadyExists, Message: "x"}, ErrRecordExists},
		{"unique index (4.1+)", &sdk.ServerError{Kind: sdk.KindAlreadyExists,
			Message: "Database index `idx_email` already contains 'a@x.io', with record `users:abc`"}, ErrUniqueViolation},
		{"not allowed", &sdk.ServerError{Code: -32002, Kind: sdk.KindNotAllowed, Message: "There was a problem with authentication",
			Details: map[string]any{"kind": "Auth", "details": map[string]any{"kind": "InvalidAuth"}}}, ErrPermission},
		{"other validation", &sdk.ServerError{Kind: sdk.KindValidation, Message: "Invalid params"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyError("", tc.err); got != tc.want {
				t.Errorf("classifyError = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestErrorIs(t *testing.T) {
	sdkErr := errors.Join(&sdk.QueryError{Message: "Database index `uniq` already contains 'a', with record `t:1`"})
	var err error = &Error{Op: "query", Query: "CREATE t SET a = 'a'", Err: sdkErr}

	if !errors.Is(err, ErrUniqueViolation) {
		t.Fatalf("errors.Is(err, ErrUniqueViolation) = false for %v", err)
	}
	for _, other := range []error{ErrRecordExists, ErrSchemaViolation, ErrParse, ErrPermission, ErrTransactionConflict} {
		if errors.Is(err, other) {
			t.Errorf("errors.Is(err, %v) = true, want false", other)
		}
	}
	// Still unwraps to the SDK error and works through fmt wrapping (as GORM's
	// AddError does when several errors accumulate).
	var qe *sdk.QueryError
	if !errors.As(err, &qe) {
		t.Error("errors.As(*sdk.QueryError) failed")
	}
	wrapped := fmt.Errorf("earlier error; %w", err)
	if !errors.Is(wrapped, ErrUniqueViolation) {
		t.Error("errors.Is through fmt.Errorf %w failed")
	}
	var serr *Error
	if !errors.As(wrapped, &serr) || serr.Op != "query" {
		t.Errorf("errors.As(*Error) = %v", serr)
	}

	status := newStatusError("exec", "q", "ERR", "Database record `t:1` already exists")
	if !errors.Is(status, ErrRecordExists) {
		t.Error("status error not classified as ErrRecordExists")
	}
	if errors.Is(&Error{Op: "query", Detail: "something else"}, ErrParse) {
		t.Error("unclassified error matched ErrParse")
	}
}

func TestWrapError(t *testing.T) {
	if wrapError("query", "q", nil) != nil {
		t.Error("wrapError(nil) != nil")
	}
	base := errors.New("boom")
	w := wrapError("create", "q", base)
	var serr *Error
	if !errors.As(w, &serr) || serr.Op != "create" || serr.Err != base {
		t.Errorf("wrapError = %#v", w)
	}
	if again := wrapError("insert", "", w); again != w {
		t.Error("wrapError re-wrapped an *Error")
	}
}
