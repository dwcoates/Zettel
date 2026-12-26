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
   subject, and `ExpireWhen` does the same for the contexts it names. `RunStopped` runs a callback its code stopped too late. A context the fake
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
   ranking recipe is in the `/zettel-metrics` catalog. Every run's log also lists,
   per unit, each site whose longest one-shot wait that ran out was 10 ms or more
   ("sat through"), so whoever adds one sees it before the gate does. It counts the waits
   PRODUCTION code armed: a harness's own polls take their tickers from `time`
   and are not in it. An `After` counts whether or not anyone still waited,
   since nobody can stop one, so its rows are an upper bound.
6. **The rule of unit tests.** A passing unit of Go unit tests in which one
   one-shot wait of 1 s or more ran out (a timer, a callback, a timeout or a
   deadline; not a tick, and not an `After`) is a failed unit, in every run and
   not only in the gate. The failure names the site and the length. A site is
   judged by its LONGEST wait, so many short ones never add up to one. Unit
   tests are those of a package whose tests run no program of ours
   (`roster.Suite.Programs`), so an integration or end-to-end unit is not held to
   it. The limit, the rule and the one list of the sites excused from it, each
   with its reason, are in `agent-shim/logging/go/clock/census/limit.go`. The
   list is empty, and `daemon/reposcans` `TestEveryExcusedWaitIsArmed` fails on
   an entry whose function is gone or arms no wait any more. Measured 2026-12-26
   over a week of runs, the waits that ran out at only three sites added up to
   1 s or more in a unit of unit tests, and all three were gone before the rule
   landed: the merge queue's wait
   for a run it cut (12 s in one gate unit), the join of a daemon's background
   loops (2 s), and the editor's relay across a handover (1.05 s).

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
   test, except sites declared with a reason. From 1 s up, a unit test's is
   refused (item 6 above).
3. No poll of our own processes in Go test code. 37 tickers at the start, and 35
   sites on 2026-12-24 with sleeps and yields counted too. On 2026-12-26 the 7
   below are left, each with its reason beside it. 9 went by ending on an event
   here, and the sidecar's 20 with its own poll, the tests that left, and its
   suite's fake daemon, which now follows the transcripts:

   | Site | Count | Why no event ends it |
   | --- | --- | --- |
   | daemon harness `procstate.go` | 2 | a stop is reported to the process's parent alone, and nothing says when its last thread has left the CPU |
   | daemon harness `proctable_darwin.go` | 1 | a process stopped before its exec ends raises neither an exec nor an exit |
   | daemon harness `daemon.go`, a yield | 1 | an exited process leaves the kernel's listing with no event |
   | `grantedclock/beat.go` | 1 | it is the granted clock: a reading of CPU accounting |
   | `wsm/passstore_test.go`, a yield | 1 | a semaphore tells nobody that a caller has joined its queue |
   | store integration, once a second | 1 | a spinning store logs nothing, and CPU spent raises no event. It read every 50 ms before, through a forked `ps` on macOS |

   `daemon/reposcans` `TestNoTestPolls` holds the line: Go test code may not call
   `time.Sleep`, `time.Tick`, `time.NewTicker` or `runtime.Gosched` outside a
   list of files, each with its reason, and an entry no longer needed fails too.
   `time.After` stays allowed, since it is how a wait is bounded. The rule cannot
   tell a loop over `time.After` from a bound, and `e2e/realtest`, which a person
   runs, waits that way.
4. A daemon integration test that stays sits through no one-shot timer of 10 ms
   or more, except the two the first census names below. Its wall time is then
   its own work and its wait for a core, which are not this area's.

## The order

1. The foundation, alone: the shared package, the fake, every production site
   moved onto it, the rule, the census. LANDED 2026-12-25.
2. Together, built on each other's branches rather than waiting for the queue:
   - the unit waits in the table above. LANDED 2026-12-25
   - every hand-written fake clock replaced by `clocktest.Fake`, and every
     production package's own clock by the shared one: `one-fake-clock`, LANDED
     2026-12-26
   - the sidecar's one-second poll, which delayed every answer the user reads: the
     kernel says which files changed (`WAITS-SIDECAR.md`). `sidecar-kernel-events`,
     LANDED 2026-12-26. Median pickup 0.52 s before and 0.09 s after, which is
     about how long the vendor holds a line before it writes it
   - the polls in the daemon harness, the e2e stack, and the store's and learn's
     integration helpers, agreed with `test-shared-setup`: DONE 2026-12-24
     on `test-waits`, whose changed tests all passed. 9 of the 15 outside the
     sidecar's tests now end on an event. A
     wait on a file follows the file. A wait on a socket or on a stored cursor
     follows the log of the service that writes a record after it, since neither
     raises an event itself. Every module shares the one wait,
     `zettel/logging/kernelevent/awaittest`
3. What the census ranks first in the tests that stay. Only tests in
   `tier-moves/STAY.tsv` are touched: 32 of 275 daemon integration tests, 8 e2e
   scenario steps and 6 e2e measurements, 10 store, 4 sidecar and 1 learn. The
   rest are leaving.
4. What an audit of production's own delays ranks first. The rule makes every
   production wait one a test can control. It does not say which of them a user, a
   restart or a merge sits through while nothing is wrong. DONE 2026-12-24, in
   "What production waits for" below.

## The first census of the tests that stay

One run of the 32 staying daemon integration tests, 2026-12-24 01:23 to 01:27, at
a load of 51 rising to 98 on 16 cores. All passed. A census counts timers that ran
out, which load moves far less than it moves a test's wall time.

| Site | What ran out | What it means |
| --- | --- | --- |
| `worktreereap.(*Reaper).Run` | 29 waits, 5.6 s, in one unit | the reaper's test set it sweeping every 0.2 s, and waited for three sweeps: 0.6 s at most. It now asks for the one sweep it needs. DONE 2026-12-24: the test takes 0.66 s, from 5.6 s in a gate |
| `footer.(*resolver).armMomentary` | 1 wait, 1.5 s | a status's display time, in a test whose subject is something else, so nothing waited for it |
| `wifirpc` and `newsdigestfront`, `watchFirst` | at most 2.1 s, 40 times | a bound on a service's first answer, abandoned when the answer came. A bare `After` cannot say it was abandoned, so the census says "at most". Nothing waited |

- The five units took 15 to 23 s of wall and 14 to 19 s of CPU each. So these tests
  are no longer slow because they wait. They are slow because of what they run.
- The two `watchFirst` functions were the same code twice, inside a loop four
  clients each wrote: reopen a service's watch, end when the service cannot be
  reached, wait out a shortage of open files. DONE 2026-12-24: the loop is one
  package, `daemon/internal/servicewatch`, and its bound is a callback stopped at
  the first message, so the census no longer sees it.

The end-to-end scenarios that stay, 2026-12-24 03:16, at a load of 28. All passed.
Nothing sat through any of what ran out:

| Site | What ran out | What it means |
| --- | --- | --- |
| the sidecar's `daemonclient.(*Client).Forward` | 1 wait, 2 s, in `ColdGate` | its bound on handing a log record to the daemon, which the scenario had just killed. The record waits in the socket's queue for the next daemon. No reader waits for it |
| the store's checkpoint timer | 1 wait, 2 s, in each of two scenarios | the checkpoint runs once the store has been idle for 2 s, by design, and beside its other work |
| `wifirpc` and `newsdigestfront`, `watchFirst` | at most 2.1 s, once each | the same bound as above |

## What production waits for

An audit of all 211 or so armed waits in production Go, read on 2026-12-24 and
counted by hand. 153 are failure bounds, which no healthy path waits for. 30 are
repeats. 28 are delays, 16 of them on a healthy path and 12 after a fault. Restarts,
handovers, adoption and lock release already end on kernel events.

Changed:

- **An outage the daemon itself observed** ended at its next five-second beat. It is
  now probed the moment the operating system says the network changed.
- **The sidecar's one-second poll**, found first, is `sidecar-kernel-events`.

Left alone, with the reason:

- **The host stall monitor** ticks four times a second for the daemon's whole life.
  It was to run only while shims are told of a network change, its one use. It now
  also tells the Mac's sleep from the editor's stalls, over the day before, so it
  has to run throughout.
- **The CPU governor's one-second reads.** They hold nothing back while it is off,
  as it is for this program. Its first decision still waits a median 63 ms for
  readings it does not use, over 41 runs. Told to `test-admission`, which owns the
  file.
- **Retry delays after a fault** (a severed session's 10 s, a handover's 30 s, the
  release push's 5 min). The daemon's logs from 2026-12-23 10:47 to 2026-12-24
  01:52 hold 1,776 session watch starts and not one of these, nor an outage. So the
  outage fix above is right but rare. Nobody waits for the push.
- **Paces of an outside service with no event to wait for:** pull requests 5 s,
  Slack 15 to 20 s, the main checkout's sync 60 s. The Slack digest's 45 s and
  `workspace gather`'s 5 min are choices, not waits.
- **A link opened in the browser** answers after up to 2 s when the browser was not
  running. The browser opens at once either way.
- **The lock watchdog's one-second tick.** Running it only while a lock is held
  would put work on every hot lock's path.

## Failure bounds that fired on healthy work

A failure bound is no wait, but one that is smaller than a loaded host's stall
fails work that is ending. Between 20:41 on 2026-12-23 and 02:47 on 2026-12-24
these failed most merge gates.

- **A service's stop.** Its loops had 100 ms, then 300 ms, for the whole stop.
  The services' own records show one step of it, from one log line to the next,
  taking up to 351 ms. Since the landing at 03:32 on 2026-12-24 the bounds are
  counted in the stop's steps at that worst: 5 s for the loops and 1.5 s for the
  drain, in `servicemain` for every service. This is a raised bound, from a new
  measurement. No passing test waits for it, because every step ends on its own
  event.
- **The webapp layer's handover.** The page bounded 15 s of wall time over a chain
  that the Go side already bounds in granted time. The page now has no bound of its
  own there.
- **Measured at a load of 80 on 16 CPUs:** 911 children killed and reaped one at a
  time took 0.3 ms at the median and 48 ms at worst. Of the 15 slowest, 8
  spent most of that time not waiting for a CPU, so a bound counted in granted time
  alone would not have covered a stop.

## Measured and left alone

- **Unit tests that wait less than 0.15 s.** Over the three days to 2026-12-23,
  123 Go unit tests took 0.02 to 0.15 s and used CPU for less than half of it. They
  waited 4.5 s together, over every core. 1.6 s of that was testrun's hanging
  commands, since cut to 10 ms each. The rest is a few hundredths of a second a
  test.
- **Processes a test starts that sleep.** The census cannot see them. Read on
  2026-12-24: every real one in Go test code is a stand-in the test kills or
  outlasts on purpose, and the others are command lines that are only text.
