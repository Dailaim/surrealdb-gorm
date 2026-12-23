# GORM conformance suite

`gorm/` is a vendored copy of GORM's own test suite (`tests/` of
github.com/go-gorm/gorm at tag **v1.31.2**, module `gorm.io/gorm/tests`) — the
suite GORM runs for its postgres/mysql/sqlite/sqlserver drivers. It is a separate
Go module (own `go.mod`, `replace github.com/dailaim/surrealdb-gorm/v2 => ../..`),
so it is **not** part of the published driver module. See `gorm/NOTICE` for
provenance and the exact local modifications.

`REPORT.md` is the triage of the current results; `expected_failures.txt` lists
every test that currently fails or crashes.

SurrealDB's own cross-SDK conformance scenarios (surrealdb-protocol) run through
a separate adapter in [`protocol/`](protocol/README.md).

## Run

Start a server (any SurrealDB 3.3+ / 4.x; CI runs `v3.3`, `v4.0`, `v4.1` and `nightly`):

```sh
podman run -d --name sg-conf -p 8000:8000 docker.io/surrealdb/surrealdb:v4.1 start --user root --pass root memory
```

Then, from the repo root:

```sh
SURREALDB_DSN="ws://localhost:8000/rpc?namespace=test&database=conf&username=root&password=root" \
  ./conformance/run.sh v4.1      # or v3.3, v4.0, nightly
```

`run.sh` builds the test binary, runs the whole suite with `-p 1` semantics (one
binary, sequential tests), and:

- skips tests marked `CRASH` in `expected_failures.txt` in the main run (a panic
  or a fatal stack overflow kills the whole test binary) and then runs each of
  them alone, so one crash never hides other results;
- detects *new* crashes, re-runs without them, and reports them;
- exits `1` if any test fails/crashes that is not in `expected_failures.txt`
  (for the given server label), `0` otherwise, and lists tests that started
  passing so they can be removed from the file.

Logs and `results.tsv` go to `$OUT` (default: a fresh temp dir).

Run a single test by hand:

```sh
cd conformance/gorm
GORM_DIALECT=surrealdb GORM_DSN="ws://localhost:8000/rpc?namespace=test&database=conf&username=root&password=root" \
  DEBUG=true go test -count=1 -run '^TestCreate$' -v .
```

`DEBUG=true` logs every statement the driver sends; `DEBUG=false` silences it.
Each process start drops and re-migrates GORM's shared tables (`RunMigrations`).

## expected_failures.txt format

One test per line: `<TestName><TAB><FAIL|CRASH|FLAKY>[<TAB><server label>]`. A
third column restricts the line to one server label, the argument given to
`run.sh` (CI passes the image tag: `v3.3`, `v4.0`, `v4.1`, `nightly`); lines
without it apply to all servers. `FLAKY` tests are allowed to pass or fail. `#` starts a
comment.

## Harness adaptations

Kept minimal and marked `surrealdb-gorm adaptation` in the code:

- `tests_test.go`: `surrealdb` case in `OpenTestConnection`; skip the `*sql.DB`
  ping in `init` (the driver's `DB.DB()` returns `gorm.ErrInvalidDB`); use
  `surrealdbDropTable` in `RunMigrations` (the driver lacks `Migrator.DropTable`).
- `surrealdb_adapt_test.go`: `surrealdbDropTable` (`REMOVE TABLE IF EXISTS`).
- `sql_builder_test.go`: `replaceQuoteInSQL` treats `surrealdb` like MySQL (backticks).
- `lru_test.go` removed: it imports `gorm.io/gorm/internal/lru`, which is not
  importable from outside the gorm module, and does not touch any driver.

Tests that call `DropTable`/`DB.DB()` themselves still exercise the driver and
fail accordingly.

## not_applicable.txt

Tests that check SQL-only behaviour SurrealDB cannot have (exact SQL text, the
`varchar` type name, JOIN views…). Each line is `<Test><TAB><reason>`. `run.sh`
never runs them and reports them as `N/A`. A test is only added here after an
adaptation in the driver was attempted and turned out impossible or wrong;
GORM's tests themselves are never edited.
