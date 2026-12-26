# 7. Reuse precision: results

## Units and test files

Workspace `test-reuse`.

**Goals.** A landing reruns only the units and test files it can affect. The figures are
under "Reuse precision" below.

**Landed.** The shim's root read (2026-12-23). The webapp's and the shim's test files
are keyed on what they read, and no longer on their whole package (2026-12-26)

**Measured.** 19 shim units, about 75 CPU-s in all, reran on 284 of 286 landings. The
785 webapp, WebKit and shim test files: 23.0% of them rerun by an average landing to
11.7%.

## Suites that walked the repository

Workspace `reuse-harnesses`.

**Goals.** No suite reruns in every gate because it walks the checkout.

**Landed.** `background-harness`, `home-lib-harness`, `requirements-harness`,
`personal-values-harness` and `proto` reuse their passes, each keyed on what it reads.
Their walks are `repo-scans`' `checkoutscans`, which any change reruns.

**Measured.** CPU-seconds a run, main gates of 2026-12-23 22:30 to 2026-12-24 00:15
against confined runs in the same hours, load 30 to 40: `requirements-harness` 55.1 to
50.5, with 0.5 more for the new `requirements-manifests-harness`.
`personal-values-harness` 10.5 to 3.9. `background-harness` 6.2 to 0.5.
`home-lib-harness` 4.7 to 0.7. `proto` unchanged: 10.6, or 48 where Swift's generator is
built first. `checkoutscans` adds 8.2 to every gate. Of the last 100 landings, these
would rerun: `background-harness` 17, `home-lib-harness` 19, `requirements-harness` 17,
`requirements-manifests-harness` 29, `personal-values-harness` 20, `proto` 15. A change
to the runner itself reruns every suite and is not in those counts.

## Repository scans

Workspace `reuse-repo-scans`.

**Goals.** A landing reruns only the repository scans it can affect.

**Landed.** The scans grouped into packages by what they read; each file read and parsed
once a process.

**Measured.** The scans that shared one package: 15.7 CPU-s at each of the last 100
landings, to 5.3 when all rerun and about 3.5 averaged over the same landings.
`daemonrules`: 19.9 CPU-s a run to 11.7, rerun at 51 of the 100 before and after.
Longest unit's wall 10.9 s to 3.8 s. Before: gate averages over 3 days. After: one run
on 2026-12-23 at a load average of 23 to 34, not yet read from the metrics store.

## Reuse precision

The measure is the CPU a landing's gate must spend because the landing touched
an input. It is computed, not sampled: today's keys for every unit, replayed over
the 286 landings from 2026-12-09 to 2026-12-23, each unit weighted by its average
CPU in the gates. It leaves out builds and the suites that are never reused, and
counts one gate per landing.

| CPU-seconds a landing must rerun | Mean | p50 | p90 |
| --- | --- | --- | --- |
| Before | 883 | 876 | 2,120 |
| With the shim's root read and the runner's own code out of the keys | 724 | 761 | 1,452 |
| With each ERT file on the data and the fake daemon it uses itself | 709 | 761 | 1,390 |
| Goal | 300 | 100 | 900 |

A whole roster costs about 2,120. The goal beyond it depends on the daemon being
split, since the integration units alone are 227 of the mean.

Where the 883 goes, and what is being done, largest first:

| Cause | CPU-s a landing | Work |
| --- | --- | --- |
| The daemon's integration units depend on the whole daemon | 227 | `test-tier-moves` moved most of the tests out; a further split is dropped (below) |
| The e2e suite is one unit | 145 | `test-tier-moves` keeps 6 of its 59 steps, so a split is no longer worth it (below) |
| Any edit to the runner reruns every suite | 100 | Done: a unit is keyed on its command and the 8 to 14 runner files that act on it |
| Five harnesses are never reused (not in the 883) | 82 | Done (`reuse-harnesses`) |
| The shim's checks and integration files read the whole repository | 75 | Done |
| Every ERT file was keyed on the fake daemon, the skills and Doom's files | 15 | Done: 8 of 115 files start the daemon |
| Repository scans read everything on every landing | 35 | Done (`reuse-repo-scans`): grouped by what they read |
| Each of 44 WebKit files was keyed on the whole webapp | 8 of 23 | Done: a file is keyed on the page it bundles |
| 48 harnesses were each keyed on every script of `bin/` | see below | Done: a harness is keyed on the scripts its scripts name |
| Every webapp and shim test file was keyed on the whole vocabulary, and every WebKit one too on the scripts that prepare `node_modules` | 11.9 | Done: each file's import graph holds the vocabulary it reads, and no unit runs those scripts |
| shellcheck was keyed on 82 documents | 3.1 | Done: they are left unread, and refused |
| Other suites were keyed on the documents in the directories they declare | 15.6 | Done: a document is keyed by its name alone, but for a test that reads it (below) |

The rows above on the WebKit files, and on the webapp's and the shim's test files,
were counted as done and were not. From 2026-12-14 to 2026-12-26 every test file of
`webapp`, `webapp-webkit` and `shim` was keyed on its whole package, so an edit
anywhere in `webapp/` or `agent-shim/claude/shim/`, to a document or to another test
included, reran the whole suite. Each vitest config imports its package's
`protobuf-runtime-aliases.ts`, which named the package's directory to join a path
onto it, and the runner takes a directory a file names by `new URL(...)` for one the
file walks. What was cut from the keys in those twelve days was cut from the
declarations alone. Now the config names no directory, and a config, a setup file or
an integration build that names one is refused as the run is planned. The shim's
declarations for every file, the metaprompts, the shared `testdata/` and the sources
of its helpers, moved to the files that read them.

| Suite (test files) | Repository files in a key, median | Files an average landing reruns | Landings that rerun every file |
| --- | --- | --- | --- |
| `webapp` (486) | 1,369 to 66 | 22.6% to 12.7% | 55 to 17 |
| `webapp-webkit` (53) | 1,358 to 47 | 21.7% to 10.4% | 55 to 10 |
| `shim` (246) | 1,813 to 120 | 24.3% to 10.2% | 65 to 12 |

Computed 2026-12-26, no gate measured yet: the keys of the tree before and after the
change, replayed over the 268 landings on master from 2026-12-24, 114 of which touch
an input of the three suites. A key's files leave out the names it only looks up. A
landing that reruns every file now changed the runner, a package's lockfile or
config, or a module or message every file of the suite reads. Every file of the three
suites passed run alone, confined to what its own key holds.

Editing documentation no longer reruns tests, except the few that check the document
itself (2026-12-26). A document in a directory a suite declares is keyed by its name,
and the test that opens one it did not name is refused. What an average landing
reruns for its documents alone, that is, units none of whose other inputs it touched:

| | Before | After |
| --- | --- | --- |
| Units | 3.8 | 2.1 |
| CPU-seconds, about | 23 | 7 |
| Units whose key holds a document's contents, of 1,895 | 458 | 169 |

Computed from the keys every unit passed on before and after the change, replayed
over the 306 landings on master from 2026-12-24, 285 of which touch a document. Each
unit counts its average CPU in the gates of the last three days, and a file of a
batch an equal share of its suite. No gate is measured yet. The files that hold every
elisp rule went from 411 reruns to 8, for the skills' text they were keyed on. What
is left is two metaprompt landings, which every elisp file and the shim's integration
files read, the briefs in `prompts/`, and the repository scans that read every file.

Edits to comments alone are 8% of the Go files landings change. Ignoring them
would save about 3 CPU-s a landing, so it is not worth doing yet.

A second key on a daemon test package's linked binary, which drops code the tests
cannot reach, would save about 7 CPU-s a landing, so it is not worth doing yet
either. Reruns caused only by a dependency cost 31 CPU-s a landing, and 9 of 41
relinked test binaries came out identical (`test-builds`, four merges, 2026-12-23).

A Go test that only mentions one of Zettel's calls or messages no longer reruns when it
changes (2026-12-26). The product and its main service share a name, so any Go text
saying "Zettel" was keyed on the messages of all 202 calls. In Go a service's name now
counts only where it is written as the service's (in a URL, or as a whole quoted
string), and a name in a comment counts for nothing. Of 327 daemon units, 75 held the
service, and 24 do now. The other suites are as they were: `repo-scans` 4 units,
`sidecar` 3, `protohelpers`, `fakedaemon` and `e2e-kit` 1 each, every other Go suite
none. 109 daemon units and 5 of the sidecar's hold fewer messages.

| CPU-seconds of Go units an average landing reruns | Mean | Median |
| --- | --- | --- |
| Before | 115.6 | 105.3 |
| With the service's name counted only as a name | 114.6 | 105.3 |
| With names in comments out too | 114.1 | 105.3 |
| With comments out, and the service's bare name still counted in any string | 115.5 | 105.3 |

The saving is small, and the median landing gains nothing: 66 of the 309 landings
changed generated code at all, and most units they rerun, they rerun for their own
sources. The last row is the simpler rule, which was dropped: strings such as "Zettel's
log files" kept 72 daemon units on the service. Computed from the runner's own keys of
the tree before and after, replayed over the 309 landings on master from 2026-12-24.
Each unit counts its average CPU in the gates of the last eight hours, or of three days
where it had none. No gate is measured yet.

Closing a service over only the methods a unit names, instead of all of them, was
computed on 2026-12-24 to save about 2.5 more, and is not done: a procedure's name is a
string, by which a library could find the whole service.

Swift's names (`Zettel_V1_DesktopBanner`) matched nothing until 2026-12-24, so the
launcher was keyed on its symbols only through its documents. Its four generated Swift
files are now keyed by their bytes.

Splitting the e2e suite is not worth doing (2026-12-24). 192 of 286 landings rerun
it whole, 40 of them only for a change to `webapp/`, and only one scenario mounts
the webapp. Its own unit would have saved about 30 CPU-s a landing. The tier moves
leave six steps, of which one mounts the page, so the saving falls below 3.

Splitting the daemon's integration unit further was planned and is dropped
(2026-12-26). Once the tier moves landed, its tests cost about 56 CPU-seconds a gate
in one or two units. Each is keyed on the whole daemon it runs, so a split would save
nothing.

Harnesses keyed on the scripts they reach: the 48 of them would have rerun 291
times over the last 100 landings, from 681, and hold 678 scripts between them, from
2,866 (computed 2026-12-24, no gate measured yet).

Three ways a stale pass could have landed were found and closed on `test-reuse` on
2026-12-24. A `.proto` edited without regenerating, or generated code written while
the run went on, moved no key, because keys were taken from the `.proto` files: they
now come from the generated code each unit compiles. A vitest file in a batch could
read a file only its batch-mate declared: each file's reads are now recorded and
held to its own declaration. And six repository-wide script rules read files their
harness did not declare: they are now a repository scan.

An independent review of `test-reuse` on 2026-12-24 found more, closed on the same
branch. A message's key did not hold its file's syntax or options, its file's
extensions, the parameters the Go generator ran with, or the generated client of a
service. Code that walks from one message to its whole file was keyed on the
messages it names alone. And the record of a batch's reads could have come out empty
without failing the batch. What these add in reruns has not been
computed.

A confined test could still ask whether an undeclared file exists, which opens
nothing: its pass was reused after that file was deleted or added. Since
2026-12-25 the sandbox refuses the question too, everywhere but at the paths a
tool is known to look for and pass over. This saves no CPU. What it found on its
first runs: npm, knip, Vite, tsc and Swift's linker each look for files no suite
declared, and such a file, added later, could have changed an outcome under an
unchanged key. It found two more undeclared lookups at its first merge gate
(2026-12-26): the overlay-only package `daemon/seamprobe`, and the e2e webapp
layer's write probe.

What dependency bloat costs, and why most of it is not worth removing, is in
`DEPENDENCY-BLOAT.md`. The figures for the vocabulary, the scripts and the
documents above are its computation, over 126 landings of 2026-12-23 to 25.

The check on each vitest file's own reads paid for itself on its first whole run
(2026-12-24). In the shim suite seven files read sources that only another file of
their batch declared, so a change to those would have reused their pass. Each now
declares what it reads. The three webapp suites had none.

No file of the `ert` or `shim` suite needs what it does not declare (2026-12-26).
Every file of the `ert` suite (113 units) and every shim unit, unit and integration
(248), ran once confined alone, by temporarily setting both suites' batch size to one.
All passed, so none has a result that rests on an undeclared read, child processes
included. The eight files of `ert-rules` were not part of it. It cost
347 CPU-seconds. For the shim it proved less than it said, since each file could then
read its whole package. It was repeated the same day once the keys were cut, with
the webapp's and the WebKit suite's files too (487 and 53): all passed but
`test/vite-config.test.ts`, which builds the webapp and now declares the pictures the
build reads. To repeat it: set `Batch: &Batching{Max: 1, Min: 1}` on the suite,
add a comment line to `testrun/vitest/file-reads.mjs` or `testrun/ert/driver.el` so
no pass is reused, run the suite, and restore both.

ERT files that declare data of their own now run alone, because an ERT batch has no
check on each file's own reads. There are seven. Each costs at most one more Emacs
start, about 0.3 s, and only when that file reruns.

Vetting `e2e` twice, untagged and with `perf,realtest` together, instead of three
times would save about 100 CPU-s a day (`test-builds`, 2026-12-24). It is not done:
a realtest file that uses a name only a perf file defines would then pass the gate.

Whole gates reran for the language setting of whatever started them (2026-12-24).
Every key holds the text `timeout --version` prints, which spells its author with or
without an accent by the locale. Four gates between 2026-12-23 14:18 and 2026-12-24
00:40 reran 401, 438, 278 and 350 units for that letter alone, and it was part of
the cause in four more. The fix landed on 2026-12-25.
Since then a merge gate and a run an agent starts key a unit the same: every
one of the 36 tools and variables had one value over 3,298 stored passes and
outcomes of 2026-12-25, both kinds of run among them.
Of the gates that reran the whole roster in those hours, the other causes were
edits to the runner (`land-reuse-runner-key`) and to the wire contract.

The gate's table of what each path selects misses files the suites declare they
read. A merge changing one lands without the suite that reads it. What the owner's
ruling already covers is fixed (thirteen harnesses of `bin/` scripts that no change
to `bin/` ran); the rest is a question in `OWNER-TODO.md`.

Planning a whole run lists its Go modules' packages by one `go list`, instead of
one for each module and each shared program (`one-go-listing`). Measured
warm at a load average of 28 on 2026-12-24: 14.6 to 2.7 CPU-s a plan. The listings
under build tags cost 3.9 either way. No key moves: on 2026-12-25 the one listing
and the separate ones agreed on all 28,075 package records compared. Not yet read
from a gate.

Keying each ERT file on the Lisp modules it uses would save 1.7 CPU-s of 82.7,
because 80 of the 92 modules in `lisp/` depend on each other in one circle.

The three changes of 2026-12-23: before the runner set its own `PATH`, whole gates
of 2026-12-21 and 22 reran because of it (467 of 467 daemon units in one). No gate
since has missed on `PATH`. The other two, on the integration units' and the e2e
suite's inputs, cannot be told apart in so few gates.
