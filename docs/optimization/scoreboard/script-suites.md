# 8. Script suites: results

## All suites together

Workspace `script-suites`.

**Goals.** Cut the CPU of the Elisp, TypeScript and shell suites per main gate by at
least 70% from the 2026-12-23 baseline, with every injected fault still caught. No test
waits for time. Teams and their evidence: `SCRIPT-SUITES.md`.

**Landed.** Every team's changes, the last of them on 2026-12-26; the sections below say
what each was.

**Measured.** Not measured for the area as a whole: no reading of full days of gates
after the last landing exists yet. The figures of each suite are below.

## Elisp suites

Workspace `ert-suite`.

**Goals.** Cut the CPU of `ert`, `ert-rules` and `byte-compile` per main gate by at
least 85% from the 2026-12-23 baseline (3,025 CPU-s over 18 main gates), with every
injected fault still caught. No test waits for time.

**Landed.** Each process loads the module once; native trampolines are kept across
processes; the terminal tests wait for events. On 2026-12-26 at 10:01:
`compiled-modules` keeps what compiled clean, and compiles two modules at once.

**Measured.** What the files of a full run cost, their loading and tests: 162 s before,
79 s in the first run after, which also compiled 94 trampolines (2026-12-23). To be
confirmed over the next gates.

## Shell harnesses

Workspace `shell-harnesses`.

**Goals.** Under 30 CPU-s of shell suites per main gate, from about 298 in the old
repository's last week (14,624 CPU-s over 49 main gates). No suite left that is never
reused. Every injected fault still caught.

**Landed.** The density report counts its lines in one process. The harnesses build
their fixtures once and start fewer processes; `protoc-gen-swift` is compiled once for
the host. With the last landing: the density cases are keyed on no system's sources, and
the node store's names cost no process. `shellcheck` has a verdict per script.

**Measured.** From real gates, CPU-s a run, `SCRIPT-SUITES.md`'s medians of ten gates to
2026-12-24 and then the first gate after the landing of 03:51 on 2026-12-26:
build-frontend 82.2 to 48.8, requirements 55.0 to 40.3, readiness 31.4 to 12.7, realtest
20.4 to 10.4, install 16.9 to 11.2; deploy-stamp, which gained cases, 11.4 to 14.3. The
report over the whole tree: 16.4 CPU-s before, 1.2 after, same output (2026-12-23, two
runs of each in turn, on a loaded machine). The six harnesses that mostly waited hold a
seat for 25.4 s in all, from 47.2 (one run after, on a loaded machine; to be confirmed
on later gates). `proto` in a worktree that never built: 49.1 CPU-s where the host has
no compiled `protoc-gen-swift`, 9.7 where it has one (2026-12-24, one run each).
`shellcheck`: 22 CPU-s whenever a script changed, before; 24 to 28 over all 141 scripts
after (2026-12-26, four runs), and a median of 3.4 for a landing that touches one (a
week's commits replayed)

## Webapp suite

Workspace `webapp-suite`.

**Goals.** Cut the webapp unit and integration suite's CPU per merge gate by at least
60% from 1,843 CPU-s over the three days to 2026-12-23, with every injected fault still
caught and no flush that waits on a timer.

**Landed.** Vitest started without npx, integration cases on shared pages, a page settle
that no longer serializes the page, the stylesheet and the generated modules read once a
process, generated names counted only where their file is read, and lint tests over a
library of a few lines. With the last landing: vitest is handed its files, so a file
added or removed reruns only what imports it; a generated file is linted again by the
declarations used, not by its text; an import by a computed path is refused.

**Measured.** From real gates, CPU-s a gate run, the 46 runs of the three days to
2026-12-23 against the 7 of 2026-12-26 from 05:00 to 06:05, before this team's last
landing: webapp 40.1 to 22.7, webapp-rules 15.1 to 22.1, webapp-webkit 15.6 to 3.6.
Seven runs are few, and none was a landing of webapp features: read a day of gates
before crediting it. The gate logs split it into files rerun and the cost of one (22
gates to 2026-12-23 20:00, then 8). webapp: 153 files a gate at 0.39 CPU-s, then 60 at
0.29. webapp-webkit: 18 at 1.37, then 6 at 0.51. webapp-rules' files: 77 at 0.31, then
97 at 0.07, and the lint 11.4 a gate, which this team's last landing cuts. Fewer files
rerun is `test-reuse`'s part (a file is keyed on its own graph, page and vocabulary),
with the generated names from here; the cost of a webapp file is this team's; that of a
WebKit or rule file is `webapp-webkit-rules`'s.

## Shim suite

Workspace `shim-suite`.

**Goals.** Cut the CPU of a full run of the shim's tests by at least 75%: the unit files
from 105 to at most 26 CPU-s, the integration files from 64 to at most 16, against the
highest gate reading of each unit. No case waits for time to pass, and every injected
fault is still caught.

**Landed.** The unit files of a worker share one process and one module graph. An
integration case's shim runs inside the test process, and setup a unit file repeated per
case is done once.

**Measured.** Before, 2026-12-20 to 2026-12-23, the gates' records: unit files 74 CPU-s
a run by the units' means, 105 by their highest; integration files 52 and 64. After: not
read from the gates yet. Named runs on the finished changes: unit files 44, integration
files 25.8.

## Webkit, rules and knip

Workspace `webapp-webkit`.

**Goals.** Cut webapp-webkit, webapp-rules and the two knip units from about 125 CPU-s
in a gate that selects them all to 25 or less. Every lint rule stays enforced on every
file, type-aware rules included.

**Landed.** On 2026-12-25: items 1 to 7 and 9 of the ranked list (`SCRIPT-SUITES.md`,
section 5). The lint reads only what a change can reach, one WebKit serves each process,
pages are bundled once by esbuild, a WebKit file is keyed on its own imports, the rules
run as one batch, and knip is version 6.

**Measured.** In the gates: "Webapp suite" above. In single runs, 2026-12-23 and
2026-12-24, on a loaded machine: the 45 WebKit files 25.1 CPU-s, from about 60 in the
gates; the rule files 13.9, from about 24, the lint aside; the lint 39.7 for every file,
4.7 with nothing changed; knip 1.8 for the webapp and 1.5 for the shim, from 5.0 and 3.6
in the gates.
