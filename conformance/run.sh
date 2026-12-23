#!/usr/bin/env bash
# Runs GORM's official test suite (vendored in ./gorm) against a SurrealDB server
# and compares the result with expected_failures.txt.
#
#   SURREALDB_DSN="ws://localhost:8000/rpc?namespace=test&database=conf&username=root&password=root" \
#     ./conformance/run.sh [server-label]
#
# server-label (e.g. v3.3.2 / v4.0.2) selects server-specific lines of
# expected_failures.txt. Exit status: 0 = no new failures, 1 = new failures
# (regressions), 2 = harness error. Results land in $OUT (default: a temp dir).
set -u
here=$(cd "$(dirname "$0")" && pwd)
label=${1:-}
out=${OUT:-$(mktemp -d)}
expected=$here/expected_failures.txt
# not_applicable.txt: "<Test>\t<reason>". Those tests are never run (they test
# SQL-only behaviour; see the file for each reason) and are reported as N/A.
not_applicable=$here/not_applicable.txt
: "${SURREALDB_DSN:?set SURREALDB_DSN}"
# GORM's suite assumes an empty database: tables outside RunMigrations' list
# survive between runs and make results order-dependent. Use a fresh database
# per invocation (set KEEP_DB=1 to use the DSN's database as is).
dsn=$SURREALDB_DSN
if [ -z "${KEEP_DB:-}" ]; then
	dsn=$(echo "$dsn" | sed -E "s/([?&]database=)[^&]*/\1conformance_$(date +%s)_$$/")
fi
export GORM_DIALECT=surrealdb GORM_DSN="$dsn" DEBUG=${DEBUG:-false}

# expected_failures.txt: "<Test>\t<FAIL|CRASH|FLAKY>[\t<only-on-label>]"; '#' comments.
# FLAKY tests may pass or fail without affecting the exit status.
expected_for_label() {
	grep -v '^#' "$expected" | awk -F'\t' -v l="$label" 'NF>=2 && ($3=="" || $3==l) {print $1"\t"$2}'
}

(cd "$here/gorm" && go test -c -o "$out/gorm.test" .) || exit 2

# Known crashers (panic / fatal error kill the whole test binary) are skipped in
# the main run and executed one by one afterwards.
skip=$(expected_for_label | awk -F'\t' '$2=="CRASH"{print $1}' | paste -sd'|')
na=$(grep -v '^#' "$not_applicable" 2>/dev/null | awk -F'\t' 'NF>=2 {print $1}' | paste -sd'|')
i=0
while :; do
	i=$((i + 1))
	args=(-test.v -test.count=1 -test.timeout=30m)
	skipre=$(printf '%s\n%s\n' "$na" "$skip" | grep -v '^$' | paste -sd'|')
	[ -n "$skipre" ] && args+=("-test.skip=^($skipre)\$")
	"$out/gorm.test" "${args[@]}" >"$out/run$i.log" 2>&1
	if tail -n 3 "$out/run$i.log" | grep -qE '^(PASS|FAIL)$' && ! grep -qE '^(panic:|fatal error:)' "$out/run$i.log"; then
		break
	fi
	crasher=$(grep -E '^=== (RUN|CONT)   Test[^/ ]*$' "$out/run$i.log" | tail -1 | awk '{print $3}')
	[ -z "$crasher" ] && { echo "harness: could not identify crashing test (see $out/run$i.log)"; exit 2; }
	echo "new crash in $crasher, re-running without it"
	skip="${skip:+$skip|}$crasher"
	[ $i -gt 50 ] && exit 2
done

status() { # parse top-level results of a -test.v log
	awk '/^--- (PASS|FAIL|SKIP): Test/ {s=$2; sub(":","",s); print $3"\t"s}' "$1"
}
status "$out/run$i.log" >"$out/results.tsv"
for t in ${skip//|/ }; do
	"$out/gorm.test" -test.v -test.count=1 -test.timeout=5m -test.run "^$t\$" >"$out/single-$t.log" 2>&1
	if grep -qE '^(panic:|fatal error:|runtime: goroutine stack)' "$out/single-$t.log"; then
		echo "$t	CRASH" >>"$out/results.tsv"
	else
		status "$out/single-$t.log" | grep "^$t	" >>"$out/results.tsv" || echo "$t	CRASH" >>"$out/results.tsv"
	fi
done
for t in ${na//|/ }; do
	echo "$t	N/A" >>"$out/results.tsv"
done
sort -o "$out/results.tsv" "$out/results.tsv"

echo "results ($out/results.tsv):"
cut -f2 "$out/results.tsv" | sort | uniq -c

actual_bad=$(awk -F'\t' '$2=="FAIL"||$2=="CRASH"{print $1}' "$out/results.tsv" | sort)
expected_bad=$(expected_for_label | cut -f1 | sort)
new=$(comm -23 <(echo "$actual_bad") <(echo "$expected_bad") | grep -v '^$')
flaky=$(expected_for_label | awk -F'\t' '$2=="FLAKY"{print $1}' | sort)
fixed=$(comm -13 <(echo "$actual_bad") <(echo "$expected_bad") | grep -v '^$' | comm -23 - <(echo "$flaky"))
if [ -n "$fixed" ]; then
	echo "now passing (remove from expected_failures.txt):"; echo "$fixed" | sed 's/^/  /'
fi
if [ -n "$new" ]; then
	echo "NEW FAILURES:"; echo "$new" | sed 's/^/  /'
	exit 1
fi
echo "no new failures"
