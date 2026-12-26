# Daemon decomposition: the design

The plan of area 10, kept by the workspace `daemon-decomposition`. It replaces
sections 1.3, 1.4 and 7 of `docs/investigations/2026-11-26-daemon-refactor-plan.md`,
whose other sections still hold. Every figure was measured on 2026-12-23 unless
it says otherwise. `./blast_radius.py` beside this file measures them again in half
a minute, replaying the daemon commits of the last four weeks against the
checkout's own import graph.

## 1. Where the cost is

CPU of the `daemon` suite over 30 days of merge gates, 460,000 CPU-seconds:

| Part | Share |
| --- | --- |
| The integration tests, one package that links the whole daemon | 66% |
| Compiling and linking the test binaries | 15% |
| `internal/wsm`'s unit tests | 6.5% |
| `internal/merge`'s unit tests | 2% |
| Everything else | about 10% |

What one commit reruns, over 340 commits:

| | Median | 90th percentile | Mean |
| --- | --- | --- | --- |
| Test packages, of 263 | 34 | 77 | 40 |
| Their unit-test CPU-seconds, of about 200, by the old count (section 4) | 67 | 185 | 88 |
| Integration tests, about 480 CPU-seconds | whole, on 96% of commits | | |

So the largest gain is an integration suite cut into suites that each link one
component. Narrowing unit tests is worth less by itself, but it needs the same
work: a component's suite is only as narrow as what the component links.

## 2. What couples the components

1. **Types, not behavior.** The uses of one component's package by another were
   classified with `go/types`. They are nearly all struct types, constants and
   interfaces, with a few pure functions. Live behavior already goes through
   interfaces that `cmd/zettel/graph.go` connects. The cycle can therefore be
   broken by moving declarations into small contract packages, with no redesign.
2. **The state client is the hub.** `wsm.DB` is one interface of 465 methods,
   and 64 packages import its package. Of the 68 commits that changed something
   of `wsm` that others use, 44 changed that interface. The next is the
   `Workspace` struct, with 13.
   - It is the only thing that would rerun a feed suite on 54 of the 114 commits
     that reach one, and a footer and topbar suite on 47 of 118.
   - Contract packages for the other components, made without this, leave a turn
     path suite at 62% of commits instead of 64%.
3. **The tables are separable.** Of the 465 methods, about 27 write tables of
   more than one group below, once two hooks that every write runs are set aside.
   64% of the commits touching `wsm` stay in one group.
4. **The foundation is clean.** 40 packages that everything may import, and none
   imports a component. The other twelve components are all in one import cycle.

## 3. The target

From the bottom up. A package imports only from the rows below its own.

| Layer | What it holds |
| --- | --- |
| Foundation | leaves: ids, logs, clocks, git, sockets |
| Rows, `internal/state/<group>state` | the row types, constants and sentinel errors of one group of tables |
| Contracts, `internal/<component>api` | the values and pure functions one component offers the others |
| Stores | one package per group of tables, over one shared connection |
| Components | the implementations, imported only by the composition |
| Composition | a module's own constructor, such as `internal/turnpath`, and `cmd/zettel` |

The table groups: registry, session, prompt, merge, deploy check, view, account,
notice.

Rules of the design:

- A rows package is named `sessionstate`, `mergestate` and so on. `session` and
  `merge` alone are already a package or a variable in 139 of the files that
  import the state client, and every one would need an import under another name.
- A consumer declares the narrow interface it needs of the state client, with
  its own rows' types in it. Nothing but the composition names the whole client.
  The same holds for every component: its contract carries no `Resolver` or
  `Queue` interface, since one shared interface reruns every consumer each time
  one of them needs a method. Consumers use few of them (measured 2026-12-23):

  | Used by | Sidebar | Footer | Feed | Prompt queue |
  | --- | --- | --- | --- | --- |
  | workspace verbs | 10 | 13 | 18 | 12 |
  | server | 7 | 3 | 30 | 10 |
  | merge | 4 | 1 | 4 | 6 |
  | prompt queue | 3 | 7 | 13 | |

- A contract package, rows included, imports the foundation and other contracts
  only, and does no I/O. `daemon/components.json` lists the contracts, and a rule
  test holds both.
- Reading a row that an older build stored in a shape since retired stays with the
  store, and so does the form a row is stored in. Carrying one forward can need
  the code that draws it, which no contract may import.
- No contract imports generated Connect code, which `test-builds` measured at 70
  to 160 MB of archive for about 12 MB of code. It reaches the components through
  about ten client packages (`shimclient`, `learnclient`, `rollout` and others),
  so each client's errors and values go in a contract, a consumer declares the
  calls it makes, and only the composition links the client.
- One database, one connection and one layout version stay. A transaction over
  two groups is written in one place, over both stores, never as two calls. The
  tables' groups are a boundary of code, not of the file.
- A rule that must hold after every write to a group's tables belongs to that
  group's writer. Today every write of any table runs the registry's removal of
  empty subsections (`wsm.store.writeTx`). It moves to the registry's writer,
  which must then be the only writer of `workspaces`. A rule test holds that.
- An implementation package is closed: `daemon/components.json` names who may
  import it, and a rule test refuses any other.

## 4. The order

**The replay's CPU figures read too high until step g.** It added up the mean of each
of a package's chunks, taken over gates that cut the package into different numbers of
chunks. Counted one gate run at a time, over the same 452 commits, the mean is 70.5
CPU-seconds a commit and not 110.4, and the median 47 and not 84. The CPU figures of
steps a to f below, before and after alike, are by the old count, and so are those of
2026-12-23 in sections 1 and 5. Compare them only with each other. The counts of test
packages are not affected.

**Measured again on 2026-12-26, with the row types split out of `internal/wsm`.**
Three packages now cost 70% of the unit-test CPU a commit reruns, because
integration tests moved down into them. Of 390 commits, `internal/merge` (85
CPU-seconds a run) reruns on 305, and 174 of those edit nothing in it: they edit
the views and the prompt queue, which it links for plain values. So the order is
now by CPU, not by who imports the store:

| Step | Mean unit CPU a commit | Test packages, 90th percentile |
| --- | --- | --- |
| Before a | 182 | 87 |
| a. Merge, deploy and rollout link no view, prompt queue or drain. Done, see below | 158 | 87 |
| b. Every package names the rows' own packages, not `wsm.X`. Done, see below | 181 | 74 |
| c. Tests that open the store leave the packages, and none names `wsm.DB`. Its production half is done, see below | 172 | 69 |
| a, b and c together | 142 | 69 |
| d. The server links none of the packages it answers for. Done, see below | 122, from 134 over the later commits of c | not simulated |
| e. No component links another's implementation. Done, see below | 113, from 121 over the later commits of d | not simulated |
| f. Shared packages carry only what their users need. Done, see below | 111, from 113 over the later commits of e | 64, from 83 |

The rows are simulated (`blast_radius.py --cut`, and `--costliest` for the
packages that lead). a came first. b was made at once by a program, on 2026-12-26,
while the merge queue was almost empty. After a, what leads
is `internal/wsm`'s own tests (40 CPU-seconds a commit) and `internal/merge`'s,
rerun for their own edits. Splitting the first is step 4, and step g weighed the second.

**Step a is done (2026-12-26).** Both layouts replayed over the same 390 commits,
one after the other, so on the same measured costs:

| | Before | After |
| --- | --- | --- |
| Mean unit CPU-seconds a commit | 184.1 | 163.2 |
| Median unit CPU-seconds a commit | 172 | 133 |
| Median test packages a commit | 39 | 34 |
| Commits that rerun `internal/merge` | 78% | 58% |
| Of them, those that edit nothing in it | 174 of 305 | 97 of 228 |
| Commits that rerun `internal/deploy` | 66% | 51% |
| Commits that rerun `internal/rollout` | 61% | 44% |

What they shared is now in `internal/mergeapi`, `internal/promptapi`,
`internal/sessionapi` and `internal/sidebarapi` (`merge-contracts.tsv`), and
`apart` in `daemon/components.json` keeps it so. The store leads what still
reruns `internal/merge`, which is steps b and c. Two ties were left, because
cutting them saves almost nothing:

- `internal/rollout` and `internal/rostermirror` import `internal/resolve/ladder`:
  0.3 CPU-seconds a commit. It imports `internal/state/promptstate`, for a row
  type, and the protos alone, so no other view comes in through it.
- `internal/drain`'s own tests import `internal/resolve/sidebar` for the rule that
  folds the tab bar: 0.4 CPU-seconds a commit.

**Step b is done (2026-12-26).** A program repointed the 77 packages that imported
the store, about 950 files. Both layouts replayed over the same 419 commits, one after
the other (`blast_radius.py --window 1d --costliest 6`):

| | Before | After |
| --- | --- | --- |
| Test packages a commit, mean | 48.2 | 42.8 |
| The same, 90th percentile | 88 | 75 |
| The same, median | 34 | 34 |
| Unit CPU-seconds a commit, mean | 134.1 | 134.1 |
| Packages that import `internal/wsm` | 77 | 32 |

The median and the CPU did not move, and were not expected to: what still imports
the store names `wsm.DB` or opens it in a test, and the costliest packages are
among them. That is step c. Five packages are tied by less: `internal/deploy` and
`integration` by `LayoutVersion`, which is read off the list of layout steps,
`integration/harness` by that and the names of two test variables,
`internal/resolve/feed` by the reading of a stored feed row, and
`internal/wsrecord` by a test's option.

What moved first is in `state-rows-2.tsv`: the plain values that alone still tied a
package to the store. Those about the database's file are in
`internal/state/filestate`, a package of its own.

**Step c's production half is done (2026-12-26).** No package but the composition
imports the store in production: `cmd/zettel`, `cmd/zettel-wsm-probe`,
`internal/turnpath` and the test helpers that open it. Each other package declares
the methods it calls in a `state.go` of its own, and an observer of the store's
writes answers only the writes it watches, which the composition puts in front of
the whole client (`wsm.Beneath`). Both layouts replayed over the same 421 commits
(`blast_radius.py --window 1d --costliest 6 --until a3cd4c0ca7`):

| | Before | After |
| --- | --- | --- |
| Test packages a commit, mean | 43.0 | 41.0 |
| The same, median | 34 | 32 |
| The same, 90th percentile | 75 | 77 |
| Unit CPU-seconds a commit, mean | 134.6 | 131.8 |
| The same, median | 109 | 109 |
| Commits that rerun `internal/deploy` | 53% | 44% |
| Commits that rerun `internal/server` | 93% | 90% |
| Packages that import the store outside their tests | 24 | 7 |

The 90th percentile rose because two packages gained tests, which the widest
commits rerun. The step saves far less than its row in the table above, and than
the 15 packages at the median and 47 at the 90th percentile it was started for.
Those came from `--cut`, which drops every import that *reaches* the store, so
naming many packages at once also cuts the components from each other.
`--cut-edge` drops only the import of the store itself. What reruns most packages
is that the components still link one another, not the store.

Thirteen packages' tests still open the store. Cutting every one of them would
save 1.7 packages and 6.5 CPU-seconds a commit (39.3 and 125.3 remain), and they
were left, each tie with its number from `--cut-edge`, by the old count:

| Tests of | CPU-seconds a commit | Test packages a commit |
| --- | --- | --- |
| `internal/merge` | 4.3 | 0.1 |
| `internal/rollout` | 1.0 | 0.1 |
| `internal/prwatch`, `internal/slackwatch`, `internal/watcherserver`, `internal/watcherstore`, through `watcherstoretest` | 0.7 | 0.9 |
| `internal/boot`, `internal/drain`, `internal/gather`, `internal/logsites`, `internal/promptqueue`, `internal/workspace`, `internal/wsrecord` | 0.4 | 0.7 |

- `internal/merge`'s fake hands the deploy checks and the remediation finishes to
  the real store, so that its tests keep the store's own rules: 70 methods, which
  782 of its tests write through. Another version of those rules in a fake would
  drift from the first. Its tie is the only one that costs much, 3.3 CPU-seconds a
  commit by the present count. Step g weighed sending the deploy checks to a package
  of their own, whose tests would then hold it, and left it.
- `internal/rollout`, `internal/boot` and `internal/drain` run every test on the
  store's leases and serving claims, which are what those tests are about, and
  some on two handles of one file.
- A small package's tests are not worth a package of their own: that package
  reruns in place of the first one, so the count stays, and there is one more
  binary to link.

`components.json` names all thirteen (`closedButForTests`): nine for the store
itself, and the four Watcher packages for `watcherstoretest`, which is closed like
the store. So no other package's tests join them, and none of theirs brings the
store back into production. `moved.go` stays: branches
cut before the repoint are still open, and the store's own code uses its names.

**Step d is done (2026-12-26).** `internal/server` and its tests link none of the
packages they only answer for: the merge queue, the workspace verbs, the views, the
prompt queue and handler, the session watcher, deploy, rollout, drain, the shim
client, the recorded metrics, the desktop notifier, the network's standing and the
bring-up. Both layouts, step c's and this one, replayed over the same 421 commits,
one after the other, so on the same measured costs, which are not step c's
(`blast_radius.py --window 1d --costliest 6 --until a3cd4c0ca7`):

| | Before | After |
| --- | --- | --- |
| Test packages a commit, mean | 41.0 | 37.8 |
| The same, median | 32 | 25 |
| The same, 90th percentile | 77 | 79 |
| Unit CPU-seconds a commit, mean | 128.4 | 116.9 |
| The same, median | 107 | 92 |
| Commits that rerun `internal/server` | 90% | 50% |

It is edited itself on 30% of them. The 90th percentile rose because the contracts
have tests of their own, which the widest commits rerun.

- Values, sentinel errors and pure functions are in the contracts
  (`server-contracts.tsv` and `server-contracts-2.tsv` to `-6.tsv`), new for the
  workspace verbs, the views, deploys, the metrics, the Mac, its network and the
  Wi-Fi service.
- What the server calls it declares in `collaborators.go`, each interface with the
  methods it calls and no others. `cmd/zettel` passes the packages in.
- `internal/forkpeer` and the server's other light helpers name the contracts too,
  since what they link, the server links.
- `apart` in `daemon/components.json` keeps it so.

The ties left, each with what cutting it alone would save (`--cut`):

| `internal/server` through | CPU-seconds a commit |
| --- | --- |
| `internal/pageheld` | 0.2 |
| `internal/procmetrics` | 0.2 |
| `internal/loginrpc`, which starts the login service through `internal/servicemain` | 0.2 |
| `internal/lifecycleconfig` | 0.1 |
| `internal/chat`, which reads `internal/resolve/viewbind` | under 0.1 |

**Step e is done (2026-12-26): no component links another's implementation.** The
merge queue, the four views, the prompt queue and handler, the workspace verbs,
deploy, rollout, drain, the session watcher and the shim client are imported by the
composition alone: `cmd/zettel`, `internal/turnpath`, the integration suite and the
test helpers made for them. Both layouts replayed over the same 436 commits, one
after the other (`blast_radius.py --window 1d --costliest 6 --until cd927115e1`):

| | Before | After |
| --- | --- | --- |
| Test packages a commit, median | 26 | 15 |
| The same, mean | 38.7 | 31.3 |
| The same, 90th percentile | 80 | 83 |
| Unit CPU-seconds a commit, median | 101 | 82 |
| The same, mean | 121.0 | 113.4 |
| Commits that rerun `internal/merge` | 59% | 57% |
| Commits that rerun `internal/deploy` | 44% | 34% |
| Commits that rerun `internal/server` | 50% | 53% |

- The median was simulated at 10 and came out at 15. Dropping an import in the
  simulation leaves nothing in its place. In the tree a contract takes its place,
  and a commit that changes the contract's values still reruns every package that
  names them.
- The 90th percentile rose because six more packages have tests, most of them
  contracts, which the widest commits rerun. Those commits edit the contracts and
  the rows themselves, `state/workspacestate` first, and the logger. Step f took it
  from there.
- Values, sentinel errors and pure functions are in the contracts
  (`component-*.tsv`), new for the shim (`internal/shimapi`).
- What a component calls of another it declares in its own `collaborators.go`, and
  `cmd/zettel` hands it the real one. A view lists what the session watcher tells it
  in `watchersink.go`.
- `internal/shimclient` returns connections and streams, which two components hand
  to a third. `cmd/zettel/shimconnections.go` reads a connection under the other's
  interface, and a stream is an alias of its two methods, so neither needs a
  wrapper. The build fails where the real connection stops answering an interface.
- `internal/heldsubmit` is gone: what it joined is joined in `cmd/zettel`.
- `internal/boot` and `internal/handover` are not composition. Both declare what
  they call, and only `cmd/zettel` imports them.
- `closed` in `daemon/components.json` keeps it so, test imports included.

The ties left, each with what cutting it alone would save (`--cut-edge`). None moves
the median or the 90th percentile:

| Tie | Test packages a commit | CPU-seconds a commit |
| --- | --- | --- |
| `internal/boot`, `internal/cachelapse`, `internal/drain` and `internal/rollout` import `internal/bringup` | 0.1 | 0.2 |
| `internal/workspace` imports `internal/cachelapse` | under 0.1 | 0.1 |
| `internal/scenariogolden`'s tests import `internal/resolve/feed` and `internal/sessionwatcher` | 0.2 | 0.1 |
| `internal/promptqueue`'s tests import `internal/resolve/feed` | 0.1 | 0.1 |
| `internal/resolve/sidebar`'s tests import `internal/resolve/footer` | under 0.1 | 0.1 |
| `internal/resolve/footer`'s tests import `internal/resolve/topbar` | under 0.1 | under 0.1 |

The component groups of section 6 still form one import cycle, through small
packages filed under one component that others use as leaves, such as
`internal/promptorigin`, `internal/health` and `internal/netstate`.

**The measure of a cut (owner ruling, 2026-12-26).** Parts are separated so that a
change to one does not rebuild and retest the others. A change to a part's API
should reach only the parts that call it, whatever process each runs in. A part
becomes a process once its changes mostly stay inside it, not before.

Measured that day over four weeks of landings, on the layout of step e:

- 74% of the landings that edit the merge queue edit another component's code
  too, and 37% of its single commits. For most other components it is about 90% of
  landings. The queue's database code is in the state component, its request
  handlers in the server and its section of the sidebar in the views.
- A test is keyed on the messages its code names and on what holds them, not on
  whole packages, so splitting a protobuf package saves no test. The replay counts
  them (`protobuf_replay.py`). `--check-records` holds it to the runner's own
  records: 289 of 303 test packages had exactly the messages the runner recorded,
  and it gave none too many.

**Step f: shared packages carry only what their users need.** Done on 2026-12-26.
Both layouts replayed over the same 451 commits, under the runner's present rule for
names (`blast_radius.py --window 1d --costliest 6 --until c3539a5f88`):

| | Before | After |
| --- | --- | --- |
| Test packages a commit by Go alone, median | 15 | 15 |
| The same, mean | 31.8 | 27.3 |
| The same, 90th percentile | 83 | 64 |
| Test packages with protobuf counted, median | 23 | 21 |
| The same, mean | 36.4 | 31.0 |
| The same, 90th percentile | 88 | 69 |
| Unit CPU-seconds a commit by Go alone, median | 79 | 79 |
| The same, mean | 112.9 | 110.5 |
| Unit CPU-seconds with protobuf counted, mean | 121.4 | 119.5 |
| Commits that rerun `internal/deploy` | 34% | 23% |

- The CPU hardly moved, because `internal/merge` and `internal/wsm` cost 74 of the
  120 CPU-seconds, and both still read nearly every row.
- What paid was not a split by subject. In each shared package a few names were used
  by many and the rest by `internal/merge` and `internal/wsm` alone, and most ties
  between packages rested on one or two names. Those few names went to small packages
  that import none of what they left (`shared-*.tsv`).
- Each part's worth is what the replay loses with that part alone undone, computed
  while a name in a Go comment still counted:

| Part | Mean test packages | 90th percentile |
| --- | --- | --- |
| Values several rows hold, `state/rowvalues` | 2.0 | 8 |
| A merge's step and facts, `internal/mergefacts` | 1.9 | 5 |
| What a view shows that no workspace's row tells, `state/displaystate` and `state/faultstate` | 0.7 | 5 |
| Whether a workspace is on screen, `state/onscreenstate` | 0.4 | 0 |
| What a failed turn means, `internal/failureclass` | 0.3 | 1 |
| A held prompt submitted again, `internal/heldretry` | 0.2 | 1 |
| `internal/health` asks for a workspace's directory, not its row | under 0.1 | 2 |
| Two tests name the generated file they read, instead of a message's parent file, which counts as naming every message the test links | 0.6 | 1 |

Not cut, each with what cutting it alone would save:

| Tie | Mean test packages |
| --- | --- |
| `state/workspacestate` split further into family, repository, space and the rest: half of the landings that edit it edit the `Workspace` row, which is what everyone reads | 0.0 |
| `internal/feedid` names `frontend.v1.FeedRow` for `RootCardRow` | 0.1 |
| `internal/metricsapi` reads the whole service's methods, to know a stalled one's name | 0.3 |
| The same with the three others that name the whole service (`internal/promptroute`, `internal/configmonitor`'s test, `internal/rostermirror`) | 0.9 |
| `internal/sessionapi` names the messages of the history page | under 0.1 |
| The tests of `internal/resolve/footer` and `internal/watcherpass` look messages up by name, which counts as naming all they link | 0.2 at most |
| `state/mergestate`'s stored test output, `state/sessionstate`'s turn start, `internal/mergeapi`'s queue status | 0.0 |
| `internal/workspaceapi`'s creation job | 0.1 |

**The logger stays whole.** `internal/dlog` is linked by more than half of the test
packages: 14 landings in four weeks edited its production code, and each reran 166
of the 306. About 10 of the 18 that edited it at all, tests included, changed only how
its files are written, kept and rotated. A package of their own for those would save
about 3.6 test packages a commit. It is not done, for two reasons:

- Those functions write about 20 records of their own. A record's `site` key is made
  from its function's package (`logging-contract.md`, "Log sites"), so a move gives
  each a new key and cuts it from its history. The contract of
  `daemon/AGENTS.md` allows no such change to a record. `OWNER-TODO.md` asks for it.
- `dlog.Logger` is sealed by methods without a public name, which is what keeps
  logging to one function. Whatever builds a logger stays in its package.

**Step g as planned is dropped (2026-12-26).** It was to give the merge queue its own
storage, request handlers and sidebar section, judged by the share of its landings
that stay inside it. Counting the files named for the queue in those components as
its own takes that share from 24% to 25% of its 145 landings. Counting the whole
state component, server and views as its own takes it to 39%. Its single commits
stay inside 59% of the time, so what leaves it is mostly features that need several
parts, and landings that hold several changes. 3 of the 125 landings that edit the
store edit its merge files alone, so moving those saves no test either. The replay
still prints the share, and it is no longer what a step is judged by: the CPU a
landing reruns is.

**Why the dearest tests rerun**, over 452 commits:

| | CPU-seconds a run | Commits that rerun it | It was edited | Its tests alone were | Only what it links was |
| --- | --- | --- | --- | --- | --- |
| `internal/merge` | 35 | 259 | 134 | 20 | 105 |
| `internal/wsm` | 50 | 162 | 112 | 21 | 29 |
| `internal/server` | 12 | 239 | 122 | 17 | 100 |

If every test reran only when its own package is edited, the median commit would
still cost 35 CPU-seconds of the 47 it costs now.

**Step g: the merge queue is not divided (2026-12-26).** It was designed in parts and
simulated, no part pays, and no code moved. Of the 70.5 CPU-seconds a commit reruns, the
best part saves 1.0 and all eight together 2.1, with the tests on the real store as now.
Freeing tests of the real store saves more, 3.4 with one part and 5.5 with all eight, and
was declined for the reasons below. All figures here are by Go alone, over the 452 commits
of `blast_radius.py --window 1d --costliest 6 --until 21c708cdf3`.

Why so little: of the 259 landings that rerun `internal/merge`, 105 edit only what it
links, and 100 more edit it together with something it links. A part that links that too
reruns as before. Only 54 edit the package alone, 4.2 CPU-seconds a commit. Of those, 27
to 51 stay in the core whatever part is taken out, and so spare only the part's few tests.
At most 10 stay in a part and spare the core's many.

The parts, each by the files it would take. "Core" is what stays:

| Part | Lines | Landings that spare the core's tests | Core calls it, it calls the core | Its fields of `orchestrator` and `run`, those the core uses too | Saves, CPU-seconds a commit | With the part's tests on a fake store |
| --- | --- | --- | --- | --- | --- | --- |
| The test gate and its remediation | 4,349 | 10 | 53, 91 | 35, 30 | 1.0 | 1.6 |
| Of it, only the reading of a gate's output | 1,882 | 7 | 35, 12 | 7, 7 | 0.6 | 0.8 |
| The queue's order and standing | 4,827 | 1 | 63, 104 | 52, 38 | 0.6 | 1.2 |
| The deploy checks and production checks | 3,903 | 0 | 34, 38 | 8, 3 | 0.3 | 0.6 |
| The git work and the chain | 3,794 | 1 | 84, 111 | 62, 56 | 0.3 | 0.5 |
| Batching | 3,477 | 1 | 55, 103 | 32, 27 | 0.3 | 0.5 |
| Nested landings and the bubble's tabs | 2,266 | 1 | 79, 34 | 23, 23 | 0.2 | 0.4 |
| The deploy stage of a landing | 1,318 | 0 | 29, 42 | 21, 18 | 0.1 | 0.3 |
| The deploy checks and production checks, if the core's tests then use a fake of them and leave the store | 3,903 | 43 | 34, 38 | 8, 3 | 3.4 | |
| All eight: the gate, the order, the checks with the leads' fixes, git, batching, the bubble, the deploy stage, and the run itself | all | | 536 calls between parts | 158, 84 used by two parts or more | 2.1 | 5.5 |

- How it was simulated: each function, method and value by the file that holds it, from
  the type checker, over the same 452 commits. Types, constants and variables that two
  sides name were taken into a contract, and an edit of one reruns both. The tests of a
  file follow it, at an equal share of the CPU for each that builds an orchestrator
  (1,955 of 2,285). An edit of a method's signature is not counted, nor is the test
  binary each part adds, so the parts save somewhat less than this.
- On a fake store, the last row has no part's tests open the real one, and that alone is
  3.4 of its 5.5.
- `blast_radius.py --divide PACKAGE` climbs from 40 random cuts in two by file to the one
  that fits the same landings best, with nothing shared, the contract free and every test
  at the same cost. It counts the reruns that the package's own edits cause, and not what
  a half saves by linking less. It finds 1.8 for `internal/merge`, 2.4 for `internal/wsm`
  and 0.4 for `internal/server`, each a list of files that belong together only in those
  four weeks.

What stands in the way, beside the saving:

- **The locks.** `orchestrator.mu` is taken by 163 functions, in all eight parts, and
  `run.mu` in six. More than half of the two types' fields are used by two parts or more,
  so no part could own either lock before those fields were divided too. The locks that one
  part does own are the small ones: the cold gate's, the drops', the pauses', the
  mediators', the production briefs' and the leads'.
- **The logs.** 491 of the 1,648 functions write a record, and they hold 18,374 of the
  34,002 lines in functions. A record's key is made from its function's package
  (`logging-contract.md`, "Log sites"), so they stay in `internal/merge`, and with them the
  heart of every part. 4 landings of the 452 edited only functions that write none. This
  is not what decides it, but for the deploy checks below: the savings above assume that
  every function may move.

**Its tests keep the real store.** The tie costs 3.3 CPU-seconds a commit, more than any
part saves by itself. 43 landings rerun the tests for it alone, 34 of them editing `internal/wsm`.
It is not cut either:

- The deploy checks and production checks would hold it in a package of their own, and
  the rest would rerun 43 times less: 3.4 in all. But 74 of their 161 functions write
  records, so they cannot move, and about 600 tests of the rest, which reach the store
  through a landing, would need a fake of that package. `OWNER-TODO.md` asks for it.
- Splitting the store by tables would help less than it seems: 23 of the 43 edit its
  shared layer, which every store would link. 2 edit the tables of merges and deploys.

**What does pay is a cheaper run.** `internal/merge` and `internal/wsm` are 38 of the 70.5
CPU-seconds, and every 10 CPU-seconds taken off a run of `internal/merge` save 5.7 a
commit, more than all eight parts. That is the work of `test-pruning` and
`test-shared-setup`. Weigh the division again when `--divide` finds much more than it does
now, when the owner allows the checks' records new keys, or once a run costs far more.

Three steps were weighed again the same day and do not go ahead as planned:

- **Component suites (step 3) are dropped.** `test-tier-moves` left about 45
  integration tests, and the suite costs 52 CPU-seconds a gate (the last four
  hours of 2026-12-26), where the last twelve averaged 603. Those tests are boots,
  handovers and process deaths, which need the whole daemon, so a cut could save
  at most half of 52.
- **The split of `internal/wsm` into stores (step 4) waits.** 56 of the 115
  commits that edited the package in four weeks touched its shared layer
  (`migrate.go`, `schema.go`, `open.go`, `serving.go`, `conn.go`), which every
  store would rerun for, so at most half of its 18 CPU-seconds a commit can go. The
  best cut in two would save 2.4 of its own edits' reruns (`--divide`).
  `test-shared-setup` and `test-pruning` are making the same tests cheaper. Weigh it
  again with their result.
- **`internal/merge` is not split by moving declarations.** Two types,
  `orchestrator` and `run`, own 26,000 of its 44,800 lines, so a split is a redesign
  of the queue. Step g designed one, and it does not pay.

The steps as first planned, whose content still holds:

1. **State contracts.** Rows by group, and narrow interfaces at every consumer.
   This lands first, because every other suite's narrowness depends on it.
2. **Component contracts**, in independent landings, dearest first by what
   `test-builds` measured each package's importers cost to recompile, weighted by
   how often landings change it (CPU-seconds per landing): the sidebar (23), the
   workspace verbs (19), merge (17), the footer (7), the feed (7), the server and
   the prompt queue (6 each). `internal/wsm` costs 34, which is why step 1 is
   first. What moves out of each is its event structs, constants and pure
   functions; its interface is replaced by one at each consumer. The
   constructors and their options are used by `cmd/zettel` alone, so they stay.
3. **Component suites.** The tests that `test-tier-moves` keeps move out of the
   one integration package, each into the suite of the component it proves,
   built by that component's constructor. What needs a whole daemon stays: boot,
   handover, sockets and process death.
4. **Stores.** `wsm` split by group, each store with its own tests.
5. **Processes.** Only then is a component a candidate to leave the daemon. The
   merge queue is the first to be judged, with a small API for the agent turns
   of its fix rounds.

Declarations move by a program, `daemon/reposcans/movedecls`, not by hand, so a
landing is made again from the latest `master` instead of being rebased. A split
lands in two kinds of step, which keep it clear of the open branches:

1. **The move** changes only the package that is split. It keeps an alias, in
   `moved.go`, for every name that left, so all its users still compile as they
   are.
2. **Repointing** has every package name the originals
   (`TestNoPackageTakesAMovedNameFromTheStore` keeps it so). Then each component
   declares the narrow interface it needs of the state client, and lands by
   itself. `moved.go` goes once no open branch was cut before the repoint, and
   `daemon/components.json` then closes the implementation package.

The program builds the tree it is about to leave before it writes any of it, and
refuses unless every declaration still means what it did
(`daemon/reposcans/movedecls/verify.go`). What a build cannot show, such as a
variable with two names that something writes to, or a file only Linux builds, it
refuses by a check of its own (`refuse.go`). What it writes is a commit of its own,
with nothing done by hand in it, so a branch that conflicts with a split makes the
split itself instead of resolving it. With `S` the split's commit, from a clean
worktree:

```bash
git merge --no-edit S~1 && (cd daemon/reposcans && go run ./movedecls -module .. -spec ../../docs/optimization/decomposition/state-rows.tsv) && git add -A && git commit -m "the state split, made on this branch" && git merge -s ours -m "on the state split" S
```

The first step has only the branch's real conflicts. When it stops on one, resolve
it, commit, and run the whole line again. The last step says that the split is in,
and takes nothing from it, as the program has just made the same one. It holds for
a branch that has merged a later `master` too.

The repoint is two such commits, the move of `state-rows-2.tsv` and the repoint
itself, made one after the other. A branch that lacks an earlier commit of the
program's crosses that one first, oldest first: the state split as above, then
`merge-contracts.tsv` and the repoint after it, whose messages hold their commands.
With `S` the repoint's commit (`git log
--grep='every package names the state database' --format=%h -1 master`), first the
branch's real conflicts:

```bash
git merge --no-edit S~2
```

Then, once those are committed, the program twice, on the branch's own tree. The
second run takes the packages from the tree, so a package the branch adds is
repointed too:

```bash
(cd daemon/reposcans && go run ./movedecls -module .. -spec ../../docs/optimization/decomposition/state-rows-2.tsv -moves ../../docs/optimization/decomposition/moves.tsv) && git add -A && git commit -m "the last plain values leave the store, made on this branch" && (cd daemon/reposcans && go run ./movedecls -module .. -repoint internal/wsm -in "$(cd .. && go list -e -tags integration -f '{{range .Imports}}{{println $.ImportPath .}}{{end}}{{range .TestImports}}{{println $.ImportPath .}}{{end}}{{range .XTestImports}}{{println $.ImportPath .}}{{end}}' ./... | sed -n 's|^zettel/daemon/\(.*\) zettel/daemon/internal/wsm$|\1|p' | grep -vx internal/wsm | sort -u | paste -sd, -)") && git add -A && git commit -m "the repoint, made on this branch" && git merge -s ours -m "on the repoint" S
```

Last, the branch goes on `master` as commits in the new names alone. The merge
queue rebases a branch that is behind `master`, and a rebase drops the merges and
replays the older commits, whose old names then conflict with `S` again:

```bash
git merge --no-edit master && git reset --soft master && git commit
```

When the program refuses a move because the branch itself changed what moves, it
names the declaration: correct its line of the list and run it again.

The moved names are listed in `moves.tsv`, which keeps the replay comparable
across layouts. The commit after the first split adds them, so no branch that makes
that split has to; the second list's are added by its own run (`-moves`). The replay improves with the second kind of step, not the first.

Tests link what they open. The packages that still open the real state store in a
test, and what each costs, are in step c above. A test of a package that is dear to
rerun goes to a package of its own beside the unit tests, or its unit tests rerun
with every change to the store.

## 5. Goals

| Figure | Today | Goal |
| --- | --- | --- |
| Test packages a commit reruns, median | 15 | 9 or fewer |
| The same, 90th percentile | 64 | 45 or fewer |
| Unit-test CPU-seconds a commit reruns, median | 47 | 32 or fewer, by the old count |
| Integration CPU a commit reruns, of what tier moves leaves | 96% | half or less on average |
| How often a views suite would rerun | 55% | 30% or less |
| Tests that need the whole daemon | all | only boot, handover, sockets and process death |
| Components in the import cycle | 12 of 12 | none |

- The two medians were simulated: contracts for every component and rows by group
  give 9 packages and 32 CPU-seconds.
- The 90th percentile is what the widest commits rerun: those that edit the
  `Workspace` row (63 test packages) and the logger (166). Step f found that splitting
  the rows further by subject does not move it, so 45 needs fewer packages that read
  the whole row, or the logger split. It is the goal that could fail.
- The CPU goal was set by the count that read too high (section 4), when it gave 67. The
  47 is by the present one. By the old count it is 84, so it rose, because integration
  tests became unit tests. If tests reran only for their own package's edits it would be
  35, so 12 of the 47 come from what packages link.
- These figures leave protobuf out, as the goals did when they were set. With it
  counted the median is 21 and the 90th percentile 69.
- The simulation judges a historic change by the names it touched, and files a
  name it cannot place under the registry. It is an estimate, and the replay
  after each landing is the result.

## 6. Components today

`daemon/components.json` assigns every package to a component. It is the one home
of that list. Lines are production Go. Commits are of the last four weeks. The
last column is how often a suite linking the component and all it imports would
rerun.

| Component | Lines | Packages | Commits | Reruns |
| --- | --- | --- | --- | --- |
| views | 61,364 | 42 | 121 | 56% |
| state | 47,291 | 3 | 86 | 29% |
| verbs | 39,635 | 34 | 122 | 81% |
| merge | 38,242 | 10 | 84 | 72% |
| server | 36,159 | 14 | 77 | 91% |
| deploy | 24,359 | 14 | 60 | 79% |
| session | 23,925 | 25 | 34 | 54% |
| main | 18,745 | 2 | 9 | 94% |
| queue | 15,907 | 10 | 36 | 61% |
| foundation | 12,909 | 40 | 26 | 8% |
| metrics | 6,627 | 13 | 28 | 55% |
| host | 6,365 | 14 | 22 | 42% |
| adapters | 4,897 | 12 | 20 | 86% |
| network | 966 | 3 | 3 | 30% |
| the six services | 32,240 | 29 | | 4% to 34% |

Imports between components, by package. A row imports a column.

| | server | verbs | views | state | queue | session | merge | deploy | metrics |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| server | | 14 | 11 | 3 | 12 | 3 | 5 | 5 | 6 |
| verbs | 10 | | 18 | 18 | 9 | 20 | 9 | 3 | 2 |
| views | 4 | 4 | | 12 | 3 | 12 | 2 | 1 | 2 |
| state | | 1 | 6 | | 1 | | 2 | | |
| queue | 1 | 2 | 7 | 4 | | 4 | | 3 | 1 |
| session | 1 | | 1 | 5 | 3 | | | 1 | 5 |
| merge | 3 | 7 | 8 | 5 | 3 | 3 | | 1 | 2 |
| deploy | 4 | 1 | 11 | 6 | 2 | 18 | 3 | | 3 |
| metrics | 2 | | 1 | 2 | | 3 | | 1 | |

Code of the services that the daemon still links: `persistentwifi` (from
`cmd/zettel`, `deploy` and `server`), `procmetrics` (from `cmd/zettel`),
`worktreereap` (from `workspace`) and `gnsclient` (from `slackchannels`).
