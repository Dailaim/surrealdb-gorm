// Command protocol is a conformance driver for SurrealDB's cross-SDK scenarios
// (github.com/surrealdb/surrealdb-protocol, conformance/README.md). It reads
// the runner's requests from stdin and answers on stdout, one JSON object per
// line, and implements every op through the surrealdb-gorm driver's public
// API: gorm.Open(surrealdb.New(Config)), db.Raw(...).Rows(), db.Begin(),
// surrealdb.Live, ... Ops the driver has no API for answer Unsupported, so the
// runner reports them as skips. It never talks to the SDK directly: the point
// is to measure the driver.
//
// See README.md for the mapping of each op and its known limits.
package main

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"regexp"
	"strings"
	"time"

	surrealdb "github.com/dailaim/surrealdb-gorm/v2"
	sdk "github.com/surrealdb/surrealdb.go/v2"
	"github.com/surrealdb/surrealdb.go/v2/pkg/constants"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// request is one line from the runner.
type request struct {
	ID   int64                      `json:"id"`
	Op   string                     `json:"op"`
	Args map[string]json.RawMessage `json:"args"`
}

// errorInfo is the protocol's error shape.
type errorInfo struct {
	Kind    string `json:"kind"`
	Message string `json:"message,omitempty"`
	Details any    `json:"details,omitempty"`
	Code    int    `json:"code,omitempty"`
}

// opError is an op failure reported to the runner.
type opError struct{ info errorInfo }

func (e *opError) Error() string { return e.info.Kind + ": " + e.info.Message }

func unsupported(format string, a ...any) error {
	return &opError{errorInfo{Kind: "Unsupported", Message: fmt.Sprintf(format, a...)}}
}

// adapter holds the driver state of one scenario run.
type adapter struct {
	url       string // RPC endpoint from connect
	connected bool   // connect was called (and close was not)
	user      string // system-user credentials from signin
	pass      string
	ns, db    string // the namespace and database the open handle uses

	gdb   *gorm.DB            // the open driver handle, nil until signin
	txns  map[string]*gorm.DB // begin handles
	lives map[string]*surrealdb.LiveQuery
	next  int
}

// Before `use` names one, the handle is opened on this database of the
// runner's namespace. The runner always uses the namespace "conformance".
const (
	placeholderNS = "conformance"
	placeholderDB = "conformance_adapter"
)

func main() {
	a := &adapter{txns: map[string]*gorm.DB{}, lives: map[string]*surrealdb.LiveQuery{}}
	in := bufio.NewReader(os.Stdin)
	out := bufio.NewWriter(os.Stdout)
	for {
		line, err := in.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var req request
			if jerr := json.Unmarshal(line, &req); jerr != nil {
				log.Printf("bad request: %v", jerr)
			} else {
				res, oerr := a.dispatch(req)
				resp := map[string]any{"id": req.ID}
				if oerr != nil {
					resp["ok"] = false
					resp["error"] = toErrorInfo(oerr)
				} else {
					resp["ok"] = true
					resp["result"] = res
				}
				b, merr := json.Marshal(resp)
				if merr != nil {
					b, _ = json.Marshal(map[string]any{"id": req.ID, "ok": false,
						"error": errorInfo{Kind: "Internal", Message: "encode: " + merr.Error()}})
				}
				out.Write(b)
				out.WriteByte('\n')
				out.Flush()
			}
		}
		if err != nil {
			if err != io.EOF {
				log.Printf("stdin: %v", err)
			}
			break
		}
	}
	a.closeDB()
	os.Exit(0)
}

func (a *adapter) dispatch(req request) (any, error) {
	args := req.Args
	switch req.Op {
	case "hello":
		return map[string]any{
			"name":    "surrealdb-gorm",
			"version": "v2",
			"ops": []string{"connect", "close", "ping", "signin", "use", "query",
				"live", "live_id", "next_notification", "kill", "begin", "commit", "cancel"},
		}, nil
	case "connect":
		return a.connect(args)
	case "close":
		a.closeDB()
		a.connected = false
		a.user, a.pass = "", ""
		return nil, nil
	case "ping":
		return a.ping(args)
	case "signin":
		return a.signin(args)
	case "use":
		return a.use(args)
	case "query":
		return a.query(args)
	case "begin":
		return a.begin(args)
	case "commit", "cancel":
		return a.finishTx(req.Op, args)
	case "live":
		return a.live(args)
	case "live_id":
		l, err := a.sub(args)
		if err != nil {
			return nil, err
		}
		return map[string]any{"$uuid": l.ID()}, nil
	case "next_notification":
		return a.nextNotification(args)
	case "kill":
		if err := noContext(args, "kill"); err != nil {
			return nil, err
		}
		l, err := a.sub(args)
		if err != nil {
			return nil, err
		}
		return nil, l.Close()
	case "version":
		return nil, unsupported("the driver has no API for the server version")
	case "run":
		return nil, unsupported("the driver has no API to call a function by name (run)")
	case "signup", "authenticate", "invalidate", "info":
		return nil, unsupported("the driver only signs in system users, from the DSN/Config")
	case "set", "unset":
		return nil, unsupported("the driver has no session variables API")
	case "query_stream":
		return nil, unsupported("the driver has no streaming query API")
	case "live_of":
		return nil, unsupported("the driver can only start live queries (surrealdb.Live), not attach to one by id")
	case "new_session", "fork_session", "list_sessions", "close_session":
		return nil, unsupported("the driver has no multi-session API")
	case "import", "export":
		return nil, unsupported("the driver has no import/export API")
	case "raw_rpc", "raw_http":
		return nil, unsupported("protocol-level op, for the reference adapter only")
	}
	return nil, unsupported("unknown op %s", req.Op)
}

// --- connection ----------------------------------------------------------

func (a *adapter) connect(args map[string]json.RawMessage) (any, error) {
	var url, transport, format string
	str(args, "url", &url)
	str(args, "transport", &transport)
	str(args, "format", &format)
	if format != "" && format != "cbor" {
		return nil, unsupported("the driver speaks plain cbor only, not %s", format)
	}
	a.closeDB()
	a.url = url
	a.connected = true
	a.user, a.pass = "", ""
	a.ns, a.db = placeholderNS, placeholderDB
	// gorm.Open signs in as part of connecting; the handle is opened on signin.
	return nil, nil
}

// open (re)opens the driver handle with the current endpoint, credentials,
// namespace and database: gorm.Open(surrealdb.New(Config{...})).
func (a *adapter) open() error {
	a.closeDB()
	gdb, err := gorm.Open(surrealdb.New(surrealdb.Config{
		Endpoint:  a.url,
		Namespace: a.ns,
		Database:  a.db,
		Username:  a.user,
		Password:  a.pass,
	}), &gorm.Config{Logger: logger.New(log.New(os.Stderr, "", 0), logger.Config{LogLevel: logger.Silent})})
	if err != nil {
		return err
	}
	a.gdb = gdb
	return nil
}

func (a *adapter) closeDB() {
	for k, l := range a.lives {
		_ = l.Close()
		delete(a.lives, k)
	}
	for k, tx := range a.txns {
		_ = tx.Rollback().Error
		delete(a.txns, k)
	}
	if a.gdb != nil {
		if sqlDB, err := a.gdb.DB(); err == nil {
			_ = sqlDB.Close()
		}
		a.gdb = nil
	}
}

// handle returns the open driver handle, or Unsupported when there is none:
// the driver cannot connect without system-user credentials.
func (a *adapter) handle(op string) (*gorm.DB, error) {
	if !a.connected {
		return nil, &opError{errorInfo{Kind: "Connection", Message: "not connected"}}
	}
	if a.gdb == nil {
		return nil, unsupported("the driver cannot run %s before signin: it connects with system-user credentials only (no anonymous connection)", op)
	}
	return a.gdb, nil
}

func (a *adapter) ping(args map[string]json.RawMessage) (any, error) {
	if err := noContext(args, "ping"); err != nil {
		return nil, err
	}
	gdb, err := a.handle("ping")
	if err != nil {
		return nil, err
	}
	sqlDB, err := gdb.DB()
	if err != nil {
		return nil, err
	}
	return nil, sqlDB.Ping()
}

func (a *adapter) signin(args map[string]json.RawMessage) (any, error) {
	if err := noContext(args, "signin"); err != nil {
		return nil, err
	}
	var creds map[string]json.RawMessage
	if raw, ok := args["credentials"]; ok {
		_ = json.Unmarshal(raw, &creds)
	}
	var user, pass string
	str(creds, "user", &user)
	str(creds, "pass", &pass)
	if user == "" || len(creds) != 2 {
		return nil, unsupported("the driver signs in root system users only (user/pass), not record, bearer or scoped access")
	}
	if !a.connected {
		return nil, &opError{errorInfo{Kind: "Connection", Message: "not connected"}}
	}
	a.user, a.pass = user, pass
	if err := a.open(); err != nil {
		a.user, a.pass = "", ""
		return nil, err
	}
	// The driver does not expose the session token.
	return nil, nil
}

func (a *adapter) use(args map[string]json.RawMessage) (any, error) {
	if err := noContext(args, "use"); err != nil {
		return nil, err
	}
	var ns, db *string
	if raw, ok := args["namespace"]; ok {
		_ = json.Unmarshal(raw, &ns)
	}
	if raw, ok := args["database"]; ok {
		_ = json.Unmarshal(raw, &db)
	}
	if ns == nil || db == nil || *ns == "" || *db == "" {
		return nil, unsupported("the driver always selects a namespace and a database (DSN/Config); it cannot unset them")
	}
	if _, err := a.handle("use"); err != nil {
		return nil, err
	}
	// Selecting another namespace/database means a handle opened with them.
	if *ns != a.ns || *db != a.db {
		prevNS, prevDB := a.ns, a.db
		a.ns, a.db = *ns, *db
		if err := a.open(); err != nil {
			a.ns, a.db = prevNS, prevDB
			return nil, err
		}
	}
	return map[string]any{"namespace": a.ns, "database": a.db}, nil
}

// --- queries ----------------------------------------------------------------

// scope returns the handle a request runs on: the transaction named by txn,
// or the connection's handle. Sessions other than the default are refused.
func (a *adapter) scope(op string, args map[string]json.RawMessage) (*gorm.DB, error) {
	if raw, ok := args["session"]; ok && string(raw) != "null" {
		return nil, unsupported("the driver has no multi-session API")
	}
	if raw, ok := args["txn"]; ok && string(raw) != "null" {
		var h string
		_ = json.Unmarshal(raw, &h)
		tx, ok := a.txns[h]
		if !ok {
			return nil, &opError{errorInfo{Kind: "Validation", Message: "unknown transaction handle " + h}}
		}
		return tx, nil
	}
	return a.handle(op)
}

var leadingKeyword = regexp.MustCompile(`^\s*([A-Za-z]+)`)

func firstKeyword(stmt string) string {
	m := leadingKeyword.FindStringSubmatch(stmt)
	if m == nil {
		return ""
	}
	return strings.ToUpper(m[1])
}

func (a *adapter) query(args map[string]json.RawMessage) (any, error) {
	var sqlText string
	str(args, "sql", &sqlText)
	vars := map[string]any{}
	if raw, ok := args["vars"]; ok && string(raw) != "null" {
		v, err := decodeTyped(raw)
		if err != nil {
			return nil, err
		}
		m, ok := v.(map[string]any)
		if !ok {
			return nil, &opError{errorInfo{Kind: "Validation", Message: "vars is not an object"}}
		}
		vars = m
	}
	gdb, err := a.scope("query", args)
	if err != nil {
		return nil, err
	}
	stmts := splitStatements(sqlText)
	for _, s := range stmts {
		switch firstKeyword(s) {
		case "BEGIN", "COMMIT", "CANCEL":
			// db.Raw reports one result (the first statement's); a block can
			// only be reported statement by statement if it is split, and a
			// split block is no longer one transaction.
			return nil, unsupported("the driver reports one result per call; a BEGIN ... COMMIT block cannot be split into per-statement calls")
		}
	}
	results := make([]any, 0, len(stmts))
	for _, s := range stmts {
		val, err := runStatement(gdb, s, vars)
		if err != nil {
			if isStatementError(err) {
				results = append(results, map[string]any{"ok": false, "error": toErrorInfo(err)})
				continue
			}
			// A failure of the whole call (parse error, closed transaction...).
			return nil, err
		}
		results = append(results, map[string]any{"ok": true, "result": val})
	}
	return results, nil
}

// runStatement runs one statement with db.Raw(...).Rows() and rebuilds its
// value from the rows the driver returns.
func runStatement(gdb *gorm.DB, stmt string, vars map[string]any) (any, error) {
	q, used := namedSQL(stmt, vars)
	var tx *gorm.DB
	if len(used) > 0 {
		tx = gdb.Raw(q, used)
	} else {
		tx = gdb.Raw(q)
	}
	rows, err := tx.Rows()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	out := []any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		if len(cols) == 1 && cols[0] == "value" {
			out = append(out, encodeTyped(vals[0]))
			continue
		}
		row := make(map[string]any, len(cols))
		for i, c := range cols {
			row[c] = encodeTyped(vals[i])
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The driver hands every result over as rows. A statement that returns a
	// single value (RETURN, ... ONLY ...) comes back as one row: report the row.
	if kw := firstKeyword(stmt); kw == "RETURN" || onlyRe.MatchString(stmt) {
		switch len(out) {
		case 0:
			return nil, nil
		case 1:
			return out[0], nil
		}
	}
	return out, nil
}

var onlyRe = regexp.MustCompile(`(?i)\bONLY\b`)

// namedSQL rewrites each $name of a query variable to GORM's named-argument
// syntax (@name) and returns the variables it uses, so they are bound by
// db.Raw(sql, map[string]any{...}).
func namedSQL(stmt string, vars map[string]any) (string, map[string]any) {
	used := map[string]any{}
	for name, v := range vars {
		re := regexp.MustCompile(`\$` + regexp.QuoteMeta(name) + `\b`)
		if re.MatchString(stmt) {
			stmt = re.ReplaceAllString(stmt, "@"+name)
			used[name] = v
		}
	}
	return stmt, used
}

// --- transactions -----------------------------------------------------------

func (a *adapter) begin(args map[string]json.RawMessage) (any, error) {
	if raw, ok := args["session"]; ok && string(raw) != "null" {
		return nil, unsupported("the driver has no multi-session API")
	}
	if raw, ok := args["txn"]; ok && string(raw) != "null" {
		return nil, unsupported("nested transactions")
	}
	gdb, err := a.handle("begin")
	if err != nil {
		return nil, err
	}
	tx := gdb.Begin()
	if tx.Error != nil {
		return nil, tx.Error
	}
	a.next++
	h := fmt.Sprintf("txn-%d", a.next)
	a.txns[h] = tx
	return h, nil
}

func (a *adapter) finishTx(op string, args map[string]json.RawMessage) (any, error) {
	if raw, ok := args["session"]; ok && string(raw) != "null" {
		return nil, unsupported("the driver has no multi-session API")
	}
	var h string
	str(args, "txn", &h)
	tx, ok := a.txns[h]
	if !ok {
		return nil, &opError{errorInfo{Kind: "Validation", Message: "unknown transaction handle " + h}}
	}
	// The handle stays known after commit/cancel: using it again must fail in
	// the driver (sql.ErrTxDone), not in the adapter.
	if op == "commit" {
		return nil, tx.Commit().Error
	}
	return nil, tx.Rollback().Error
}

// --- live queries -----------------------------------------------------------

func (a *adapter) live(args map[string]json.RawMessage) (any, error) {
	if err := noContext(args, "live"); err != nil {
		return nil, err
	}
	gdb, err := a.handle("live")
	if err != nil {
		return nil, err
	}
	var table string
	var diff bool
	str(args, "table", &table)
	if raw, ok := args["diff"]; ok {
		_ = json.Unmarshal(raw, &diff)
	}
	l, err := surrealdb.Live(gdb, table, surrealdb.LiveOptions{Diff: diff})
	if err != nil {
		return nil, err
	}
	a.next++
	h := fmt.Sprintf("live-%d", a.next)
	a.lives[h] = l
	return h, nil
}

func (a *adapter) sub(args map[string]json.RawMessage) (*surrealdb.LiveQuery, error) {
	var h string
	str(args, "subscription", &h)
	l, ok := a.lives[h]
	if !ok {
		return nil, &opError{errorInfo{Kind: "NotFound", Message: "unknown subscription " + h}}
	}
	return l, nil
}

func (a *adapter) nextNotification(args map[string]json.RawMessage) (any, error) {
	l, err := a.sub(args)
	if err != nil {
		return nil, err
	}
	timeout := 5000.0
	if raw, ok := args["timeout"]; ok && string(raw) != "null" {
		_ = json.Unmarshal(raw, &timeout)
	}
	select {
	case n, ok := <-l.Notifications():
		if !ok {
			return nil, nil // the query ended: nothing more arrives
		}
		out := map[string]any{"action": string(n.Action)}
		if n.Action == surrealdb.LiveKilled {
			return out, nil
		}
		if n.Patch != nil {
			patch := make([]any, len(n.Patch))
			for i, p := range n.Patch {
				patch[i] = encodeTyped(p)
			}
			out["result"] = patch
		} else if n.Result != nil {
			out["result"] = encodeTyped(n.Result)
			// The driver's LiveNotification has no record id of its own; the
			// record's id field is the closest it exposes.
			if id, ok := n.Result["id"]; ok {
				out["record"] = encodeTyped(id)
			}
		}
		return out, nil
	case <-time.After(time.Duration(timeout) * time.Millisecond):
		return nil, nil
	}
}

// --- errors -----------------------------------------------------------------

// isStatementError reports whether err is the failure of one statement in a
// query response (as opposed to the whole call).
func isStatementError(err error) bool {
	var qe *sdk.QueryError
	if errors.As(err, &qe) {
		return true
	}
	var de *surrealdb.Error
	return errors.As(err, &de) && de.Status != "" && de.Status != "OK"
}

// toErrorInfo maps an error from the driver to the protocol's error shape. The
// server's structured error (kind, details, code), when the driver exposes it
// through its *surrealdb.Error chain, wins; otherwise the driver's sentinel
// classification gives the kind.
func toErrorInfo(err error) errorInfo {
	var oe *opError
	if errors.As(err, &oe) {
		return oe.info
	}
	if errors.Is(err, constants.ErrTransactionsNotSupported) || errors.Is(err, constants.ErrSessionsNotSupported) {
		// The driver refuses up front (db.Begin over HTTP), passing the SDK's
		// sentinel on: this is "cannot do it", not a server error.
		return errorInfo{Kind: "Unsupported", Message: err.Error()}
	}
	var se *sdk.ServerError
	if errors.As(err, &se) {
		info := errorInfo{Kind: se.Kind, Message: se.Message, Code: se.Code}
		if info.Kind == "" {
			info.Kind = "Internal"
		}
		if se.Details != nil {
			info.Details = encodeTyped(se.Details)
		}
		return info
	}
	msg := err.Error()
	var qe *sdk.QueryError
	if errors.As(err, &qe) {
		msg = qe.Message
	}
	switch {
	case errors.Is(err, sql.ErrTxDone):
		// The driver refuses a finished transaction itself, as database/sql
		// does; the server would answer Validation ("Transaction not found").
		return errorInfo{Kind: "Validation", Message: msg}
	case errors.Is(err, surrealdb.ErrParse):
		return errorInfo{Kind: "Validation", Message: msg}
	case errors.Is(err, surrealdb.ErrRecordExists), errors.Is(err, surrealdb.ErrUniqueViolation):
		return errorInfo{Kind: "AlreadyExists", Message: msg}
	case errors.Is(err, surrealdb.ErrPermission):
		return errorInfo{Kind: "NotAllowed", Message: msg}
	case errors.Is(err, surrealdb.ErrSchemaViolation):
		return errorInfo{Kind: "Validation", Message: msg}
	case errors.Is(err, surrealdb.ErrTransactionConflict):
		return errorInfo{Kind: "Query", Message: msg, Details: map[string]any{"kind": "TransactionConflict"}}
	case errors.Is(err, surrealdb.ErrThrown):
		return errorInfo{Kind: "Thrown", Message: msg}
	case errors.Is(err, surrealdb.ErrQueryTimeout):
		return errorInfo{Kind: "Query", Message: msg, Details: map[string]any{"kind": "TimedOut"}}
	case errors.Is(err, surrealdb.ErrTableNotFound):
		return errorInfo{Kind: "NotFound", Message: msg, Details: map[string]any{"kind": "Table"}}
	}
	// Not one of the classes the driver recognises: it exposes no kind.
	return errorInfo{Kind: "Unclassified", Message: msg}
}

// --- helpers ----------------------------------------------------------------

func str(args map[string]json.RawMessage, key string, dst *string) {
	if raw, ok := args[key]; ok {
		_ = json.Unmarshal(raw, dst)
	}
}

// noContext refuses a session or transaction context for ops the driver only
// has on the connection.
func noContext(args map[string]json.RawMessage, op string) error {
	if raw, ok := args["session"]; ok && string(raw) != "null" {
		return unsupported("the driver has no multi-session API")
	}
	if raw, ok := args["txn"]; ok && string(raw) != "null" {
		return unsupported("the driver has no %s inside a transaction", op)
	}
	return nil
}
