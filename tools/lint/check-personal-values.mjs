#!/usr/bin/env node
/**
 * check-personal-values.mjs -- fail when the Zettel module carries a
 * personal value: of whoever runs the check, or of anyone.
 *
 * WHY. Zettel is run by more than one person, so no file in it may name
 * the person who wrote it: not their home directory, not their account
 * emails, not their name. Per-user values are configuration (see the Setup
 * section of docs/user/USER-GUIDE.md), and recordings are scrubbed by the capture
 * tooling. This check is what keeps a value from creeping back in.
 *
 * WHAT IS LOOKED FOR. The values the capture scrub uses, with the same
 * matching (src/shim/claude/scripts/capture/anonymize.mjs's
 * scrubPersonal): the home directory and its vendor project slug, every
 * account email signed in under the usual account roots plus
 * $CAPTURE_PERSONAL_EMAILS, the account and organization UUIDs of those
 * accounts (as text, and base64-encoded at every byte alignment, as a thinking
 * signature carries its organization's), and every name in $CAPTURE_PERSONAL_NAMES. Names
 * are opt-in here, unlike the capture scrub: a login or a git user name can be
 * an ordinary word ("runner", "test") that a source tree rightly contains.
 *
 * WHAT IS LOOKED FOR ON EVERY MACHINE (publicFaults). A home directory, an
 * email address or a Slack workspace that is not one of the made-up ones the
 * tests use. Those are found by shape, so a value of someone who is not running
 * the check is caught too.
 *
 * WHAT IS SKIPPED. node_modules, dist, coverage,
 * .vite-cache, .typecheck-cache, .lint-cache, .build (SwiftPM's build output, which
 * records absolute paths) and .git (a file in a linked worktree), a session's state under
 * .claude and the merge queue's list of failing tests (SKIPPED_PATHS), binary files, and a skill's
 * `lineage_root:` line (the GNS address a skill was first published under,
 * kept as published).
 *
 * Usage:
 *   tools/lint/check-personal-values.mjs [--files-from LIST] [ROOT]
 *   tools/lint/check-personal-values.mjs --host-digest
 *
 *   ROOT  directory to scan (default: the Zettel module root)
 *   --files-from LIST  read exactly the files LIST names, one path relative to
 *         ROOT per line, instead of walking ROOT. The repository scan hands
 *         over the sources git holds (src/daemon/reposcans/checkoutscans); what is
 *         skipped below is skipped there too, and a LIST naming nothing is a
 *         usage error, so an empty listing never reads as a clean tree.
 *   --host-digest  print the SHA-256 of this machine's own values, the ones
 *         every file is read against, and scan nothing. testrun keys the
 *         repository scan on it (tools/test/runner/roster, HostFacts), so a tree that
 *         passed is read again once another account is signed in.
 *
 * Exit status: 0 when nothing is found, 1 when a personal value is found
 * (each one is listed as file:line), 2 on a usage error.
 */
import { createHash } from "node:crypto";
import { readFileSync, readdirSync, statSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { base64Runs, pathSlug, scrubPersonal } from "../../src/shim/claude/scripts/capture/anonymize.mjs";
import { envList, personalValuesFromHost } from "../../src/shim/claude/scripts/capture/capture.mjs";

// Build output, never written by hand: vite's and vitest's caches
// (src/webapp/vite-cache.ts) and the incremental typecheck's and lint's state
// (tools/test/runner/internal/typecheck), which record the paths they were built at.
const SKIPPED_DIRS = new Set(["node_modules", "dist", "coverage", ".vite-cache", ".typecheck-cache", ".lint-cache", ".build"]);

// The made-up people, mail domains and Slack workspaces fixtures use. A new
// fixture uses one of these rather than adding to them.
const FIXTURE_USERS = new Set(
  "a abc acct ada ann annexample bo claude dev foo itest lima linuxbrew me op owner runner someone tester u user user2 username x you zettel zettel-home".split(" "),
);
const FIXTURE_MAIL = /(^|\.)(example(\.(com|org|net))?|test|invalid|localhost)$/;
const FIXTURE_SLACK = new Set(
  "acme acme.enterprise a.b api app b daemon enterprise example hooks other team w watcher x".split(" "),
);

/** The lines of TEXT holding LITERAL, each once. */
function* linesHolding(text, literal) {
  for (let at = text.indexOf(literal); at !== -1; ) {
    const end = text.indexOf("\n", at);
    yield text.slice(text.lastIndexOf("\n", at) + 1, end === -1 ? text.length : end);
    if (end === -1) return;
    at = text.indexOf(literal, end);
  }
}

/**
 * Whether TEXT names a person or a Slack workspace that no fixture made up.
 * Each shape publicFaults looks for holds one of these literals and lies on
 * one line, so only the lines holding one are matched: finding a literal costs
 * a fraction of running the shapes over a file that has none (measured
 * 2026-12-23: the whole tree took 8.5 s of CPU, nearly all of it in them).
 */
function hasPublicFault(text) {
  for (const literal of ["/Users/", "/home/", "@"]) {
    for (const line of linesHolding(text, literal)) if (publicFaults(line).length > 0) return true;
  }
  // A host name is matched in any case.
  return /\.slack\.com/i.test(text) && publicFaults(text).length > 0;
}

/**
 * Whether TEXT can hold one of PERSONAL's values. Every value scrubPersonal
 * replaces is a literal, matched as written or in any case, so a text holding
 * none of them in any case is one it leaves alone. A value that is not ASCII
 * has case rules of its own, and is left to scrubPersonal.
 */
function literalFilter(personal) {
  const values = [
    personal.home, pathSlug(personal.home), ...personal.emails, ...personal.names,
    ...personal.accountIds.flatMap((id) => [id, ...base64Runs(id.toLowerCase())]),
  ].filter((value) => value !== "").map((value) => value.toLowerCase());
  // eslint-disable-next-line no-control-regex
  if (values.some((value) => !/^[\x00-\x7f]*$/.test(value))) return () => true;
  return (text) => {
    const lower = text.toLowerCase();
    return values.some((value) => lower.includes(value));
  };
}

/** What of LINE names a person or a Slack workspace that no fixture made up. */
function publicFaults(line) {
  const faults = [];
  for (const [path, name] of line.matchAll(/(?<![A-Za-z0-9_.~-])\/(?:Users|home)\/([A-Za-z][A-Za-z0-9._-]*)/g)) {
    if (!FIXTURE_USERS.has(name.toLowerCase().replace(/\.$/, ""))) faults.push(path);
  }
  for (const [mail, domain] of line.matchAll(/[A-Za-z0-9][A-Za-z0-9._%+-]*@((?:[a-z0-9-]+\.)+[a-z]{2,})(?![A-Za-z0-9-])/gi)) {
    // git@HOST is how every ssh remote is written, and noreply@ is a program's.
    if (/^(git|noreply)@/.test(mail) || FIXTURE_MAIL.test(domain.toLowerCase())) continue;
    // PACKAGE@FILE names a source file, not a mailbox.
    if (/\.(go|md)$/.test(domain)) continue;
    faults.push(mail);
  }
  for (const [host, team] of line.matchAll(/\b([a-z0-9-]+(?:\.[a-z0-9-]+)*)\.slack\.com\b/gi)) {
    if (!FIXTURE_SLACK.has(team.toLowerCase())) faults.push(host);
  }
  return faults;
}

// What a session keeps in a checkout of its own: its log links, which name the
// machine's directories (.claude/emacs), and other checkouts whole
// (.claude/worktrees). Git ignores or never lists either. The merge queue
// writes the failing tests of its last gate run at the root of the merging
// worktree (src/daemon/internal/merge/failingtests.go), naming that worktree's own
// paths, and excludes the file from commits. It stands through the next gate
// run, which would otherwise fail on it.
const SKIPPED_PATHS = new Set([
  path.join(".claude", "emacs"),
  path.join(".claude", "worktrees"),
  ".zettel-merge-failing-tests",
]);

/** Whether the check never reads the root-relative path REL, by its place alone. */
function skipped(rel) {
  const parts = rel.split(path.sep);
  // A linked worktree's .git is a file naming the main checkout, which git
  // never tracks.
  if (parts.includes(".git") || parts.slice(0, -1).some((dir) => SKIPPED_DIRS.has(dir))) return true;
  return parts.some((_, i) => SKIPPED_PATHS.has(parts.slice(0, i + 1).join(path.sep)));
}

/** The files LIST names that the check reads, as paths relative to root. */
function filesListed(root, list) {
  return readFileSync(list, "utf8").split("\n").filter((rel) =>
    rel !== "" && !skipped(rel) && statSync(path.join(root, rel)).isFile());
}

/** Every file under root the check reads, as paths relative to root. */
function filesUnder(root, rel = "") {
  const out = [];
  for (const name of readdirSync(path.join(root, rel))) {
    const child = path.join(rel, name);
    if (skipped(child)) continue;
    const info = statSync(path.join(root, child));
    if (info.isDirectory()) {
      if (SKIPPED_DIRS.has(name)) continue;
      out.push(...filesUnder(root, child));
    } else if (info.isFile()) {
      out.push(child);
    }
  }
  return out;
}

/** The values of this machine's user that a file may not carry. */
function hostValues(env) {
  // Names are opt-in (above), so the git user name is never asked for.
  const host = personalValuesFromHost(env, { gitUserName: () => "" });
  return { home: host.home, emails: host.emails, accountIds: host.accountIds, names: envList(env.CAPTURE_PERSONAL_NAMES) };
}

/** ARGV as { hostDigest, list, root }, or the string saying what is wrong with it. */
function parse(argv) {
  const rest = [...argv];
  if (rest[0] === "--host-digest") return rest.length === 1 ? { hostDigest: true } : "--host-digest takes no other argument";
  let list;
  if (rest[0] === "--files-from") {
    if (rest.length < 2) return "--files-from names no list";
    list = rest[1];
    rest.splice(0, 2);
  }
  if (rest[0]?.startsWith("--")) return `unknown option ${rest[0]}`;
  if (rest.length > 1) return `at most one argument (ROOT) is accepted, got ${rest.length}`;
  return { list, root: path.resolve(rest[0] ?? path.join(path.dirname(fileURLToPath(import.meta.url)), "../..")) };
}

function main(argv, env) {
  const args = parse(argv);
  if (typeof args === "string") {
    process.stderr.write(`[check-personal-values] ${args}\n`);
    return 2;
  }
  const personal = hostValues(env);
  if (args.hostDigest) {
    const sorted = { home: personal.home, emails: personal.emails.toSorted(), accountIds: personal.accountIds.toSorted(), names: personal.names.toSorted() };
    process.stdout.write(`${createHash("sha256").update(JSON.stringify(sorted)).digest("hex")}\n`);
    return 0;
  }
  const { list, root } = args;
  const mayHoldOwn = literalFilter(personal);
  const found = [];
  const files = list === undefined ? filesUnder(root) : filesListed(root, list);
  if (list !== undefined && files.length === 0) {
    process.stderr.write(`[check-personal-values] ${list} names no file to read under ${root}\n`);
    return 2;
  }
  for (const rel of files) {
    if (scrubPersonal(rel, personal) !== rel) found.push(`${rel}: the path names a personal value`);
    const buf = readFileSync(path.join(root, rel));
    if (buf.includes(0)) continue;
    // One scrub of the whole file first: almost every file is clean, and a
    // scrub per line of a large recording costs several times one per file.
    const text = buf.toString("utf8");
    const own = mayHoldOwn(text) && scrubPersonal(text, personal) !== text;
    // A lockfile quotes other packages' own notices, with their authors' mail.
    const isLockfile = path.basename(rel) === "package-lock.json";
    const faultsOf = isLockfile ? () => [] : publicFaults;
    if (!own && (isLockfile || !hasPublicFault(text))) continue;
    text.split("\n").forEach((line, i) => {
      if (line.startsWith("lineage_root:")) return;
      if (own && scrubPersonal(line, personal) !== line) found.push(`${rel}:${i + 1}`);
      for (const fault of faultsOf(line)) found.push(`${rel}:${i + 1}: ${fault} is no fixture's`);
    });
  }
  if (found.length > 0) {
    process.stderr.write(
      `[check-personal-values] ${found.length} personal value(s) under ${root}:\n` +
        found.map((f) => `  ${f}\n`).join("") +
        "[check-personal-values] make the value configuration (docs/user/USER-GUIDE.md, Setup), or for a recording run " +
        "src/shim/claude/scripts/capture/scrub-recordings.mjs over it\n",
    );
    return 1;
  }
  process.stdout.write(`[check-personal-values] ${files.length} files clean under ${root}\n`);
  return 0;
}

process.exit(main(process.argv.slice(2), process.env));
