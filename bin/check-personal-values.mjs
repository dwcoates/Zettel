#!/usr/bin/env node
/**
 * check-personal-values.mjs -- fail when the Zettel module carries a
 * personal value: of whoever runs the check, or of anyone.
 *
 * WHY. Zettel is run by more than one person, so no file in it may name
 * the person who wrote it: not their home directory, not their account
 * emails, not their name. Per-user values are configuration (see the Setup
 * section of docs/USER-GUIDE.md), and recordings are scrubbed by the capture
 * tooling. This check is what keeps a value from creeping back in.
 *
 * WHAT IS LOOKED FOR. The values the capture scrub uses, with the same
 * matching (agent-shim/claude/shim/scripts/capture/anonymize.mjs's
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
 * .vite-cache, .typecheck-cache, .build (SwiftPM's build output, which
 * records absolute paths) and .git (a file in a linked worktree), a session's state under
 * .claude and the merge queue's list of failing tests (SKIPPED_PATHS), binary files, and a skill's
 * `lineage_root:` line (the GNS address a skill was first published under,
 * kept as published).
 *
 * Usage:
 *   bin/check-personal-values.mjs [ROOT]
 *
 *   ROOT  directory to scan (default: the Zettel module root)
 *
 * Exit status: 0 when nothing is found, 1 when a personal value is found
 * (each one is listed as file:line), 2 on a usage error.
 */
import { readFileSync, readdirSync, statSync } from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { scrubPersonal } from "../agent-shim/claude/shim/scripts/capture/anonymize.mjs";
import { envList, personalValuesFromHost } from "../agent-shim/claude/shim/scripts/capture/capture.mjs";

// Build output, never written by hand: vite's and vitest's caches
// (webapp/vite-cache.ts) and the incremental typecheck's state
// (testrun/internal/typecheck), which record the paths they were built at.
const SKIPPED_DIRS = new Set(["node_modules", "dist", "coverage", ".vite-cache", ".typecheck-cache", ".build"]);

// The made-up people, mail domains and Slack workspaces fixtures use. A new
// fixture uses one of these rather than adding to them.
const FIXTURE_USERS = new Set(
  "a abc acct ada ann annexample bo claude dev foo itest lima linuxbrew me op owner runner someone tester u user user2 username x you zettel zettel-home".split(" "),
);
const FIXTURE_MAIL = /(^|\.)(example(\.(com|org|net))?|test|invalid|localhost)$/;
const FIXTURE_SLACK = new Set(
  "acme acme.enterprise a.b api app b daemon enterprise example hooks other team w watcher x".split(" "),
);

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
// worktree (daemon/internal/merge/failingtests.go), naming that worktree's own
// paths, and excludes the file from commits. It stands through the next gate
// run, which would otherwise fail on it.
const SKIPPED_PATHS = new Set([
  path.join(".claude", "emacs"),
  path.join(".claude", "worktrees"),
  ".zettel-merge-failing-tests",
]);

/** Every file under root the check reads, as paths relative to root. */
function filesUnder(root, rel = "") {
  const out = [];
  for (const name of readdirSync(path.join(root, rel))) {
    const child = path.join(rel, name);
    // A linked worktree's .git is a file naming the main checkout, which git
    // never tracks.
    if (name === ".git" || SKIPPED_PATHS.has(child)) continue;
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

function main(argv, env) {
  if (argv.length > 1) {
    process.stderr.write(`[check-personal-values] at most one argument (ROOT) is accepted, got ${argv.length}\n`);
    return 2;
  }
  const root = path.resolve(argv[0] ?? path.join(path.dirname(fileURLToPath(import.meta.url)), ".."));
  const host = personalValuesFromHost(env);
  const personal = {
    home: host.home,
    emails: host.emails,
    accountIds: host.accountIds,
    names: envList(env.CAPTURE_PERSONAL_NAMES),
  };
  const found = [];
  const files = filesUnder(root);
  for (const rel of files) {
    if (scrubPersonal(rel, personal) !== rel) found.push(`${rel}: the path names a personal value`);
    const buf = readFileSync(path.join(root, rel));
    if (buf.includes(0)) continue;
    // One scrub of the whole file first: almost every file is clean, and a
    // scrub per line of a large recording costs several times one per file.
    const text = buf.toString("utf8");
    const own = scrubPersonal(text, personal) !== text;
    // A lockfile quotes other packages' own notices, with their authors' mail.
    const faultsOf = path.basename(rel) === "package-lock.json" ? () => [] : publicFaults;
    if (!own && faultsOf(text).length === 0) continue;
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
        "[check-personal-values] make the value configuration (docs/USER-GUIDE.md, Setup), or for a recording run " +
        "agent-shim/claude/shim/scripts/capture/scrub-recordings.mjs over it\n",
    );
    return 1;
  }
  process.stdout.write(`[check-personal-values] ${files.length} files clean under ${root}\n`);
  return 0;
}

process.exit(main(process.argv.slice(2), process.env));
