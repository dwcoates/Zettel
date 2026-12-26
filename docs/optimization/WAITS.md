# Area 4, Waits: the design and the plan

Lead: `test-waits`. The rule this area delivers: a passing test never waits for
time. Every wait ends on the event it needs, or on a clock the test controls.
Earlier work: `docs/investigations/2026-11-09-signal-not-poll-plan.md` removed the
sleeps and most polls. What is left is production timers a test sits through,
failure bounds reached on purpose, and polls in the harnesses.

## What was measured

Source: `zettel_test_seconds` less `zettel_test_cpu_seconds`, averaged over the
passing merge gate runs of the three days to 2026-12-23. Top-level tests only. A
"waiting test" takes at least 0.15 s and uses CPU for less than half of it.

| Tests | Count | Wall less CPU, s | Waiting tests | Their waiting, s |
| --- | --- | --- | --- | --- |
| daemon integration | 273 | 170.7 | 1 | 0.7 |
| daemon unit | 21,019 | 64.1 | 17 | 33.9 |
| e2e scenarios | 9 | 55.9 | 5 | 31.3 |
| sidecar integration | 134 | 17.4 | 97 | 16.4 |
| logging module | 272 | 6.1 | 21 | 6.0 |
| testrun | 1,489 | 5.3 | 11 | 2.6 |
| store unit | 988 | 4.9 | 1 | 4.9 |

- In the unit tiers the gap is waiting, and few tests hold nearly all of it.
- In integration and e2e the gap is NOT all waiting. Tests run side by side, so a
  test's wall time also holds its wait for a core, and its CPU is a share of its
  unit's. No existing record tells the two apart. The timer census below does.
- A test's CPU can read below zero (243 of 96,765, about 1% of the daemon's
  total). The CPU of a reaped process is taken off its parent's read, by design
  in `testrun/internal/cores/testcpu.go`. Such a value counts as zero here.

The unit waits, all with the same cause (a real timer the test could not move),
and what they became in step 2 below. "After" is each test's wall time in one
targeted run on 2026-12-23. 46.9 s of waiting became about 0.35 s: 0.2 s in the
one test on the real CPU profile, and 10 ms in each of 15 hanging commands.

| Test | Before, s | After, s | What it sat through | What ends it now |
| --- | --- | --- | --- | --- |
| `internal/server` `TestAnEvaluationNeedsNoHostStream` | 10.0 | under 0.02 | its unanswered evaluation's 10 s deadline, in the teardown | the test ends the evaluation. Production had the same wait: the daemon's exit held its 2 s grace for an evaluation nobody answered, and now ends it (`EndEvaluations`) |
| `internal/persistentwifi`, three tests of the supersede window | 18.0 | under 0.02 each | `addressBound`, a real 6 s context, for an address the script never gave | the scripted hotspot gives the address |
| store `TestRunWithLoggerOpensThePprofSurfaceBeforeTheDatabase` | 5.0 | under 0.02 | `pprofBootFailureGrace` | the fake clock, and a second test ends the hold by a request |
| `profiling`, 18 tests | 4.0 | 0.22 | the runtime's 200 ms inside `StopCPUProfile`, paid once per real profile | a fake profile. One test keeps the real one and its 0.2 s: `TestTheRuntimesProfileIsReadable` |
| `internal/merge` `TestAStepAsideTakesTheEntryOutOfLineBeforeItCutsTheRun` | 2.0 | 0.31 | `TerminalDrainBound`, against a hook its cleanup released too late | the cleanup releases the hook first. What is left is work: the unit used 0.335 s of CPU in 0.341 s |
| `internal/shimclient` `TestGracefulKillEscalatesInsideTheCallersStandBound` | 1.3 | under 0.02 | `DefaultKillGrace` | the fake clock. The signals, the kill and its 250 ms stay real |
| `sockethold`, `sockethold/activate` | 2.0 | 0.06, both packages | probe, take and systemd confirmation bounds | the fake clock |
| `internal/owedworktrees` | 1.0 | 0.04, the package | git's bound | the fake clock |
| `internal/persistentwifi`, two stop bounds | 1.0 | under 0.02 each | `pkillHelperBound` and its sibling | the fake clock |
| `testrun`, commands that hang on purpose | 2.6 | 0.09 at most | their 100 to 300 ms bounds | the fake clock, moved once the real command says it runs. A caller that takes no clock is bounded at 10 ms (`commandtest.Short`) |

The same step took the bounds of `internal/metricsquery`, `internal/handovercheck`,
`internal/scriptrunner`, `internal/rollout` and the sidecar's `shutdownSettle` off
real time.

## The one way to wait: `zettel/logging/clock`

LANDED 2026-12-23 (step 1 below). Before it, `daemon/internal/clock` had the
right idea, but it could not express a stoppable timer, a ticker or a timeout
context, and no other Go module could import it. So 42 test files and 20
production files wrote a clock of their own, and 23 test files drove one of two
other shared fakes. Since 2026-12-24 none does.

1. **One package, shared.** It moves to `agent-shim/logging/go/clock`, the module
   every Go system already depends on. `clock.Source` is the whole view of time:
   `Now`, `NewTimer`, `NewTicker`, `AfterFunc`, `After`, `WithTimeout`,
   `WithDeadline`, and the two context calls' `Cause` forms, which production
   uses. There is no `Sleep`: a sleep is `<-After(d)`. The narrow `Clock` and `Scheduler` stay, and code takes the
   narrowest one it needs. `clock.System` is production.
2. **One fake.** `clocktest.Fake` implements all of `Source`. It moves only when
   the test calls `Advance`. `AwaitArmed(d)` blocks until the code under test has
   armed a wait of that length, so a test never advances too early. That wait is
   an event, with a failure bound that names what was armed. `NextAsked` answers
   the waits of a loop one by one, and `Asked` all of them so far. `AdvanceTo`
   moves to an instant. `ElapseWhen` lets the clock move itself past the waits a
   test names (`EveryWait`, `WaitsOf`), for code whose schedule is not the
   subject. `RunStopped` runs a callback its code stopped too late. A context the fake
   made answers no deadline of its own from `Deadline()`, only its parent's: the
   callers that read it hand it to a socket or a header, where an instant of the
   fake's would act on the real clock.
3. **No direct use of `time` for waiting in production code.** A rule test
   refuses `time.Sleep`, `After`, `NewTimer`, `NewTicker`, `AfterFunc`, `Tick`,
   `context.WithTimeout` and `WithDeadline` outside the package, in every Go
   system (`daemon/reposcans`, `TestOnlyTheClockWaitsOnTime`). A new wait is
   therefore always one a test can be given control of. One production file is
   excused: `bin/logs-reader.go` is built as a single file outside every module,
   so it can import nothing of the repository. Four bounds are out of the rule's
   and the census's reach, since the standard library keeps them itself: an
   `http.Client`'s `Timeout`, a `net.Dialer`'s, a connection's deadline and an
   `exec.Cmd`'s `WaitDelay`. Each stands at one or two production sites.
4. **No other clock.** A second rule test refuses a clock written by hand in any
   Go file, tests included: a method or an interface that says what time it is, a
   function that answers a channel of instants, one that schedules another, and a
   method named as another of the shared clock's waits (`NewTimer`, `WithTimeout`)
   (`daemon/reposcans`, `TestNoOtherPackageWritesItsOwnClock`). A `Now` function
   is allowed, since any clock's goes there. A wait taken as a function that
   blocks (`appfreeze`'s `sleep`, the sidecar logger's `forwardWait`), or that
   answers a timer or a bounded context, is out of the rule's reach, since it
   reads as any other helper that takes a duration. One package is excused:
   `daemon/integration/grantedclock`, the clock of the CPU a harness was granted.
5. **The timer census.** In a test run `clock.System` writes down each timer that
   FIRED and each timeout that EXPIRED: what kind, how long, and the function
   that armed it. A wait that ended on its event writes nothing. The runner
   pushes the counts and seconds per unit with the gate's other metrics. That
   says exactly which waits passing tests sit through, in the test binary and in
   every daemon, store and sidecar it starts, with no extra run. The series are
   `zettel_test_unit_timer_fires` and `zettel_test_unit_timer_seconds`, and the
   ranking recipe is in the `/zettel-metrics` catalog. It counts the waits
   PRODUCTION code armed: a harness's own polls take their tickers from `time`
   and are not in it. An `After` counts whether or not anyone still waited,
   since nobody can stop one, so its rows are an upper bound.

How a wait found by the census is removed, best first:

1. Fix production so it waits on the event. The user stops waiting too.
2. Inject the clock, and let the test advance it.
3. When the subject is that a bound fires, advance past the bound on the fake.
   The bound's production value is asserted as it stands, never raised or lost.
4. When a real process must really be waited on (the kernel, a killed child),
   take a bound the test sets, as small as the operation allows, and say why at
   the site.

Rejected:

- `testing/synctest`. It needs Go 1.25, while every module is at 1.24. It also cannot cover a test that touches a
  socket, a file or a process, which most of these do.
- Shortening production values in tests, one flag per timer. Each is still a real
  wait and a race under load, and each adds a setting to production.

A daemon a test starts as its own process cannot be handed a Go fake. If the
census shows such daemons sitting on timers that production cannot replace with
an event, the harness will steer their clock through the test barrier's rpc
(advance by d, answered once every due timer has run). `clock.System` being the
only source of time is what makes that one change and not one per timer. It is
decided on the census's evidence.

## Goals

1. No unit test in any Go system has 0.15 s or more of waiting. From 51 tests to
   none, or a stated reason at the site.
2. The census shows no one-shot timer of 10 ms or more firing in a passing
   test, except sites declared with a reason.
3. No poll of our own processes in Go test code. 37 tickers today.
4. Goals for integration and e2e wall time are set from the first census.

## The order

1. The foundation, alone: the shared package, the fake, every production site
   moved onto it, the rule, the census. LANDED 2026-12-23.
2. Together, once it lands:
   - the unit waits in the table above. DONE 2026-12-23
   - every hand-written fake clock replaced by `clocktest.Fake`, and every
     production package's own clock by the shared one. DONE 2026-12-24
   - the sidecar's one-second poll, which delayed every answer the user reads: the
     kernel says which files changed (`WAITS-SIDECAR.md`). Median pickup before,
     0.52 s. After: measured on the live sidecar once deployed
3. What the tests that stay still wait on, once their movers have landed: the
   polls in the harnesses they use, and what the census ranks first. Only tests in
   `tier-moves/STAY.tsv` are touched: 32 of 275 daemon integration tests, 8 e2e
   scenario steps and 6 e2e measurements, 10 store, 4 sidecar and 1 learn. The rest are leaving.
