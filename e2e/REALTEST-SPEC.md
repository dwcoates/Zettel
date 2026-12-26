# Realtests — the mechanics

`docs/REALTEST-PLAN.md` is the CONTRACT: which realtests exist, what each one
measures, and the remediation loop they feed. A realtest that is not in it does
not run. This document is only how the machinery works, so that a reader of a
run's output can tell what was actually done and a reader of the code can tell
why it is shaped this way.

## What a realtest is not

It is not the e2e layer and it is not the retired playtest layer. Both of those
verified the module against a fixture: a bare Doom profile in a container, a
fake daemon, elisp-driven acts. A realtest has no fixture at all. It drives:

- the one `Emacs.app` process on the owner's Mac, launched the way the owner's
  Dock launches it;
- the real `~/.config/doom` on master — theme, treemacs, dashboard, personal
  bindings. The owner's environment is the FIXTURE, never a debugging target: a
  realtest that "fails" because of the owner's own configuration has found
  something about the product, because that configuration is the product's
  actual deployment;
- the real `$ZETTEL_HOME/state` state, the real store and sidecar under
  `$ZETTEL_HOME`, the daemon and shim deployed from master, and the
  owner's real `~/.claude` transcripts.

The ONE substitution is the vendor. `ZETTEL_FORBID_VENDOR_CALLS=1` is set on
the Emacs process and inherited by everything it spawns, so no real Claude call
can occur. The owner may lift it per test.

No picture is taken at this stage.

## Focus: stolen once, handed back once (owner ruling, 2026-09-13)

Emacs used to be brought frontmost for the instant of every keypress and
reactivated away again immediately, so a sweep flickered the owner's desktop
once per keystroke and nothing on the screen said whether a run was still going.
That is no longer the policy.

- **The sweep STEALS FOCUS ONCE, at the start.** `bin/realtest.sh` runs
  `TestSweepFocusTake` before its first realtest: the helper records where focus
  is now as a TOKEN — a bundle identifier, else a pid, else `none` — and brings
  the answering Emacs forward. A sweep whose first realtest cold-starts the
  editor has nothing to bring forward, and the take then records only where
  focus started; the first press against the new process takes focus for it.
- **No press hands focus back.** Every press still verifies the target can
  receive a key and activates it, because AppKit dispatches a key event only to
  a key window — it simply LEAVES it there (`keydriver --keep-focus`). A press
  that finds Emacs not frontmost re-activates it and says `refocused=yes` in its
  receipt, which is what a mid-sweep cold start and an owner clicking away both
  look like.
- **The sweep HANDS FOCUS BACK ONCE, at the end.** `TestSweepFocusGiveBack`
  runs from `bin/realtest.sh`'s EXIT trap, so a realtest that failed, a
  `go test` that panicked and an operator's interrupt all return the desktop —
  and the desktop coming back is how the owner knows the sweep is over.
  `bin/realtest.sh -run <one realtest>` is the same script and behaves the same
  way.
- **The token travels through a file**, `sweep-focus.txt` in the run directory,
  because the process that took focus has exited by the time the handback runs.
  A missing or empty token is an ERROR rather than a `none`: handing focus to
  nobody would leave the owner staring at Emacs.
- **A desktop that will not cooperate is REPORTED, never a refusal.** A declined
  activation (macOS 14 makes activation cooperative) and a locked screen are
  readings the take prints and the sweep carries on from; refusing to collect a
  run's findings over the window server's mood would throw the run away. What
  DOES stop the take is this harness failing its own part — a helper that will
  not compile, a token that could not be written — and then
  `ZETTEL_REALTEST_FOCUS_HELD` stays unset, every press restores focus the
  old way, and no handback is owed.
- **Where focus ends up is judged against whichever policy is in force**
  (`focusAfterPressesNote`). Under the sweep's policy Emacs still holding focus
  is the correct outcome and the old "focus is exactly where it started"
  assertion would fail every phase.

## The editor the owner gets back (defect found 2026-09-13)

A run leaves the owner's state exactly as it found it. The editor was the one
exception, and the owner's own logs caught it: the sweep launches Emacs with
`ZETTEL_FORBID_VENDOR_CALLS=1`, the sweep left the last such editor
standing, and from that moment the owner's day-to-day editor WAS the guarded
one. Every daemon it spawned, and every daemon `bin/deploy-all.sh` restarted
through it, inherited the guard, so the owner's real workspaces were talking to
the fake vendor — `shim.fake.query: fake vendor session STARTED` at 14:19:04 in
the shim log of a workspace the owner does real work in.

The editor is now handed back the way focus is, from the same EXIT trap and
after the focus handback, so a failure, a panic and an interrupt all reach it.
`bin/realtest.sh -run <one realtest>` behaves identically.

- **The guard question is asked of the KERNEL.** The pid comes from
  `(emacs-pid)` over `emacsclient`, and `ps -Eww` prints the copy of that
  process's environment — the same reading the preflight's vendor-guard refusal
  takes of the daemon and of every listening shim.
- **A GUARDED editor is quit**, through `quit_standing_emacs` — the same
  consented takeover path the sweep already uses. An editor this run started
  needs no further answer; one that was already standing needs
  `ZETTEL_REALTEST_TAKEOVER=1`, and without it the guarded editor is left
  and that is stated loudly, with the remedy.
- **A GUARD-FREE editor is left exactly alone.** There is nothing to restore,
  and quitting the owner's own editor to launch an identical one would be a
  disturbance of its own.
- **NOTHING ANSWERING IS NOT ALWAYS NOTHING OWED.** "No editor of this run's to
  hand back" holds only for a run that never quit one. A run that quit the
  owner's editor — including in the preflight, before any realtest ran, and
  including a run that then DECLINED — owes them a cold, guard-free editor
  however it ended, and launches one. The preflight carries its own EXIT trap
  for exactly this window, because the sweep's trap is not installed yet when
  the vendor-guard refusals run (owner complaint, 2026-09-13 15:2x: a sweep quit
  the editor, stopped the daemon, declined over the shims, and left the desktop
  empty).
- **A GUARDED DAEMON is part of the handback**, and it is stopped BEFORE the
  replacement editor is launched: a guard-free Emacs ADOPTS an answering daemon
  rather than spawning one, so a guarded daemon left up makes the new editor a
  fake vendor's editor exactly as before. Stopping it ends every live session it
  holds, which is why it runs under the consent that already covers that,
  `ZETTEL_REALTEST_STOP_DAEMON=1`. Without that consent the daemon is LEFT
  and the run says so loudly and names the pid. THE STOP GOES THROUGH THE
  DAEMON'S OWN DOOR — `UpdateShutdownSchedule{now}`, the same rpc the editor's
  `zettel-workspace-frontend-daemon-stop` sends — because a bare SIGTERM stands no
  session down and leaves its shims for the next daemon to report as
  unaccounted-for bounces. SIGTERM is the fallback when nothing answers that
  door, and taking it is always stated; never SIGKILL on the owner's daemon.
- **A normal editor is cold-started**, `open -gj -a Emacs` with the guard
  removed from the launch's environment by `env -u` — guard-free by
  construction rather than by the absence of an export somewhere above.
  `-gj` neither brings it to the front nor makes it the active application, so
  the launch does not take the desktop back off the application the focus
  handback just returned it to.
- **The run says what it did**, both before and after. Before the first
  realtest: *when this run ends the owner gets a GUARD-FREE editor back*. At the
  end: *the owner's editor was restored: guarded Emacs pid N quit, guarded
  daemon pid M stopped, a guard-free Emacs launched*.
- **None of this changes the sweep's verdict**, for the reason the focus
  handback does not: it is the owner's desktop, not a finding about the module,
  and letting it overwrite a realtest's exit status would lose the finding the
  sweep exists for.

`bin/deploy-all.sh` used to hold the other half of the same invariant, by
refusing to restart the daemon through an Emacs that carried the guard. It is
retired: the daemon owns deploys (`Deploy`), and a deploy never restarts the
daemon through an editor. A stale daemon is handed over to a successor the
daemon spawns itself, so a guarded daemon's successor is guarded too, which is
why the guarded daemon above is part of the handback.

## The entry point: `bin/realtest.sh`

The only supported way in, because the preflight is the part that cannot be
skipped.

```
bin/realtest.sh                                   every realtest
bin/realtest.sh -run TestRealtestStartTheEditor   one, by name
bin/realtest.sh 1 4 9                             a sweep, by number, in that order

exit 0   every realtest asked for ran and passed, and nothing was written
         between the sweeps
exit 77  DECLINED, and the message says why; NOTHING ran
exit 78  INCOMPLETE: what ran passed, at least one realtest was SKIPPED
other    a realtest failed, or the gap since the previous sweep held warnings
         or errors
```

`77` is the autotools "skipped" convention, used rather than `0` so a run can
never report a green realtest that did not execute. `78` is the same rule one
layer in: a sweep that could not give one of its tests the world that test
demands must not report the sweep as green.

**A sweep is SEQUENCED: one `go test` invocation per realtest.** The realtests
do not share a world: 1 and 9 perform their own cold start and refuse against an
answering Emacs, and 4 adopts whatever is standing. The script holds a world
table (`NUMBER|TEST|EMACS`) and establishes each test's world before running it.
A world it cannot establish makes that realtest a SKIP with its reason printed,
never a pass; a failing realtest does not stop the ones after it.
`bin/test-realtest.sh` asserts that every `TestRealtest*` in `e2e/realtest/` has
a row, so a new realtest cannot be added without the runner being told what
world it needs.

Each realtest writes its `MANIFEST.md` in its own run directory under
`ZETTEL_REALTEST_OUT`. A realtest that adopts a standing editor asserts from
LIVE STATE and from the records written after its own run began.

It refuses three things, and each refusal is there because the alternative is
worse than not running:

| refusal | why |
|---|---|
| a deployed system is not at this checkout's revision | a realtest against a stale daemon measures a build nobody has, and its findings send the owner after defects that were fixed days ago. `bin/readiness-report.sh` is the judge — the same `.source-tree` stamp comparison `bin/build-frontend.sh` rebuilds on, so a system this declines on is exactly a system a plain build will rebuild |
| the plan would quit an editor the run did not start, and `ZETTEL_REALTEST_TAKEOVER=1` is not set | a cold start has to quit the standing editor, and that is the owner's editor with the owner's unsaved work in it. The script does not make that decision. The refusal states how many quits the plan holds, and that one answer covers all of them: an editor the run itself started is the run's own artifact, not the owner's session |
| a daemon is running without the vendor guard in its environment, and `ZETTEL_REALTEST_STOP_DAEMON=1` is not set | Emacs ADOPTS an answering daemon and never kills one, so the new Emacs would inherit it and it would spawn shims with the real SDK reachable. The refusal names the pid and names the consent as the remedy. WITH that consent this is not a refusal at all: the run quits the standing editor first (under the takeover, so it cannot bring an unguarded daemon straight back up), then stops the daemon through its own door (`UpdateShutdownSchedule{now}`, SIGTERM only as a stated fallback) inside one bound, and says "the owner's unguarded daemon pid N was stopped under ZETTEL_REALTEST_STOP_DAEMON so the realtest's Emacs spawns a guarded one". This is the ordinary case: every sweep's handback leaves the owner a guard-free daemon, so every sweep opens against one |
| a shim listening under the state directory's `sock/`, or a `shim-lock`, is running without the guard, and `ZETTEL_REALTEST_STOP_DAEMON=1` is not set | the daemon ADOPTS a shim that is already listening rather than spawning a fresh one, so the guard on the daemon never reaches it. Realtest 1's first run proved the hole: a shim spawned the day before by an unguarded daemon kept submitting a keepalive prompt to the real vendor every four minutes for the whole run. Every such process is enumerated (`pgrep -f` for the shim's `dist/main.js` and for `shim-lock`, then `ps -Eww` per pid) and the refusal names each pid and its socket, and names the consent as the remedy |
| the same, WITH `ZETTEL_REALTEST_STOP_DAEMON=1` | not a refusal. A DAEMON'S SHIMS OUTLIVE IT BY DESIGN, so stopping the unguarded daemon leaves them listening and the run's own daemon would adopt them — which is why a sweep that had just stopped the daemon under consent still declined here, with the owner's editor already quit. The consent that stops the daemon stands its sessions down too: after the daemon is gone (nothing left to respawn a shim behind the stop) each listed shim and `shim-lock` gets SIGTERM — never SIGKILL — and is given the same bound the daemon stop uses to exit and for its socket to disappear. Each one is stated by pid and socket: "the owner's unguarded shim pid N listening on S was stopped under ZETTEL_REALTEST_STOP_DAEMON so the realtest's daemon spawns a guarded one". The table is then re-read from the kernel, and a shim that came back declines |

The backups come BEFORE the takeover refusal. An operator who is told to set the
flag then re-runs against state that already has a copy.

Environment:

| variable | effect |
|---|---|
| `ZETTEL_REALTEST_TAKEOVER=1` | authorizes quitting the running Emacs, for every quit in the run |
| `ZETTEL_REALTEST_STOP_DAEMON=1` | authorizes standing the owner's sessions down (the daemon through its own `UpdateShutdownSchedule{now}` door — `e2e/realtest/daemonstop.go`, driven by `TestOrderlyDaemonStop` — with SIGTERM as a stated fallback; the shims it orphans by SIGTERM), for every stop in the run: the preflight's UNGUARDED daemon (the editor is quit first, then the daemon stopped, then the shims it left listening), and the handback's guarded one. Without it the preflight declines over an unguarded daemon, and the handback leaves a guarded one standing and says so |
| `ZETTEL_REALTEST_PROMPT_WORKSPACE=<name>` | the one open workspace realtest 9 types into; without it realtest 9 refuses |
| `ZETTEL_REALTEST_OUT` | where the run directory lands |
| `ZETTEL_REALTEST_EMACS_SOCKET` | the Emacs server socket, when it is not `$TMPDIR/emacs<uid>/server` |
| `ZETTEL_REALTEST_EMACSCLIENT` | the `emacsclient` to use; the script exports the one it used so its refusals and the run's probes cannot end up on two different clients |
| `ZETTEL_REALTEST=1` | set by the script; without it every `TestRealtest*` skips |
| `ZETTEL_REALTEST_FOCUS` | `take` or `give-back`, set by the script for its two focus harness checks and by nothing else |
| `ZETTEL_REALTEST_FOCUS_HELD=1` | set by the script for each realtest, but ONLY once its own focus take actually ran: it tells every press that the sweep owns the desktop and no press may hand focus back |

The gate is deliberately doubled: the `realtest` build tag keeps these tests out
of `go test ./...`, and the environment variable keeps them out of a tagged run
that did not come through the script.

## The backups

`bin/lib-realtest-backup.sh`, before anything is launched:

- `$ZETTEL_HOME/state/wsm.db` with its `-wal` and `-shm` siblings;
- `$ZETTEL_HOME/store/events.db` with the same siblings.

Each goes to a `.realtest-bak-<stamp>` sibling and every path is printed and
written to `backups.txt` in the run directory.

The `-wal` travels WITH the database because a WAL database is not one file:
restoring a `.db` without the log standing beside it discards every transaction
the daemon had committed and not yet checkpointed.

**The helper refuses to overwrite an existing backup.** A second run reusing a
stamp would replace the copy of the state as it was BEFORE the first run with a
copy of the state that run left behind — precisely the artifact somebody reaches
for once the first run has gone wrong. A refusal costs a re-run; a silent
overwrite costs the thing the backup was for.

## Launching without disturbing the owner

There is exactly one launch method (owner ruling, 2026-09-11):

| method | how |
|---|---|
| `open -gj -a /Applications/Emacs.app --env ZETTEL_FORBID_VENDOR_CALLS=1` | `-g` asks LaunchServices not to bring the application forward and `-j` launches it hidden. It is used because it asks for the behavior instead of correcting for it |

`-g` alone did not hold on run 3's cold launch: a GUI app's first launch
activated Emacs despite `-g` and moved focus from Chrome to Emacs. `-j` launches
the app hidden, so there is no window for the window server to bring forward
(docs/REALTEST-JUDGEMENT-CALLS.md, realtest 1, row 29; lead verifies focus on
the next run).

`--env` is not decoration. `open` hands the application to launchd, which does
NOT pass this process's environment along, so a variable merely exported by the
script would never reach Emacs — and a realtest that believed the vendor was
forbidden while the real SDK was one prompt away would spend the owner's tokens
finding out.

Focus is READ, not assumed: `System Events` is asked which application is
frontmost before and after the launch, and the run reports whether it left
focus alone.

A second method used to exist: the bundle's own executable, spawned directly,
with the frontmost application reactivated immediately — correcting a focus
steal rather than preventing it. It was kept as a hedge and rotated with the
first method across three cold starts, because realtest 1's first run moved
focus even under `open -g` and the cause was not yet known. The cause turned
out to be this module's own webview pre-creation on link-up, which macOS
answers by activating Emacs regardless of the launch method, fixed in commit
3db3d6271. With the cause found and fixed, the owner ruled that a realtest
starts Emacs once per test, and the second method and the rotation between
methods were removed entirely (docs/REALTEST-JUDGEMENT-CALLS.md, realtest 1,
row 24).

Every realtest that could reach the vendor then asks each process for its own
environment (`ps -axEww`): the Emacs process (which runs `claude -p` for prompt
summaries), the daemon its address file names, every shim listening under the
state directory's `sock/`, and the shims' helpers. A daemon reads the guard from
its OWN environment and a shim already listening is adopted as it is, so
guarding Emacs alone guards neither. Realtest 9 asks before the launch and again
before its first key, and refuses on any process without the guard.

## Input is real key events

`e2e/realtest/keydriver.swift`, compiled with `swiftc` into the run directory,
posts key events with `CGEventPostToPid` addressed to the Emacs pid. A
no-activation post reached nothing in run 3: a background app launched hidden
(`open -gj`) has no key window for AppKit to dispatch the event to, so it was
dropped with no error. The helper therefore activates the target Emacs and posts
the event while it is key.

WHO HANDS FOCUS BACK CHANGED ON 2026-09-13 (see "Focus: stolen once, handed back
once" above). The helper used to restore the previously frontmost application
after every press; under `--keep-focus` it leaves the target frontmost, because
the SWEEP took focus at its start and its EXIT trap gives it back at its end.
Without `--keep-focus` the old per-press restore is exactly what still happens,
for a caller outside a sweep. Startup itself still never activates Emacs.

Elisp NEVER performs an act. An elisp call that performs the act tests the
function and says nothing about whether the chord reaches it, which is exactly
the class of defect a realtest exists to catch.

The helper checks accessibility trust as its own answer (`--check`) rather than
posting and hoping: an untrusted process's synthetic events are dropped by the
window server with no error, which is the worst failure mode a test can have.
The second mechanism, `osascript` / System Events `key code`, is implemented but
is NOT equivalent — it delivers to whatever is frontmost, so reaching Emacs with
it means bringing Emacs forward.

If neither works without focus, the run records exactly what failed and why and
stops. **There is no elisp fallback.** The owner rules on the alternative.

On this Emacs the Command key is `super` and Option is `meta` (the NS defaults,
which `~/.config/doom` does not override), so `s-}` is Command+Shift+`]`
(keycode 30) and `M-2` is Option+`2` (keycode 19).

## Reading state: elisp is read-only

`emacsclient` from inside the bundle, against the server socket. Answers travel
as JSON through a file rather than as `emacsclient`'s printed return value,
which is the lisp reader's spelling of the result and is re-quoted and truncated
for anything as large as `*Messages*`. The form is wrapped in a
`condition-case`, so a probe that signals comes back as an error carrying the
elisp message.

The e2e Emacs layer (removed 2026-11-13) reached the same conclusion for the
same reason, but through a helper INSTALLED in the sandbox profile. A realtest may not do that: the
owner's configuration gets nothing added to it, so the wrapper travels in the
form itself.

The ONE write is the takeover's `(kill-emacs)` — deliberately not
`save-buffers-kill-emacs`, which PROMPTS, and a prompt on a headless takeover
hangs the run holding the owner's editor open on a modal question nobody will
answer. It does not save; the human-in-Emacs refusal upstream is what protects
unsaved work.

## The gap between sweeps

Every harvest above reads ONE realtest's window. That is the right window for
judging a realtest and the wrong one for judging the module, because the editor
keeps running after the sweep and the owner keeps using it: a deploy restart, a
boot catch-up, a stale registry row's warning arriving twenty minutes later all
land in a gap nothing reads. The 2026-09-13 complaint was exactly that — the
warning the owner saw had been written between sweeps, and every sweep since
had reported a clean harvest.

So a sweep OPENS with a scan of the gap it is standing at the end of, before
any editor is quit (the buffers it reads belong to the editor the owner has
been using, and the first cold-start realtest kills it):

- **The window** is the previous sweep's end to now. Its start comes from
  `$ZETTEL_HOME/state/realtest/last-sweep-end`, and when there is no usable mark,
  from the newest `MANIFEST.md` under the realtest root — the manifest's mtime
  rather than the run directory's, because a directory is created when a sweep
  STARTS and a window opening there would re-report what that sweep already
  reported in window. With neither, there is no previous sweep and nothing is
  scanned.
- **The sources** are the ones the in-window harvest already knows — the
  per-workspace links, the elisp sink, `daemon.run.log`, the store's and the
  sidecar's logs and stderr — plus Emacs's own `*Messages*` AND `*Warnings*`
  buffers, read through the same read-only probe. Every line of `*Warnings*` is
  a finding with no pattern matching at all: a line is in that buffer only
  because `display-warning` put it there.
- **The mark is a SNAPSHOT, not just a timestamp.** The two services' `.err.log`
  and the two Emacs buffers carry no timestamps, so a time alone could only
  report them whole, every sweep, forever. The mark holds the same inode-keyed
  `Snapshot` the in-window harvest uses and both buffer sizes, and a source
  that is now SHORTER than the mark recorded is read whole — the same rule the
  inode snapshot applies to a truncated file, and what a restarted Emacs looks
  like from here.
- **The report** is `between-sweeps/MANIFEST.md` in the run directory, under a
  `## Between sweeps` heading, with `HARVEST-FULL.jsonl` beside it. Its own
  subdirectory, so it never overwrites a realtest's `MANIFEST.md`.
- **The verdict** is the same bar: a non-zero count makes the sweep exit
  non-zero, with no allowlist. It does not BLOCK the sweep — the realtests
  still run, so one run gathers every finding — and the mark is only moved by a
  sweep that actually read the gap, so a declined run never discards a window
  nobody looked at.

## The harvest is collapsed, never filtered

Realtest 1's first run produced 5926 findings, and about six thousand lines of
its manifest were two classes repeated: every shim record in one workspace
flagged for the same attribution conflict, and the sidecar's `discover-meta`
4988 times. A document nobody can read is not evidence the owner can rule on.

So the manifest reports one line per CLASS — keyed by (source runtime,
operation, level, kind) within a workspace — carrying the class's COUNT and one
sample record verbatim, and every record is written to `HARVEST-FULL.jsonl` in
the run directory beside it. The count is what keeps this from being a filter:
no record is dropped and no total is hidden, and a class of one reads exactly as
a single finding does.

## The three acts

Each proves only what no unit or integration test can, refuses before its first
key when what it is about to touch is not what it expects, and creates,
finishes, renames and kills no workspace.

| # | test | proves | refuses when |
|---|---|---|---|
| 1 | `TestRealtestStartTheEditor` | a cold launch of the real app draws every tab and the landed page within its budgets, takes no focus it was not given, and logs nothing at WARN or above | an Emacs is already answering, or no workspace is open |
| 4 | `TestRealtestSwitchBetweenWorkspaces` | `s-}` and `s-{` pass through macOS and evil and switch to the neighboring row the sidebar draws, and back | a minibuffer is up, the sidebar does not show the open section, a switch is unanswered, fewer than 3 rows are drawn, or the selection is on none of them |
| 9 | `TestRealtestSendAPrompt` | a prompt typed with real keys is sent with `RET`, delivered, answered by the fake vendor and drawn | any process lacks the guard, the named workspace is not the one selected, it is not at rest, its composer holds a draft, or a minibuffer is up |

The send key is pressed only once the composer reads back exactly the prompt.

## What the acts rely on

`e2e/realtest/relies.json` declares every log record, elisp function, startup
milestone, literal and key binding the acts read, each with the file that
declares it and the declaration's own text. The acts get them from that list
(`relies.go`) and `TestTheActsSpellNothingTheyRelyOnThemselves` keeps it so.
`TestEveryThingTheRealtestsRelyOnIsStillDeclared`
(`daemon/reposcans/agreements`) fails the gate when a declaration is gone.

## Startup phases and their budgets

The startup's own report (`elisp.startup.report`) names each milestone's time
from the process's start: `:init`, `:daemon-linked`, `:first-tab`, `:all-tabs`
and `:first-page`. `budgets.go` bounds the first four at about twice the healthy
maximum in the module's central log (2026-12-20 to 2026-12-25). `:first-page`
had no record to measure and is reported, not budgeted.

A latency is always read from the module's records, never from a poll: a poll
says only that something had happened by the time it asked.

## Waits

Every wait is bounded at two to three times a measured time, stated at the site.
Three have no measurement: the landed page's paint, the fake vendor's answer
being drawn, and the composer taking focus and evil changing state.

## The log harvest — the remediation bar

`docs/REALTEST-PLAN.md`: a realtest is remediated if and only if ALL warnings and
errors across ALL logs are resolved. There is no allowlist. This is what makes
that a verdict.

The sources are the ones `logging-contract.md` names, and nothing else:

| source | what |
|---|---|
| the five canonical per-workspace links | `<workspace>/.claude/emacs/{emacs,daemon,shim,webapp,sidecar}.log`, read through the LINK and never through a target path constructed by a reader |
| the elisp global sink | `zettel-workspace-log-file-name` — `$ZETTEL_HOME/state/logs/emacs.central.log`, plus `.prev`. Both earlier defaults (`$ZETTEL_HOME/state/zettel.log` and `$TMPDIR/zettel-<uid>/zettel.log`) are retired and hold only historical records; no run harvests them |
| the daemon's global sink | `$ZETTEL_HOME/state/logs/daemon.run.log` and its rotation siblings |
| the two services' global sinks | `$ZETTEL_HOME/log/shim-store.log`, `shim-claude-sidecar.log`, with rotation siblings |
| the two services' stderr | `$ZETTEL_HOME/log/*.err.log` |
| Emacs's `*Messages*` | read through `emacsclient`; a cold start makes the whole buffer the run window |
| Emacs's `*Warnings*` | read through the same probe, by the BETWEEN-SWEEPS scan only. A realtest's own window has no use for it — a cold start's editor has raised no warnings yet — but the gap between sweeps is exactly where the buffer the owner sees fills up |

The per-workspace TARGETS under `$ZETTEL_HOME/state/logs` and the OS temporary
directory are deliberately NOT enumerated: every one of them is already
reachable through the link that names it, and harvesting both would report every
record twice.

How a run window is selected:

1. Before the run, every source's identity and size is snapshotted. **The key is
   the device and inode, not the path.** Two things routinely move a log's bytes
   between paths mid-run — the daemon rotates its run log ON OPEN, and a
   restarting runtime replaces a workspace's canonical link with a new target —
   and a path-keyed offset reports both as losses that did not happen. An inode
   is the identity of the bytes: a renamed log is read from where the run left it
   under its old name, a fresh one is read whole, and the only thing that reads
   as a loss is the same inode holding fewer bytes than before, which IS one.
2. Sources are re-enumerated AFTER the run, so rotation siblings and workspace
   sinks the run itself created are read.
3. Both the current target and the snapshot's target are read for a relinked
   source, because a restarting runtime writes to its outgoing target right up
   to the swap.
4. Records are kept when their `timestamp` is inside the window, INCLUSIVE at
   both ends — a half-open interval's excluded end drops the last record a run
   wrote, which is routinely the one that says why it ended.
5. A line that does not parse is NOT skipped. `logging-contract.md` forbids
   human-formatted persisted records, so a non-record in a structured log means
   something wrote to it that should not have, and that is the one class of log
   defect nothing else in the system would notice.
6. Every line appended to a service's `.err.log` is a finding on its own. The
   contract permits emergency output only when the canonical sink cannot record
   its own failure, so a healthy service writes nothing there and the line's
   existence is the finding.

Attribution, per record: its own `workspace_id`/`workspace_dir` first, then the
workspace its SINK belongs to, then `global`. When the first two exist and
DISAGREE, that is reported in its own right — the contract's routing invariant
has been broken somewhere and neither value can be trusted after that, which is
a thing one merged field could not have said.

Everything lands in `MANIFEST.md` in the run directory, verbatim. Not
summarized, not deduplicated: step 3 of the loop is "surface them to the owner,
with evidence, verbatim. Nothing is fixed here", and a paraphrase is not
evidence. The test FAILS when the finding count is non-zero and fixes nothing.

Unexpected INFO is reported as counts per operation and never fails a run. A
count that jumps is a lead, not a verdict.

## What is expected to change

`docs/LOGGING.md` specifies `bin/logs.sh --harvest <from> <to>` as the ONE
reader, answering exactly this question. When it lands, the harvester here
should delegate to it rather than keep a second spelling of the source set —
two readers of the same layout is the drift the shared contract exists to
prevent. Until then this is the minimal reading of `logging-contract.md`, and it
is deliberately minimal for that reason.

The same document names gaps that bear directly on what a run can assert today:
`sidecar.log` is never written (the `ClientLog` seam hardcodes the webapp
runtime), 332 elisp sites pass a nil workspace so records that belong to a
workspace land globally, and the elisp sink truncates its oldest 80% at its cap
rather than rotating. A run's findings should be read with those in hand.

## Layout

```
bin/realtest.sh                the entry point and the three refusals
bin/lib-realtest-backup.sh     the state backups
bin/test-realtest.sh           hermetic tests for both, with stub siblings
e2e/realtest/
  doc.go                       what the package is and its gates
  relies.json, relies.go       what the acts rely on, declared once
  startup_shared_test.go       what the three acts share
  realtest_1_start_the_editor_test.go
  realtest_4_switch_between_workspaces_test.go
  realtest_9_send_a_prompt_test.go
  logs.go, harvest.go          the source set, the snapshot, the findings
  records.go, phases.go        the records an act waits for, the milestones
  budgets.go, manifest.go      the budgets and MANIFEST.md
  gapscan.go, messages.go      the between-sweeps report, *Messages*
  emacsclient.go, state.go     read-only elisp and read-only state database
  launch.go, guard.go          the launch and the vendor guard
  daemonaddr.go, daemonstop.go the serving daemon and its orderly stop
  keys.go, delivery.go, prompt.go  chords, their delivery, the typed prompt
  keydriver.swift              CGEventPostToPid, focus take and give-back
  focus.go, sweepfocus.go      where focus is, and the sweep's one handback
```

Only the three acts and the harness checks `bin/realtest.sh` drives carry the
`realtest` build tag. The pure helpers and their tests run in the e2e module's
ordinary unit pass. The script's shell tests are `bin/test-realtest.sh`.
