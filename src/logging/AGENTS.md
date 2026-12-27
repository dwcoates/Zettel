# src/logging/

The parts of the Zettel logging contract that every runtime must answer
identically, owned once instead of copied per runtime.

The daemon, the store, the sidecar, the shim and the webapp write to separate
sinks, but their records are read together. Anything whose divergence would
make those records incomparable belongs here. Anything a single runtime is free
to decide for itself does not.

## Layout

- `go/` — module `zettel/logging`, imported by `src/daemon/`,
  `src/store/` and `src/sidecar/claude/` through a
  `replace` directive, exactly as `zettel/wire` is.
  - `go/clock` is every Go system's one view of time for code that waits.
    Production code calls no wait of `time` or `context` itself
    (`src/daemon/reposcans`' `TestOnlyTheClockWaitsOnTime`): it takes the clock it
    was handed, or `clock.System{}`. A wait that some other event may end is a
    `NewTimer` that is stopped, never an `After`. A test drives `clock.Source`
    with `clocktest.Fake`, and no other package writes a clock of its own, in
    tests or production (`src/daemon/reposcans`'
    `TestNoOtherPackageWritesItsOwnClock`).
  - `go/clock/census` writes down which waits ran out in a test run's
    processes; the test runner is its one reader.
  - `go/kernelevent/awaittest` is every Go system's one wait, in its tests, on
    what another process writes: it follows the files and never re-reads on a
    timer. A test waiting on a socket or a commit follows the log of the
    service that records it (`awaittest.Log`). No Go test polls or sleeps, but
    for the files `src/daemon/reposcans`' `TestNoTestPolls` lists with why.
- `ts/` — plain sources compiled by both `src/shim/claude/` and
  `src/webapp/` through a relative import. There is deliberately no package of its
  own: the two consumers already span `zettel/` in their build programs,
  and a third npm install surface would buy nothing.

Emacs is the sixth runtime and cannot import either. Its copy is the single
`zettel-workspace--log-timestamp-format` defconst in `core.el`.

## The cross-language seam

Three languages cannot compile one source, so `src/proto/vocab/log-timestamp.json`
is where the three are held to the same answer. `src/proto/vocab/log-level-window.json`
does the same for the log level window (`go/window.go`, `ts/level-window.ts`
and `zettel-workspace--log-level-window` in `core.el`): a level other than info holds
only inside an unexpired window of at most five minutes, so a leftover setting
never outlives it. Go asserts from `go/window_test.go`, TypeScript from
`src/shim/claude/test/log-level-window.test.ts`, and elisp from
`test-core.el`. Go asserts against it from
`go/timestamp_test.go`, TypeScript from
`src/shim/claude/test/log-timestamp.test.ts`, and elisp from
`test-log-timestamp.el`. This mirrors `src/proto/vocab/render-colors.json`, which
does the same job for the six-color contract.

`src/proto/vocab/profile-session.json` does the same for runtime profiling
(`go/profiling`, `ts/profile-session.ts` and `profiling.el`): one profiles
root, the `active` file naming the open session, the `armed/` marker of each
signaled runtime, SIGWINCH, and the 30-minute window after which a runtime
stops by itself. Go asserts from `go/profiling/profiling_test.go`,
TypeScript from `src/shim/claude/test/profile-session.test.ts`, and
elisp from `test-profiling.el`; `tools/diagnose/profile-zettel.sh` is the collector.

`src/proto/vocab/log-repeats.json` does the same for counting repeated records
(`go/repeats`, `../../docs/developer/logging-contract.md` "Repeated records"): the window, what
must match, a count record's fields, and cases a writer replays. Go asserts from
`go/repeats/repeats_test.go` and elisp from `src/emacs/lisp/test-log-repeats.el`; the
TypeScript writers do not fold yet and are held to it when they do. Only info
records fold. A Go writer hands its records to a
`repeats.Folder` and its file to `logging.BeforeRelease`, so a count is written
under the same lock its file rolls and closes under. It renders a record before
handing it over, so a template that cannot render fails its own call.

A roll of a log that fails leaves its writer in service (`go/roll.go`,
`../../docs/developer/logging-contract.md` "Persistence layout"), and the `RotatingFile` keeps a `RollReport` of it. The
owner takes the reports (`logging.TakeRollReports`) after every write, every
`WriteHeld` and every `Expire`, once it holds no lock its own records need, and
records each on that same goroutine. So an owner writes its file through ONE
function, which ends with that. `Close` answers a failure nobody took as part of
its error, and drops the report of a roll another process made. A test of an owner's records stands on `go/rolltest`.

Changing the representation means changing the fixture and all three corners
together. Changing one corner alone fails that corner's test rather than
producing a log nobody can interleave.

## Adding to this module

The bar is that at least two runtimes must answer the question and their
answers must be required to match. A helper only one runtime calls belongs in
that runtime. A convention every runtime happens to follow but whose divergence
is harmless belongs in `docs/developer/logging-contract.md` as prose, not here as code.

New Go packages here are registered as the `logging` component in
`tools/test/runner/roster`, `tools/lint/report-logging-density.sh` and
`tools/test/test-all.sh`, and as a service prerequisite in `tools/build/build-frontend.sh` and
`tools/diagnose/readiness-report.sh`.

Read the records produced through this shared contract with `../../bin/logs.sh`;
the full path, rotation, attribution, and level-switch table is in
`../../AGENTS.md`.

## Performance lessons (living document)

THIS SECTION IS A LIVING DOCUMENT. Whenever an important performance lesson
about the shared logging libraries is found -- at runtime or in its tests -- add or update an entry
here: what was slow or heavy, the evidence with numbers and the date, the fix
and its commit (or the open item). Test-performance lessons also go into the
`/zettel-tests` skill; runtime profiling and the perf-sensitive list live in
`/zettel-profile`.

- An info record that repeats one of the last minute is counted, not marshaled or written (`go/repeats`). The key it is found by is written by hand into one reused buffer, never a second `json.Marshal`. One timer for each file's table lets go of every record as its minute ends, so a quiet file holds none.
- Every record costs a marshal and a write; per-render or per-event repeats at debug dominate test volume (see the daemon's lesson on log-on-change). Prefer logging a decision when it changes over lowering its level.
