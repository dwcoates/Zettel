# Runtime metrics: judgement calls

Calls made while building `docs/archive/PLAN-runtime-metrics.md` without the owner,
per the owner's instruction (2026-10-18) to log ambiguities and keep going.
Each entry says what was decided, why, and what it departs from.

## 1. No fixed ports: an ephemeral port advertised through a target file

- Plan said: fixed loopback ports, defined once.
- Decided: each runtime listens on `127.0.0.1:0` and atomically writes
  `<metrics root>/targets/<program>.json` (VictoriaMetrics `file_sd`).
- Why:
  - A daemon handover runs the incumbent and its successor at once; a fixed
    port would make the successor contend for it. The successor now
    overwrites the target file when it takes over, as it publishes
    `daemon.addr`, so there is no contention to order.
  - A test runtime can never take the live runtime's port.
- `instance` is the program name, not `host:port`, so a restart continues
  the same series.

## 2. The metrics root is opt-in by flag

- `--metrics-root` (empty is off), passed by the production launchers
  (`src/emacs/lisp/daemon.el`, the store and sidecar plists). Tests run without a
  listener unless they ask for one, so no test writes into the live
  targets directory.

## 3. The version is not stamped into binaries

- Plan said: stamp the version in with `-ldflags -X`.
- Conflict: `tools/build/build-frontend.sh` builds with `-buildvcs=false` because
  the deploy decides staleness by each binary's CONTENT HASH. Stamping a
  version would change every binary's hash on every landing and bounce every
  service for nothing.
- Decided:
  - `zettel_build_info{program, build}` carries the content hash only.
  - The daemon resolves its checkout's version itself and exposes
    `zettel_deployed_version_info{version}`:
    - the greatest version tag on HEAD (`0.129.0`), or, when HEAD carries
      none, the greatest reachable one with HEAD as semver build metadata
      (`0.129.0+0123456789ab`);
    - resolved by the `deployed_version` background loop once at start and
      again whenever a deploy gets all the way through (`deploy.Deps.Deployed`
      kicks it), so git never runs on the boot path, the deploy path or a
      scrape;
    - withdrawn, with one ERROR record per cause, when it cannot be
      resolved, because a stale version would misattribute everything after
      it.
  - A version is a property of the deployed source tree, which is what a
    regression hunt groups by; the content hashes say which programs
    actually changed between two versions.
- A first cut had `tools/build/build-frontend.sh` write a version file; it was
  dropped because the daemon's own deploy builds in staging and installs,
  so the daemon is the one place that knows when a version is deployed.

## 4. The shared package lives in the shared logging module

- Plan said: a new module beside `src/logging/go`.
- Decided: `zettel/logging/metrics`, a package inside that module.
- Why: the deploy's staleness pathspecs (`tools/lib/lib-deploy-stamp.sh`) and the
  build's pre-flight (`tools/build/build-frontend.sh` `require_go_source_dirs`)
  already cover `src/logging/` for every Go runtime, and the module
  already hosts the other runtime-wide packages (`profiling`,
  `buildreport`). A new module would need every one of those tables
  extended, and a table someone forgets reads as "fully deployed".
- Consequence: the module's `go` directive moved to 1.24.0 (client_golang's
  floor), and `shim-lock` followed.

## 5. VictoriaMetrics: Homebrew, launchd, port 8428, no minimum version

- Installed by its own `program` entry (`brew install victoriametrics`) and
  run by a `launchd_service` whose program is that installed command
  (`tools/install/requirements.sh` learned the `command` and `files` shapes for it).
- It listens on `127.0.0.1:8428`, the one fixed port in the design: no test
  ever starts it, so nothing can collide with it, and the skill needs one
  address to query.
- The entry carries no minimum version. The installer reads the first number
  in a program's version output, and `victoria-metrics -version` begins with
  its build date (`victoria-metrics-20260925-134715-tags-v1.153.0`), so any
  minimum would always pass. A check that cannot fail is worse than none.
- Its log goes to `$ZETTEL_HOME/log/victoriametrics.log` through
  launchd's standard out and error. launchd does not rotate it; VictoriaMetrics
  logs little at its default level, but the file is unbounded.
- Verified against the real v1.153.0 binary (outside the repo, in a temporary
  directory): the `%{ZETTEL_METRICS_ROOT}` placeholder resolves, the file
  targets are discovered, and a scraped series is queryable. That run found
  the target files' `program` label colliding with the build info's own
  (`exported_program`), so targets now carry `instance` alone.
- Not done on the owner's machine: installing VictoriaMetrics and loading the
  service. Both are outside the repository; `tools/install/requirements.sh install` (or
  `/install-zettel`) does them.

## 6. Vendor bytes are not counted yet: the owner's call

- The plan (step 7) and the owner's ruling put network counting in the shim.
- Verified: the vendor HTTP is made by the agent SDK's bundled `claude`
  child process (`src/shim/claude/src/sdk/real-query.ts`,
  `spawnClaudeCodeProcess`), not by the shim's Node process, so the shim has
  no bytes of its own to count.
- The two ways to count them:
  - a CONNECT proxy inside the shim that the child is pointed at through
    `HTTPS_PROXY`, counting tunnel bytes in both directions without
    decrypting. Accurate, userspace only, but every session's vendor traffic
    would then depend on it: a defect in it takes every session down;
  - per-process kernel network statistics, ruled out by the mbuf incident
    (`docs/design/protobuf-design/drop-vendor-traffic.md`).
- Decided for now: the contract's `vendor_traffic` is optional, no shim sets
  it, and the daemon publishes no traffic series rather than a zero. The
  proxy is a change to the vendor path of every session, so it waits for the
  owner.

## 7. The profile tool keeps its own 2-second sampler

- Plan said: the process collector replaces the `ps` sampler in
  `tools/diagnose/profile-zettel.sh`.
- Decided: both stay, each for its own question.
  - The profile session samples every 2 seconds for its 30-minute window
    and ranks individual processes, every WebKit process on the host
    included (its report tells the reader to close Safari for a clean
    reading). The metrics sample every 15 seconds, forever, and fold
    processes into Zettel's groups (a shim and its tools by workspace,
    only Emacs's WebKit).
  - Reading the daemon's `/metrics` every 2 seconds instead would make the
    profile depend on the metrics surface being on, and a profile taken on a
    daemon started without a metrics root would have no process table, with
    no honest substitute.
- What was consolidated instead: the profile report's latency budgets now
  come from `src/proto/vocab/latencies.json`, and `webfootprint` reads the
  kernel through the collector's reader.

## 8. Emacs reports no latencies yet

- The contract lets Emacs call `ReportLatencies`, and the plan named Emacs
  as a reporter.
- Every latency whose end Emacs sees is today measured elsewhere: a switch
  is measured by the page from the instant Emacs hands it
  (`zettel-workspace-webhost-note-switch`), and Emacs's CPU and memory come from
  the daemon's process collector. So no Emacs encoder for the rpc was
  written; the first Emacs-measured latency adds one to `src/emacs/lisp/rpc.el`.

## 9. Emacs's own restart is not timed

- Asked (2026-10-19): metrics for restarts, the whole process and each
  workspace.
- Every restart the daemon runs or sees end is timed: deploys and their
  phases, the daemon's boot, store and sidecar restarts, each workspace's
  session start, shim replacements and handover transfers. An editor's
  opening starts no session (owner ruling, 2026-10-28), so an Emacs relaunch
  times nothing here.
- Emacs's own launch and a deploy's `reload_elisp` end inside Emacs, which
  reports nothing yet (call 8). Timing them needs Emacs's encoder for
  `ReportLatencies` and new kinds, a contract change left for when a restart
  investigation needs them. A deploy's webview reload is already timed: the
  reloaded page reports `page_boot`.

## 10. A moved deploy is timed by its successor

- A deploy that hands the daemon over cannot see its own end: the outgoing
  daemon's footer says nothing after the transfer, and the successor says
  `updated`. So the successor times the deploy's `handover` and `total`.
- The deploy's start instant reaches it through the one thing the two
  daemons share, the intent manifest (`deploy_started_at` beside
  `written_at`), carried there by the deploy's ask
  (`rollout.Ask.DeployStartedAt`). Both instants are this host's wall clock,
  so the durations are directly comparable; the daemon never pairs a start
  from one process with an end from another by guessing.
- A handover or restart asked without the instant is refused
  (`rollout.ErrNoDeployStart`): only a deploy asks for either.

## 11. Restart histograms carry no workspace label

- Per-workspace restarts (`workspace_start`, `shim_restart`,
  `handover_transfer`) feed one histogram per phase without a `workspace`
  label, so a regression is read across every workspace at once and a
  closed workspace leaves no histogram behind.
- Which workspace was slow is `zettel_workspace_restart_last_seconds`, the
  latest duration of each phase per workspace, deleted when the workspace
  leaves the registry.

## 12. Each process run is its own set of series

- Found in the metrics loop of 2026-10-19: a handover's successor booted
  once and started 17 workspaces, and the stored history showed neither. Its
  boot counter (1) continued the old daemon's identical series, and its 17
  starts read as the old daemon's 18 dropping to 17, which no query counts.
- Cause: every target was labeled only by its program, so every process of
  a program wrote one series, while every counter starts from zero with its
  process. A restart was visible only when a counter went down.
- Decided: every target also carries `run`, the process's pid and start
  instant (`zettel/logging/metrics.Run`). Each run starts its own series
  from zero, which is exactly what `increase_pure` reads, and a version is
  joined to the series of its own run (`on(run)`).
- Cost: a program's series are minted again at each of its restarts, mostly
  the daemon's at each deploy. VictoriaMetrics keeps an ended run's series
  only as history, and the 30-day retention bounds it.

## 13. A surface pushes its final values when it closes

- Found in the metrics loop of 2026-10-19: two handovers in one half hour
  recorded no `handover_transfer` at all, and the deploys that moved the
  daemon recorded no `decide` phase.
- Cause: the outgoing daemon times both after the handover, and by then its
  target file names the successor, so the store never scrapes it again. The
  same loss hit every exit: whatever a process recorded after its last
  scrape went with it.
- Decided: closing a metrics surface pushes everything its registry holds to
  the store's import endpoint, labeled exactly as its scrapes are (`job`,
  `instance`, `run`). The endpoint and job are one installed file,
  `metrics/store.json`, which `src/daemon/reposcans` pins to the plist's port and
  `scrape.yml`'s job. A push that fails is recorded through the runtime's
  canonical logger and never holds the exit.
- Not chosen: keeping the outgoing daemon scraped until it exits. Its target
  file is the successor's from the takeover, and waiting on one more scrape
  would hold the exit for up to two scrape intervals for nothing a push
  does not already deliver.

## 14. Reconnects after a restart are timed by the daemon, per workspace

- Asked (2026-10-20): latencies across restarts and startups, hot reloads
  included: the time for every workspace to connect, each workspace's, and
  p50, p90 and p99.
- Built: `workspace_reconnect`, each workspace's host and webview streams
  coming back, timed by the daemon from the restart's start: a boot's process
  start (expecting every open, unhidden workspace), a handover's manifest
  (expecting the participants it names), or a webview reload's push
  (expecting each webview it was pushed to). A stream nothing expected (a
  switch, a page opened later) is not timed.
- The time every workspace took to come back is the slowest workspace's,
  the largest `zettel_workspace_restart_last_seconds` of the restart, so no
  separate "all connected" series exists to disagree with it. The skill's
  `--restarts` prints the mean, p50, p90 and p99 of every phase.
- Not timed: an elisp reload (Emacs keeps its streams across it, so there is
  no reconnect to time) and Emacs's own launch before it reaches the daemon
  (call 9).

## 15. A test run never writes the live metrics store

- Found 2026-10-20: between 15:17 and 15:40 UTC, 37 to 87 daemon runs
  reported at once and their shim counts summed to 2,523. They were e2e
  scenario daemons: Emacs passed them `zettel-workspace-daemon-metrics-root`'s
  default, the live root, so each advertised itself in the live targets
  directory (the store then scraped it instead of the person's daemon) and
  pushed its last values into the live history at exit.
- Decided: a daemon under the vendor guard (every test run, never a person's
  daemon, `envc.RequireTestRun`'s marker) refuses to boot with a metrics root
  outside its own temporary directory (`envc.RequireTestMetricsRoot`), so a
  test daemon writing the live store is impossible rather than merely
  unconfigured. The e2e Emacs settings set the root to nil.
- The polluted half hour stays in the store's history unless its series are
  deleted by run.

## 16. Workspace open and prompt echo are live latencies

- Asked (2026-10-20): fix `prompt_echo` and `workspace_open`, both profile-only.
- `workspace_open` is measured by the daemon, from `OpenWorkspace` arriving
  to it answering success. An open has started no session since 2026-10-28, so
  the answer does not wait for one. The editor's tab opening
  before the call reaches the daemon is not part of it: that span is
  Emacs's, and Emacs reports no latency of its own (call 8).
- `prompt_echo` is measured by the webapp from the instant Emacs stamps as
  the send command begins, which the daemon hands back on the web stream once the prompt's
  row is drawn (`docs/design/protobuf-design/runtime-metrics.md`, entry 8). A held
  prompt's row is not timed, since it draws when delivered; its card's first
  draw is `held_prompt_echo` (`docs/design/protobuf-design/prompt-stage-timing.md`).

## 16. A session's start is timed step by step

- Asked (2026-10-20): very solid visibility into every area of startup.
- Found: `workspace_start` timed a bring-up's session start as one number,
  and a wake's p99 was 221 s with nothing to say where it went.
- Built: `session_start`, timed inside the session fleet, so every start is
  covered whoever asked for it: the shim (spawned, adopted or reused, until
  its first healthy diagnostics), each wait for a vendor-start slot, each
  StartSession attempt, the watches, and the whole start.
- Each step is its own duration rather than a time since the start began,
  so the slow step is read off directly. A start parked at its cold gate
  records no total, since it is neither up nor failed, and a step cut short
  by a stand-down this daemon ordered is not timed.

## 17. Emacs's own startup is timed, milestone by milestone

- Asked (2026-10-20): very solid visibility into every area of startup.
- Supersedes the part of call 9 that left Emacs's launch untimed.
- Built: `editor_start`, four milestones each timed by Emacs from its own
  process start (`before-init-time`): its init files loaded, the first
  daemon link, the startup's first tab open, and every tab open. The cause
  says whether this Emacs spawned the daemon or linked to one running.
- Reported once the startup's open ends, as one batch in
  `ReportLatencies`, kept and resent on the next link-up until a daemon
  acknowledges it (`docs/design/protobuf-design/runtime-metrics.md`, entry 9).
- Not timed: an elisp reload, which is no new startup, so the milestones
  survive it.
- Its base, its milestones and its buckets are call 20's since 2026-12-24.


## 18. Every phase of a deploy is timed, and what no phase covers is a phase of its own

- Asked (2026-11-30): every phase of a deploy timed and queryable, nothing
  between them uncovered, and the glue itself visible.
- Built, each beside what was already measured and never over it:
  - `deploy`: `setup` (commit to the build's start), `gap` (what no other
    phase covers), `queued` (a landing's wait for its deploy) and
    `landed_total` (landing to `updated`).
  - `deploy_install`, one row per artifact installed, and `deploy_decide`,
    one row per step inside `decide`.
  - `service_restart` for the holder, learn, tests, persistent-wifi,
    watcher, login, chess board, news digest and launcher, which only the
    store and the sidecar had.
  - `zettel_deploy_mediator_activity_seconds` (`testing`, `fixing`,
    `landing`) and `zettel_deploy_hold_seconds`.
- `build` is timed from the build's own start. It was timed from the deploy's
  commit before, so it included the glue now in `setup`; a deploy's `build`
  from before this change reads longer than its after, by the setup.
- A moving daemon's `gap` is stated by the daemon that moves, over what its
  five phases left from the commit to the decision. Its time after the
  decision is the successor's `handover`, which already spans it, so the
  successor adds no gap of its own and the manifest carries only the
  landing's wait.
- The buckets are the merge queue's (`mergeBuckets`) for the mediator
  activity and the hold, and the restart series' own for every deploy row:
  none needed a new set, since each lies inside the measured range of the
  series it joins.
- An escalation is not its own activity. The check's record keeps no
  instant for the escalation (adding one is a schema migration of the
  merge queue's repository row), so the time the queue waits on the user is
  the `escalated` rows of `zettel_deploy_remediation_chain_seconds`, whose
  chain ends when the user releases the queue.
- The queue's hold for a deploy is two existing series, each from its own
  start: the deploying merge step (landing teardown to the check's end) and
  the chain (first deploy to the queue advancing). Neither was duplicated.

## 19. A start's compaction is not its vendor start, and a create or open is timed step by step

- Asked (2026-12-23): the stored timings of creating, opening and starting a
  workspace say where the time went.
- Found: `session_start`'s `vendor` read 22 s at p90 for `resume`, because the
  summary a compacting start asks for first was timed inside it. Every resume
  that compacted nothing took under 5 s.
- Built: `compaction` is a phase of its own under the start's own cause, and
  `vendor` is the attempt's StartSession calls alone, with their own outcome;
  the daemon's reads and writes around them are in `total`, so a slow database
  never reads as a slow vendor. A `relaunch` and a `cold_answer` record no
  `total`, compacted or not, so theirs are in no phase. An attempt that asks again (a cold refusal the
  daemon pays) is still one observation of each, and one that failed before its
  StartSession has no `vendor`. The `total` of a start that compacted is
  recorded under the cause `compacted`, so the other causes' totals compare
  starts of one kind. A carried conversation's summary counts as a compaction:
  it is the same call at the same point, and costs the same.
- Departs: `total` by cause means something else from this change on, since
  compacting starts left `resume` and the rest. `total` without `cause` is the
  figure that compares across it.
- Built: `zettel_workspace_step_seconds`. A timer is in exactly one step at
  every instant, so the steps add up to the total by construction and a gap
  is the step `other`, not a difference to notice. A step that did not run has
  no observation, so a step's quantile is of the operations that ran it.
- `worktree` and `held` say only what happened: a create whose worktree could
  not be cut reads `none`, and so does one that could not be held.
- A held create is timed whole, its wait a step of its own, since that is how
  long its requester waited; the `held` label keeps it out of the figures that
  are about the daemon's own work.
- Not built: the user's key to the opened tab, which only Emacs sees. It was
  handed to the workspace that holds those files.

## 20. A start of the app is timed from its opening to its first page painted

- Asked (2026-12-24): one metric from the moment the app is opened to the
  moment the person can work, with a phase for each part.
- The base is the kernel's start of the Emacs process, not `before-init-time`,
  which comes after the app's starter program, the start script and Emacs's own
  launch. The kernel is asked a second after the startup ends: asking took up
  to 35ms the first time, and the startup must not pay for being measured. When
  the kernel does not say, nothing is reported and the record is an ERROR.
- Four phases were added to `editor_start` rather than a metric of its own:
  `emacs_started`, `configured`, `zettel_loaded` and `first_page`. The four that
  stood keep their names, so their history stays under them with a step at the
  change of base.
- `first_page` is timed by the page. Emacs asks the page once it is drawn and
  shown, and the page answers with the wall clock of the second animation frame
  after, the rule a switch is timed by. It can be early by one redisplay of
  Emacs, which puts the page's view in the window. A page the person left first
  is not timed, since what they waited for was another page. Nor is one they
  switched to for themself before the start landed on it, one removed, one held
  back at a cold gate, or one whose frames came more than 2s after the ask
  (2.6 times the 760ms a switch takes at the 99th percentile): a window behind
  another app's has no frames, so its paint is when the person came back. That
  also leaves out a start whose Emacs froze for 2s right there, which its stall
  records show.
- A start whose clock did not hold is dropped whole, not corrected. On
  2026-12-20 a start was recorded as 50,160s: the Mac had booted with its clock
  about 14 hours slow, and the clock was set forward while Emacs loaded its
  configuration. No sleep was logged, and the daemon was not running yet, so
  the sleeps it watches for (`hoststall`) could not have said so. The kernel
  can, afterwards: it stamps a process's start on the wall clock and on the
  clock that stops in sleep and that nothing sets, and the two ages differ by
  what was slept or set. Which milestones it fell before is not known, so
  nothing can be subtracted.
- The daemon checks, not Emacs, because Emacs Lisp cannot read that clock.
- A start reported after a later sleep (the daemon was down for it) is dropped
  too, though its milestones may be right. That is rare, and one start lost is
  better than one wrong.
