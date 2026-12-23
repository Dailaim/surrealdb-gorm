/**
 * Compares a conformance --report file with expected_results.tsv.
 *
 *   bun compare.ts <report.json> <expected_results.tsv> <server-label> [--update]
 *
 * expected_results.tsv has one line per scenario, transport and server:
 * `<scenario>\t<ws|http>\t<pass|fail|skip>\t<server-label>`; `#` starts a
 * comment. A regression is a run that fails where the file does not say
 * fail, or that does not pass where the file says pass; it exits 1. Runs that
 * improve (a fail or skip that now passes) are listed, and exit 0.
 * --update rewrites the label's lines from the report.
 */
import { readFileSync, writeFileSync } from "node:fs";

const [reportPath, expectedPath, label, flag] = process.argv.slice(2);
if (!reportPath || !expectedPath || !label) {
	console.error("usage: compare.ts <report.json> <expected_results.tsv> <label> [--update]");
	process.exit(2);
}

interface Result {
	scenario: string;
	transport: string;
	outcome: { status: string; reason?: string; message?: string };
}
const report = JSON.parse(readFileSync(reportPath, "utf8")) as { results: Result[] };
const got = new Map<string, Result>();
for (const r of report.results) got.set(`${r.scenario}\t${r.transport}`, r);

let lines: string[] = [];
try {
	lines = readFileSync(expectedPath, "utf8").split("\n");
} catch {}

if (flag === "--update") {
	const kept = lines.filter((l) => {
		const f = l.split("\t");
		return l.trim() !== "" && !(f.length >= 4 && f[3] === label);
	});
	const mine = [...got.values()]
		.map((r) => `${r.scenario}\t${r.transport}\t${r.outcome.status}\t${label}`)
		.sort();
	writeFileSync(expectedPath, `${[...kept, ...mine].join("\n")}\n`);
	console.log(`updated ${mine.length} lines for ${label} in ${expectedPath}`);
	process.exit(0);
}

const expected = new Map<string, string>();
for (const l of lines) {
	if (l.startsWith("#") || l.trim() === "") continue;
	const [scenario, transport, status, l4] = l.split("\t");
	if (l4 === label) expected.set(`${scenario}\t${transport}`, status as string);
}
if (expected.size === 0) {
	console.error(`no expectations for ${label} in ${expectedPath} (run with UPDATE=1 to record them)`);
	process.exit(2);
}

const regressions: string[] = [];
const improvements: string[] = [];
for (const [key, r] of got) {
	const want = expected.get(key);
	const status = r.outcome.status;
	const why = r.outcome.message ?? r.outcome.reason ?? "";
	const line = `${key.replace("\t", " (")}): expected ${want ?? "nothing recorded"}, got ${status}${why ? ` — ${why}` : ""}`;
	if (want === status) continue;
	if ((status === "fail" && want !== "fail") || (want === "pass" && status !== "pass")) regressions.push(line);
	else improvements.push(line);
}
const counts = { pass: 0, fail: 0, skip: 0 } as Record<string, number>;
for (const r of got.values()) counts[r.outcome.status] = (counts[r.outcome.status] ?? 0) + 1;
console.log(`${label}: ${counts.pass} pass, ${counts.fail} fail, ${counts.skip} skip`);
if (improvements.length) {
	console.log(`\nchanged for the better (update expected_results.tsv with UPDATE=1):`);
	for (const l of improvements) console.log(`  ${l}`);
}
if (regressions.length) {
	console.log(`\nREGRESSIONS:`);
	for (const l of regressions) console.log(`  ${l}`);
	process.exit(1);
}
