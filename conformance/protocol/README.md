# SurrealDB cross-SDK conformance scenarios

This directory runs SurrealDB's official SDK conformance scenarios
([surrealdb-protocol](https://github.com/surrealdb/surrealdb-protocol),
`conformance/`) against **this driver**. The scenarios are YAML files that
describe end-to-end behaviour (connection, queries, errors, live queries,
transactions, sessions, streaming, import/export, protocol facts). Each SDK
takes part through a small *driver adapter* that speaks the runner's
line-delimited JSON on stdin/stdout.

| File | What |
|---|---|
| `main.go`, `values.go` | the adapter: each op goes through the driver's public API |
| `run.sh` | fetches surrealdb-protocol, builds the adapter, runs the runner, compares |
| `compare.ts` | compares the runner's `--report` with `expected_results.tsv` |
| `expected_results.tsv` | the outcome (`pass`/`fail`/`skip`) of every scenario × transport × server |

It is a separate Go module (`go.mod` with `replace ... => ../..`), so it is
**not** part of the published driver module.

The protocol is pinned to **surrealdb-protocol v0.15.0**
(`d6aba866653c4d271a10fe0df49aaabe3b82bd75`), the version the official Go SDK
(`surrealdb.go` v2.0.1, which this driver uses) pins. The scenarios need
nothing newer. The checkout lives outside the repo (`~/.cache/surrealdb-protocol`
by default).

## Run

You need Go, [Bun](https://bun.sh), git and a SurrealDB server. Start one per
version, with the capabilities the scenarios expect:

```sh
podman run -d --name sg-v3 -p 8003:8000 -e SURREAL_CAPS_ALLOW_ALL=true \
  -e SURREAL_CAPS_ALLOW_EXPERIMENTAL=files \
  docker.io/surrealdb/surrealdb:v3.3.2 start --user root --pass root memory
podman run -d --name sg-v4 -p 8004:8000 -e SURREAL_CAPS_ALLOW_ALL=true \
  docker.io/surrealdb/surrealdb:v4.0.2 start --user root --pass root memory
```

(4.0 rejects `files` as an experimental target: files are stable there.)

Then, from the repo root:

```sh
SURREAL_URL=http://localhost:8003 ./conformance/protocol/run.sh   # v3.3.2
SURREAL_URL=http://localhost:8004 ./conformance/protocol/run.sh   # v4.0.2
```

`run.sh` clones/fetches surrealdb-protocol at the pinned commit (and runs
`bun install` there once), builds the adapter, runs every scenario on `ws` and
`http`, and compares each outcome with the server's block of
`expected_results.tsv` (the label, e.g. `v4.0.2`, comes from `/version`, or pass
it as the first argument). Exit status: `0` matches (improvements are listed),
`1` regressions (a new failure, or a recorded pass that no longer passes), `2`
harness error. `TRANSPORT=ws` limits the transports, `OUT=dir` keeps the
binary, `runner.log` and `report.json`, and `UPDATE=1` rewrites the label's
block of `expected_results.tsv` from the run.

For CI (owned by `ci.yml`, not added here): start the server container for the
matrix version and run
`SURREAL_URL=http://localhost:8000 ./conformance/protocol/run.sh v3.3.2` (or
`v4.0.2`) after `oven-sh/setup-bun`; a non-zero exit fails the job.

Run one scenario by hand, from the surrealdb-protocol checkout:

```sh
go build -o /tmp/sgorm-driver ./conformance/protocol    # from this repo
SURREAL_URL=http://localhost:8004 bun conformance/runner/cli.ts \
  --driver /tmp/sgorm-driver --filter '^live-' --transport ws
```

With `SURREAL_URL` set, the `deny-*` scenarios are skipped: they need a server
started with their own flags. Without it the runner starts `surreal` itself
(`SURREAL_BIN`), but it sets `SURREAL_CAPS_ALLOW_EXPERIMENTAL=files`, which a
4.0.2 binary refuses to start with (a runner issue at v0.15.0).

## How each op maps to the driver

| Op | Driver API | Notes |
|---|---|---|
| `connect` | — | records the URL; the driver connects and signs in in one step (`gorm.Open`), so the handle is opened on `signin` |
| `signin` (system user) | `gorm.Open(surrealdb.New(surrealdb.Config{Endpoint, Namespace, Database, Username, Password}))` | the result is `null`: the driver does not expose the token. Until `use`, the handle uses `conformance`/`conformance_adapter` |
| `use` | reopens with the new `Namespace`/`Database` | `null` namespace/database: Unsupported (the driver always selects both) |
| `query` | `db.Raw(stmt, map[string]any{...}).Rows()` per statement | see below |
| `ping` | `db.DB()` → `(*sql.DB).Ping` | |
| `begin` / `commit` / `cancel` | `db.Begin()` / `tx.Commit()` / `tx.Rollback()`; `query` with `txn` runs on `tx` | over HTTP `db.Begin` refuses up front (Unsupported) |
| `live` / `live_id` / `next_notification` / `kill` | `surrealdb.Live(db, table, LiveOptions{Diff})`, `LiveQuery.ID()`, `Notifications()`, `Close()` | `record` is the record's `id` field: `LiveNotification` has no record id of its own |
| `close` | `(*sql.DB).Close` | |
| everything else | Unsupported (a skip) | `version`, `run`, `signup`, `authenticate`, `invalidate`, `info`, `set`, `unset`, `query_stream`, `live_of`, sessions, `import`/`export`, `raw_rpc`/`raw_http`, `format: cbor.2` |

`query`: the driver's raw-query API returns the **first** statement's result as
rows (`db.Raw(...).Rows()` / `Scan`), so the adapter splits the text on its
top-level `;` and runs each statement on its own. A text with `BEGIN`/`COMMIT`/
`CANCEL` statements cannot be split without changing its meaning: Unsupported.
Query variables are bound as GORM named arguments (`$name` → `@name`). The
statement's value is rebuilt from the rows: one row per record, a single
`value` column for scalars; a `RETURN` or `... ONLY ...` statement reports its
single row as the value. Row values are what database/sql carries — `int64`,
`float64`, `string`, `bool`, `time.Time`, JSON text for nested values — so
record ids come back as their SurrealQL text (`person:⟨1⟩`), decimals as
strings, and NONE as `null`.

Errors: a statement error is reported per statement, a call error (parse error,
finished transaction) fails the op. The kind is the server's structured kind
when the driver's error chain carries a `*surrealdb.ServerError` (RPC-level
errors); per-statement errors only carry a message (the SDK's `QueryError`), so
their kind comes from the driver's sentinels: `ErrParse`/`ErrSchemaViolation`
→ `Validation`, `ErrRecordExists`/`ErrUniqueViolation` → `AlreadyExists`,
`ErrPermission` → `NotAllowed`, `ErrTransactionConflict` →
`Query/TransactionConflict`, `ErrThrown` → `Thrown`, `ErrQueryTimeout` →
`Query/TimedOut`, `ErrTableNotFound` → `NotFound/Table`, `sql.ErrTxDone` →
`Validation`, anything else `Unclassified`. The adapter never builds details
the sentinel does not imply (no record id parsed out of a message).

## Current results

148 runs per server (74 scenarios × ws/http, including runs that do not apply
to a transport, which count as skips).

| Scenario file | v3.3.2 ws | v3.3.2 http | v4.0.2 ws | v4.0.2 http |
|---|---|---|---|---|
| connection | 2 / 3 / 10 | 2 / 2 / 11 | 2 / 3 / 10 | 2 / 2 / 11 |
| deny | 0 / 0 / 6 | 0 / 0 / 6 | 0 / 0 / 6 | 0 / 0 / 6 |
| import-export | 0 / 2 / 4 | 0 / 2 / 4 | 0 / 2 / 4 | 0 / 2 / 4 |
| live | 4 / 1 / 1 | 0 / 0 / 6 | 4 / 1 / 1 | 0 / 0 / 6 |
| protocol | 0 / 0 / 7 | 0 / 0 / 7 | 0 / 0 / 7 | 0 / 0 / 7 |
| query | 5 / 3 / 4 | 5 / 3 / 4 | 5 / 4 / 3 | 5 / 4 / 3 |
| sessions | 0 / 0 / 8 | 0 / 0 / 8 | 0 / 0 / 8 | 0 / 0 / 8 |
| streaming | 0 / 0 / 7 | 0 / 0 / 7 | 0 / 0 / 7 | 0 / 0 / 7 |
| transactions | 2 / 1 / 4 | 1 / 0 / 6 | 2 / 1 / 4 | 1 / 0 / 6 |
| **total** | **13 / 10 / 51** | **8 / 7 / 59** | **13 / 11 / 50** | **8 / 8 / 58** |

(pass / fail / skip; v4.1.4 gives the v4.0.2 numbers). Passing:
`signin-wrong-password-is-invalid-auth`,
`use-selects-namespace-and-database`, `query-statements-are-not-atomic`,
`query-parse-error-fails-the-whole-call`,
`query-failed-statement-does-not-fail-the-others`,
`query-timeout-is-query-timedout`,
`query-in-a-later-session-sees-committed-writes` (ws and http);
`live-create-update-delete`, `live-kill-stops-notifications`,
`live-killed-when-table-removed`, `live-id-is-a-uuid`,
`transaction-cancel-discards-writes`, `transaction-is-finished-after-commit`
(ws); `transaction-not-over-http` (http).

### Why the failures fail

By design — the driver is a GORM driver and hands results over as
database/sql rows:

- `query-one-result-per-statement`: `RETURN [3]` comes back as the single row
  `3`; rows cannot tell a one-element array from its element.
- `query-record-key-types-are-distinct`, `transaction-isolates-writes-until-commit`:
  record ids are SurrealQL text (`person:1` and `person:⟨1⟩` stay distinct, but
  are not typed). Isolation itself is not what fails.
- `query-variables-do-not-leak-into-the-session`: NONE and NULL are both `nil`
  in a row (the variable does not leak).
- `query-sized-numbers-widen-over-plain-cbor` (4.0 only): a `u64` above
  `MaxInt64` is its decimal text, not a decimal value.
- `signin-root-returns-a-token`: the driver signs in inside `gorm.Open` and
  does not expose the token.

Driver/SDK gaps:

- `query-error-kinds-are-structured`: its `THROW` and missing-table steps pass
  (`ErrThrown`, `ErrTableNotFound`), but a duplicate record must carry
  `details: {kind: Record, details: {id}}`. SurrealDB 3.3/4.0/4.1 send `kind`
  and `details` with every failed statement, but surrealdb.go v2.0.1's
  `QueryError` keeps only the message, so the driver has no details to give.
- `live-diff-sends-patches`: a diff notification has no record id. The server
  protocol carries one (`record`), but the SDK's `connection.Notification`
  has no field for it, and an UPDATE patch (`/name`) does not contain the id,
  so the driver cannot give it in every case.

Runner (surrealdb-protocol v0.15.0): an op the adapter answers `Unsupported` on
a step that expects an error is matched as that error instead of being a skip,
so `import-reports-failed-statements`, `import-needs-option-import` (ws, http)
and `protected-variables-cannot-be-set` (ws) fail although the driver simply
has no import or session-variable API.
