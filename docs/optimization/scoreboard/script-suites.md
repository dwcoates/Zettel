# 8. Script suites: results

## All suites together

Workspace `script-suites`.

**Goals.** Cut the CPU of the Elisp, TypeScript and shell suites per main gate by at
least 70% from the 2026-12-23 baseline, with every injected fault still caught. No test
waits for time. Teams and their evidence: `SCRIPT-SUITES.md`.

**Landed.** Every team's changes, the last of them on 2026-12-26; the sections below say
what each was.

**Measured.** CPU-s a gate, before to after:

| Suites | Before | After | Down | Goal |
| --- | --- | --- | --- | --- |
| Elisp: `ert`, `ert-rules`, `byte-compile`, `compiled-modules` | 93 | 20 | 79% | 85%, not reached |
| `webapp` | 63 | 41 | 36% | 60%, not reached |
| `webapp-rules` | 24 | 19 | | |
| `webapp-webkit` | 23 | 9 | | |
| `shim` | 80 | 18 | 78% | 75%, not reached by the units' means ("Shim suite") |
| Shell harnesses, `shellcheck`, `logging-density` | 104 | 35 | 66% | under 30, not reached |
| `launcher` and `proto` | 25 | 6 | | |
| **All of it** | 412 | 147 | 64% | 70%, not reached on this reading |

- Method, for every figure "a gate" on this page: the CPU seconds of the merge queue's
  gates (`zettel_test_unit_cpu_seconds`) divided by the full gate attempts. An attempt is
  a rules phase, or a gate from before the phases. Reruns of failed units are in the
  CPU, not in the count.
- Before: 2026-12-21 00:00 to 2026-12-24 00:00, 39 attempts. After: 2026-12-26 10:26 to
  16:51, 38 attempts.
- **Read it with care.** It is one afternoon against three days, and the count matters:
  by main phases alone (36 and 27) the area is 54% down, by merges (28 and 37) 74%.
- Part of the fall is `test-reuse`'s, because fewer files rerun. It is not separated here.
- To read again over some ordinary days, as `../README.md` plans.
- The rules phase's median wall: 24.7 s in the 12 hours to 10:00 on 2026-12-26, 9.3 s
  since. Other areas had a part in it.

## Elisp suites

Workspace `ert-suite`.

**Goals.** Cut the CPU of `ert`, `ert-rules` and `byte-compile` per main gate by at
least 85% from the 2026-12-23 baseline (3,025 CPU-s over 18 main gates), with every
injected fault still caught. No test waits for time.

**Landed.** Each process loads the module once; native trampolines are kept across
processes; the terminal tests wait for events. On 2026-12-26 at 10:01:
`compiled-modules` keeps what compiled clean, and compiles two modules at once.

**Measured.** In the gates, `compiled-modules` included: 93 to 20 CPU-s a gate, down
79%. The goal of 85% is not reached. `compiled-modules` ran 19 times at a mean of 4.7
CPU-s, from about 20. What the files of a full run cost, their loading and tests: 162 s
before, 79 s in the first run after, which also compiled 94 trampolines (2026-12-23).

## Shell harnesses

Workspace `shell-harnesses`.

**Goals.** Under 30 CPU-s of shell suites per main gate, from about 298 in the old
repository's last week (14,624 CPU-s over 49 main gates). No suite left that is never
reused. Every injected fault still caught.

**Landed.** The density report counts its lines in one process. The harnesses build
their fixtures once and start fewer processes; `protoc-gen-swift` is compiled once for
the host. With the last landing: the density cases are keyed on no system's sources, and
the node store's names cost no process. `shellcheck` has a verdict per script.

**Measured.** In the gates, `shellcheck` and `logging-density` included: 104 to 35 CPU-s
a gate, down 66%. The goal of under 30 is not reached. `launcher` and `proto`: 25 to 6.
`shellcheck` cost 59 CPU-s in the 6.4 hours after, from about 1,280 a day. By harness,
CPU-s a run, `SCRIPT-SUITES.md`'s medians of ten gates to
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

**Measured.** In the gates: `webapp` 63 to 41 CPU-s a gate, down 36%. The goal of 60% is
not reached. Changes to the interface landed in the hours after. `webapp-rules`: 24 to
19. `webapp-webkit`: 23 to 9. The logs of earlier gates split it into files rerun and
the cost of one (22 gates to 2026-12-23 20:00, then 8 of 2026-12-26, before this team's
last landing). webapp: 153 files a gate at 0.39 CPU-s, then 60 at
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
a run by the units' means, 105 by their highest; integration files 52 and 64. After, by
the units' means: unit files 34, integration files 34. The goal of 75% is not reached.
The whole suite went from 80 to 18 CPU-s a gate, down 78%, but that follows what lands.
Named runs on the finished changes: unit files 44, integration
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
