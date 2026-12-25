# Daemon decomposition: the design

The plan of area 10, kept by the workspace `daemon-decomposition`. It replaces
sections 1.3, 1.4 and 7 of `docs/investigations/2026-11-26-daemon-refactor-plan.md`,
whose other sections still hold. Every figure was measured on 2026-12-23 unless
it says otherwise. `./blast_radius.py` beside this file measures them again in a
few seconds, replaying the daemon commits of the last four weeks against the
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
| Their unit-test CPU-seconds, of about 200 | 67 | 185 | 88 |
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
| Rows, `internal/state/<group>` | the row types, constants and sentinel errors of one group of tables |
| Contracts, `internal/<component>api` | the interfaces, values and pure functions one component offers the others |
| Stores | one package per group of tables, over one shared connection |
| Components | the implementations, imported only by the composition |
| Composition | a module's own constructor, such as `internal/turnpath`, and `cmd/zettel` |

The table groups: registry, session, prompt, merge, deploy check, view, account,
notice.

Rules of the design:

- A consumer declares the narrow interface it needs of the state client, with
  its own rows' types in it. Nothing but the composition names the whole client.
- A contract package imports the foundation, rows and other contracts only.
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

1. **State contracts.** Rows by group, and narrow interfaces at every consumer.
   This lands first, because every other suite's narrowness depends on it.
2. **Component contracts**, in independent landings: views, session and queue,
   merge and deploy, workspace verbs.
3. **Component suites.** The tests that `test-tier-moves` keeps move out of the
   one integration package, each into the suite of the component it proves,
   built by that component's constructor. What needs a whole daemon stays: boot,
   handover, sockets and process death.
4. **Stores.** `wsm` split by group, each store with its own tests.
5. **Processes.** Only then is a component a candidate to leave the daemon. The
   merge queue is the first to be judged, with a small API for the agent turns
   of its fix rounds.

Declarations move by a program, not by hand, so a landing is made again from the
latest `master` instead of being rebased. The moved names are listed in
`moves.tsv`, which keeps the replay comparable across layouts.

## 5. Goals

| Figure | Today | Goal |
| --- | --- | --- |
| Test packages a commit reruns, median | 34 | 9 or fewer |
| The same, 90th percentile | 77 | 45 or fewer |
| Unit-test CPU-seconds a commit reruns, median | 67 | 32 or fewer |
| Integration CPU a commit reruns, of what tier moves leaves | 96% | half or less on average |
| How often a views suite would rerun | 56% | 30% or less |
| Tests that need the whole daemon | all | only boot, handover, sockets and process death |
| Components in the import cycle | 12 of 12 | none |

- The two medians were simulated: contracts for every component and rows by group
  give 9 packages and 32 CPU-seconds.
- The same simulation leaves the 90th percentile at 76, because 39 of the 93
  widest commits changed the registry's rows. Reaching 45 needs those split by
  subject (the workspace row, visibility, links, arrangement). It is the goal
  that could fail.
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
