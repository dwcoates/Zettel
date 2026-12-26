# Dependency bloat: how much reuse it costs, and what to do

An investigation by `reuse-dependency-bloat`, 2026-12-25. Nothing here is built.

## The answer

**The premise is mostly wrong.** Bloat was why whole gates reused nothing, and
`land-test-reuse` removes nearly all of that. After it, about 7% of the test CPU a
landing reruns is bloat. The rest reruns because a few very large tests really do
use the code that changed.

- One unit, the daemon's integration tests, is 47% of what is left. 89% of its
  test CPU is in tests that `test-tier-moves` has already ruled should leave.
- Removing protobuf altogether could save at most 5%.
- "Percent reused" is the wrong target. A batch reuses less than a single landing
  and still costs less for each landing in it. The figure to lower is CPU-seconds a
  landing.

## How it was measured

Every key now itemizes its inputs, and the gate of 2026-12-25 19:33 ran on
`land-test-reuse`'s keys. Its records give the input list of 1,543 units (17,730
distinct inputs). Those lists were read against git at 126 landings from 2026-12-23
to 25, and at the 86 gate runs whose commits the repository holds. A unit reruns
when a value in its list differs. Each unit is weighted by its CPU in one gate that
reused nothing (2,093 CPU-seconds, 2026-12-25 18:02).

Checks on the method:

- `test-reuse` got 883 to 709 CPU-seconds a landing from 286 other landings. This
  replay gives 850 to 708.
- For the three batches the replay of the old keys says everything must run, and the
  gate logs show nothing reused. In a few other gates more was reused than the replay
  says. The likely reason, not confirmed, is a pass from a gate whose log was
  overwritten.

Limits: three days of landings, many of them on the merge queue. Today's input
lists are applied to older trees. Tools and environment are taken as constant.

## 1. Where the misses came from

**The suspected cause is confirmed, and it was not the only one.** A test package
with 3 files of its own had 4,365 inputs under the old key: 3,946 protobuf symbols
and about 380 files, nearly all of the runner. The message a log names is only the
first changed input in alphabetical order, so it is not evidence of a cause.

25 near-complete gates reused under 2% of their units. What would have spared some
of them (computed):

| Cause | Gates |
| --- | --- |
| A file of the runner changed | 10 |
| A protobuf message the runner links changed | 8 |
| Both, so fixing one alone spares nothing | 3 |
| Either fix alone would have helped | 1 |
| Inputs the units share for other reasons | 2 |
| Neither: a tool, the environment or the key's format | 1 |

`scoreboard/reuse.md` counts more gates lost to a tool: the text of `timeout --version`
changed with the shell's language. That is fixed in `land-test-reuse`.

**The three batches would still have rerun most of the CPU.** They held 5, 4 and 4
merges.

| Run | Old key | With `land-test-reuse` | And with no protobuf at all |
| --- | --- | --- | --- |
| tests-4 | 100% | 76% | 71% |
| tests-6 | 100% | 73% | 68% |
| tests-5 | 100% | 80% | 72% |

In two of the three, runner files changed as well, so taking protobuf out of the
runner alone would have spared nothing.

## 2. What is left after land-test-reuse

708 CPU-seconds a landing (computed):

| Unit | CPU-s a landing | Reruns on |
| --- | --- | --- |
| `daemon/integration` | 335 | 70 of 126 landings |
| `e2e` | 87 | 77 of 126 |
| webapp, its rules and WebKit tests | 85 | |
| Daemon unit packages | 45 | |
| Repository scans | 37 | every landing, truly |
| shim | 32 | |
| ERT | 25 | |
| Everything else | 62 | |

By what changed: 109 the unit's own sources, 560 only something it depends on, 39
only a protobuf symbol.

The 32 integration tests listed to stay cost 56 of the 496 CPU-seconds its tests
use. Six of 59 e2e steps stay. With both moves done, a landing reruns **about 332**.
This is an estimate: it scales each suite by the share that stays. It leaves out the
new unit tests, and about 10 for builds and vet that do not shrink with the tests.

### The first two moves, measured

`boot-tests-to-units` and `feed-tests-to-units` landed on 2026-12-25, at 20:48 and
21:36. They took out 96 of the 281 top-level integration tests. In four earlier gates
those tests used 27% to 33% of the unit's test CPU, which is about 100 a landing.

The first gate without them (21:25) did not look cheaper: 683 CPU-seconds, against
541 to 694 in the five gates before it on the same keys. The laptop was on battery in
that gate and on mains power in the others. 53 other units that ran in both it and the
19:37 gate cost a median of 1.74 times as much in it. The integration tests that stayed
cost 1.57 to 1.84 times as much. So the tests that stay did not take up the CPU of
those that left, and the unit would have cost about 390 on mains power (computed). A
gate on mains power has yet to show it directly.

**CPU figures from gates on battery and on mains power must not be compared.** That
battery power is the cause is inferred from the timing, not proved.

The moves still to land are `deploy`, `merge`, `prompt` and `e2e-tests-to-units`.

## 3. The ceiling

| | Today | After the tier moves |
| --- | --- | --- |
| With `land-test-reuse` | 708 | 332 |
| Every bloat found removed | 662 | 286 |
| And dead code dropped from what is linked | about 653 | about 277 |

So exact dependencies save about 55 CPU-seconds a landing, at the grain of today's
units. Three measurements say that finer dependencies do not change this:

- **Go.** 9 of 41 relinked test binaries came out identical, worth about 7
  (`test-builds`, 2026-12-23).
- **TypeScript.** Every webapp test file was bundled with unused code dropped,
  before and after each of the 11 landings that changed `webapp/src`. Files to rerun
  fell from 1,675 to 1,127, but their CPU only from 1,201 to 1,011: 1.5 a landing.
  The costly files mount the whole app.
- **Integration tests.** What each one executes was recorded, by file, in November.
  Over 142 gates it would have skipped 14% of test runs, and almost none on a change
  to the daemon. The owner had it removed on 2026-11-25.

Not measured: what integration tests execute by function rather than by file. After
the tier moves it could save at most the 38 a landing they would still cost.

## 4. The options

CPU-seconds saved a landing, from 708 today. They overlap, so they do not add up.

| Option | Saves | Wrong skip | Verdict |
| --- | --- | --- | --- |
| Finish the integration and e2e tier moves | about 375 | No new risk. Coverage rests on the audit's unit tests | **First** |
| Gate landings in batches: 4 together, or 8 | 343, or 503 | None. One bad member fails the batch | **Keep** |
| Split the daemon by component | not replayed; bounded by integration and its packages | None, the compiler enforces it | Continue `daemon-decomposition` |
| Fix the small declarations in section 5 | about 12 | Impossible: the sandbox refuses an undeclared read | **Do** |
| Key protobuf on the names a unit uses | 9 safely (`test-reuse`), 30 at most | Unlikely, not impossible, past the first 9 | Later, if at all |
| Remove protobuf altogether | at most 39 | None | **No** |
| Take protobuf out of the runner | 0 | None | Already covered by `land-test-reuse` |
| Split protobuf packages by consumer, or one Go package a message group | 0 | None | No: keys already read symbols, not files |
| Key on the linked binary or bundle | about 9 | Impossible, if run-time reads stay keyed | Not worth it |
| Dependencies observed by file as a test runs | about 47 on integration today, 5 after the moves | Unlikely only | No: built and removed in November |

Notes:

- **Removing protobuf.** 39 supposes that nothing takes its place. Types written by
  hand would be inputs too, so the real saving is nearer 9. What is lost is one
  contract that Go, TypeScript, Swift and Emacs Lisp are generated from.
- **Keying on the binary.** Generated Go and TypeScript embed their whole `.proto`
  file's descriptor, so any edit to that file changes the binary. This key is worse
  than today's for protobuf and could only be added beside it. It also needs the
  link done first, which is much of the cost for small packages.
- **Other build systems.** Bazel and Buck key on declared inputs and stop early when
  an output comes out identical, which is the linked binary option. Go's own test
  cache keys on the binary and the files the test opened. This is general knowledge,
  not looked up. Neither helps a test that starts the whole daemon.

### Batches

Computed over the same landings:

| Landings a gate | CPU-s a landing today | After the tier moves | Share of the roster rerun |
| --- | --- | --- | --- |
| 1 | 708 | 332 | 34% |
| 4 | 365 | 199 | 70% |
| 8 | 205 | 122 | 78% |

These leave out the repeat when a batch fails.

## 5. Small bloat, for `test-reuse`

- `testrun/roster/roster.go` declares all of `proto/vocab/` for every webapp, WebKit
  and shim test file. An edit to `elisp-build.json`, which only Emacs reads, reran
  all of them. Declaring the vocabulary files each one names saves 8.4 a landing.
- The same suites declare five `bin/` scripts that prepare `node_modules` or set
  priority. Few of the tests name them: 3.5. Whether they act on a result needs a
  look first.
- `shellcheck` takes whole trees, so 82 Markdown files are inputs. They alone caused
  20 of its 36 reruns: 3.1.
- A Go unit is keyed on the test files of the packages it imports, 776 of them for
  `internal/merge`. They are never compiled into it, but this costs only 0.7.
- Not bloat, but found on the way. Since `land-test-reuse`, a run is planned on the
  seats open to tests (`PlanSlots`, 8) and not on all 11. Every one of 69 earlier gates
  cut the integration tests into 3 to 5 units; the 7 since cut them into 1 or 2. On
  mains power that goes with more CPU, 541 to 694 against 427 to 558 on 2026-12-25,
  and with one unit of 178 seconds. The change of plan is read from the code. That it
  causes the extra CPU is not proved.

## 6. Recommendation, in order

Each step lands alone.

1. Land `land-test-reuse`. Done on 2026-12-25 at 20:07.
2. Land the tier moves, integration first. No other single change saves as much. The
   first two landed on 2026-12-25.
3. Keep batching, and judge it by CPU a landing.
4. `test-reuse` takes the first and third items of section 5.
5. Go on with `daemon-decomposition`, which narrows what the tier moves leave.
6. Leave protobuf as it is.

## 7. What would prove this wrong

| Claim | Would be wrong if | Tested |
| --- | --- | --- |
| The runner caused the whole-roster reruns | A gate reran everything with no runner input changed | Yes: 3 of 25 did, listed in section 1 |
| Protobuf is at most 39 | Dropping every protobuf entry spared more | Yes, computed |
| Little bloat is left | Bundles with dead code dropped spared much more CPU | Yes for TypeScript: 16% |
| The tier moves save about 375 | Gate CPU of `daemon:integration` falls much less than its test count | Partly: it held for the first two moves, after correcting for battery power (section 2) |
| 708 holds in real gates | The mean of 20 single landings differs by over 15% | Not yet: at 20:28 on 2026-12-25 only its own batch's repair rounds had run on the new keys |
