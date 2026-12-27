# The Resource Manager service (`src/services/resources`)

The daemon reaches this service over its socket and never links its code. Paths are from the repository root. What every auxiliary service keeps is `src/services/AGENTS.md`, and what the daemon and the services share is `src/shared/`.

## The Resource Manager is its own service (`src/services/resources`, `src/services/resources/internal/resourcesrpc`, `src/daemon/internal/resourcesclient`)

- THE DAEMON DOES NOT MEASURE OR SWEEP. The process collector and its restart
  windows (`src/shared/procmetrics`), the web-content sampler
  (`src/services/resources/internal/webfootprint`), the storage sweep (`src/services/resources/internal/storagesweep`) and the
  landed-worktree reaper (`src/services/resources/internal/worktreereap`) run in the Resource Manager,
  `com.zettel.resources` (`src/services/AGENTS.md`), a Go module of its own.
  `docs/design/protobuf-design/resource-manager.md` is the record.
- ITS CLOSURE REACHES NO CORE PROTO: it reads the workspace and repository
  records through `src/services/resources/internal/wsrecord` (a read-only connection of its own over
  named columns), never `src/daemon/internal/wsm`, and its own package is
  `resourcemanager.v1`. `go list -deps ./cmd/zettel-resources | grep src/proto/`
  names only `resourcemanager/v1`.
- THE DAEMON IS A PASSTHROUGH. `PruneStorage` and `ReapWorktrees` are translated
  one to one (`src/daemon/internal/server` `storage.go`, `reap.go`), the memory popups and
  the stall beat read the service's `Snapshot` (`resourcesclient.Processes`,
  `resourcesclient.Web`), and every restart window goes to the service
  (`runtimemetrics.Surface.SetWindows`). The daemon serves the service one host
  verb, `HostProcesses` (its pid and its standing Emacs, `resourcesclient.Host`),
  on its Connect mux; the service asks it each sample at the address
  `daemon.addr` advertises.
- A SERVICE THAT IS DOWN IS RECORDED, never covered: a passthrough answers
  `Unavailable`, a popup answers a failed measurement, and a window that could
  not open is not measured, each recorded by `resourcesclient` at ERROR.

## The storage sweep (`src/services/resources/internal/storagesweep`)

The Resource Manager service (`src/services/resources`, "The Resource
Manager is its own service" above) deletes Zettel's own stored data once
nothing will read it again; the daemon only passes `PruneStorage` through. One
background loop (`storage_sweep` in the service's `main.go`): one sweep a day,
kept across restarts ("A sweep keeps its day" below), under
`src/shared/sweepguard` with `<lock dir>/storage-sweep.lock`. `zettel runtime prune-storage
[-preview]` (`zettel.v1.PruneStorage`) runs one now; `-preview` judges
exactly as a sweep does and deletes nothing. Beside it, on its own goroutine
and under the same guard, the Go build cache is trimmed alone as it grows, and
at least every `1h` (below).

**A sweep keeps its day across restarts** (`src/shared/sweepguard`, `Timetable`).
A deploy restarts the service 6 to 10 times a day, and a schedule counted from
the start ran every daily sweep after each one (2026-12-23). So each schedule
keeps the time its sweep last COMPLETED in a file under `<state root>/sweeps`
(`storage-sweep.json`, `build-cache-trim.json`, `worktree-sweep.json`), and the
next is due a full cadence after it, whichever process is up then. A start
first looks after its start delay (`10m` for this sweep, `5m` for the
worktrees', none for the build cache's trim), so nothing runs earlier.

- Completed means run to its end, by the schedule or by a person's request. A
  dry run, a sweep that was stopped, one that failed outright, a storage sweep
  that had to skip a whole rule (the registry or a directory it judges could not
  be read) and one refused because another was running are not.
- A failed sweep is tried again a cadence later, or by the next start. A refused
  one is judged again at the schedule's next look, by the record the other sweep
  left.
- No record is a first run. One that cannot be read is an ERROR, and one from
  the future means the clock was set back, an INFO. Neither says when the sweep
  is due, so the schedule goes by this process's own sweeps, and a start sweeps.
- A schedule reads the time and the record again at least every hour
  (`RecheckEvery`), because a timer stands still while the machine sleeps.
- A sweep whose need the clock alone does not tell gives its timetable a second
  reason (`Sooner`), asked every `CheckEvery`: the build cache's growth is the one
  there is.

**Shim state** (`<state root>/shim/<key>`, `sessionlock.WorkspaceKey` of the
workspace directory, the shim's identity and transcript backups). The
directory is listed BEFORE `wsm.ListWorkspaces` is read: the shim makes it
only after the row exists, so a directory listed first always finds its row,
and a workspace created mid-sweep is never taken for a forgotten one. Each
directory is judged by every row keyed to it (a reused directory has
several): any open row keeps it; no row deletes it (`no_workspace`: the
workspace was forgotten); otherwise it is deleted no earlier than the latest
deadline any row allows and no more than the least any allows:

- closed by its own merge (`Closure.By == merge`): the whole directory, 3
  days after the close (`landed`);
- closed any other way: only `backups/`, 5 days after the close, so a
  reopened workspace resumes as itself (`closed_backups`);
- closed with no close record: as the line above, counted from the
  directory's newest write.

A registry that cannot be read, or a row whose key cannot be derived, deletes
no shim state that sweep (ERROR).

**Aged caches.** `$ZETTEL_HOME/profiles` (`ZETTEL_PROFILE_ROOT`,
keeping `active`, `armed` and the session `active` names) and
`$ZETTEL_HOME/test-passes` (`ZETTEL_TEST_PASSES`): an entry whose
own modification time is over 5 days old is deleted (`aged`).

**Dead deploys' staging** (`<state root>/deploy/staging`), by the same rule. A
deploy holds a kernel lock on its own staging directory until it has removed
it, so a directory nobody holds is one its deploy died in: it goes once over 5
days old. A held one stays, and so does one that cannot be judged, at ERROR.

**Logs of untouched workspaces** (`logs.go`). The writers' retention removes
a log file 3 days after its LAST WRITE, and the daemon keeps writing a few
records an hour into the log of a workspace nobody uses, so that rule never
reaches such a file. The sweep reads the workspace's own record instead: a
CLOSED workspace whose newest stamp (`workspacestate.Workspace.LastTouched`: created, last
activity, last selection, merge, close) is over 5 days old loses every
daemon-written log file it has under `<state root>/logs`
(its `daemon`, `shim`, `webapp` and `sidecar` targets in every shape
`dlog.ParseWorkspaceLogName` knows, their warnings files, generations and the file a cut-off roll left),
(`untouched_logs`). An open workspace is never eligible, whatever its stamps
(`open_workspace`): its runtimes hold or reopen those files. The removal is `dlog.Surfaces.DiscardWorkspace`:
it releases the daemon's own descriptors and then, in the workspace's turn,
which every open of its sinks holds, removes each family nobody else holds
(`logging.RemoveFamilies`, the exclusive-flock proof `PruneDirectory` uses;
a family a shim still holds is kept, `held_logs`), and removes each canonical
link `<workspace>/.claude/emacs/<runtime>.log` that named a removed file, so
the log reader sees a runtime that never wrote, never a lost log
(`tools/diagnose/logs-reader.go` `linkAgedOut`). The workspace's next record opens a
fresh target and link. Emacs's own per-workspace files
(`zettel-<id>-emacs-*.log`) are NOT touched: Emacs opens them per write
and holds no lock, so nothing can prove them unheld, and Emacs ages them
itself. A log of a workspace the registry does not know is left to the
writers' retention.

**The Go build cache** (`buildcache.go`, owner ruling 2026-11-12). The go
command trims its cache only of entries unused for five days, and this host's
grows about 17 GB an hour (measured 2026-11-12: 219 GB, 171 GB of it used
inside 48 hours). Every entry file (`<hash>-a`, `<hash>-d`) under the cache's
two-hex-digit subdirectories whose modification time is over 2 business days
old is deleted, one file at a time (`unused_build_cache`); the modification
time is the entry's last use, which the go command moves forward as it reads
an entry. A business day is a weekday in the host's zone (`time.Local`), and
the cutoff keeps the hour of the day: on a Monday it is the Thursday before
at the same hour, and on a Saturday or a Sunday that same Thursday; holidays
are not counted (`businessDaysBefore`). The cache is the one `go env GOCACHE`
names, resolved at boot without running the go command (`goBuildCacheDir` in
`src/services/resources/storagesweep.go`: the `GOCACHE` variable, else the go
command's environment file, else `<user cache dir>/go-build`; `off` is a host
with no cache). NEVER `go clean -cache` and never the directory itself:
everything in it but those entry files stays. The whole sweep trims it, and
so does the trim's own schedule (`Sweeper.TrimBuildCache`: an hour after the last
one completed, or as soon as the cache may have grown to its bound, below),
because a daily trim alone lets a day of entries past the window pile up; a trim
that finds a sweep running leaves the cache to it, and a whole sweep counts as a
trim. Every trim is one pass over the cache for both its rules
(`Sweeper.trimCache`): the age rule, and right AFTER it the size bound (past 64
GiB, down to 56 GiB, least recently used entries first, `over_bound`), so the
bound measures and trims only what the age rule left.
THE BOUND NEVER TAKES AN ENTRY A RUNNING BUILD MAY HOLD (`buildCacheInUse`, `1h8m`
from the entry's time): cmd/go moves an entry's time on only once it is an hour
old, so a younger entry may be in use without saying so, and a build opens what it
found minutes later. A cache that took more than its target inside that span
stays past it until its entries age, and the bound's record says so. On 2026-12-26
a trim that took 52-minute-old entries failed a merge gate's daemon build.
A trim is due before its hour once the cache may have reached its bound
(`growth.go`). Each pass records the volume's free space and the ROOM it left
under the bound, at least 4 GiB, and just that when part of the cache could not
be read; every minute (`DefaultBuildCacheCheckEvery`) the
free space is read again (one `statfs`), and once the volume has filled by that
room the cache is trimmed. The record is kept in
`<state root>/sweeps/build-cache-growth.json`, so a start counts what was written
while no service ran, and one that finds none trims at once. Space something else
frees moves the count's start up, so it hides no growth after the check that sees
it. A volume that cannot be read is one ERROR until it can be read again, and
leaves the trims to the hour. A trim that cannot take the sweep's lock is one
ERROR, tried again once the volume has filled by 4 GiB. Why not the hour alone: on
2026-12-23, with about 60 worktrees building, the cache reached 152 GiB between
two trims.
A TRIM READS ONLY WHAT IT DOES NOT KNOW (`cachememory.go`). It lists every
subdirectory, but takes the size and time of an entry an earlier trim read from
`<state root>/sweeps/build-cache.memory`: an entry's time only moves forward, so
one kept by its remembered time is kept rightly. Nothing is deleted on what was
remembered; an entry a rule is about to take is read again first. An entry a go
command left cut short and a later build wrote whole counts for too little until
then, so the bound can only delete too little. Reading all of them was the whole
cost of a trim: measured 2026-12-24 with 240,000 entries, a trim that knew
nothing read 507 MB from disk and used 6.6 CPU-seconds, and the next two read 59
MB and used 0.8 (`docs/optimization/STARTUP-AND-SERVICES.md`, "Item 3").
Each trim is one INFO record (`daemon.storagesweep.build_cache`) with its
cutoff, entry count, bytes, kept count and how many entries it `read`, and one of the size bound
(`daemon.storagesweep.bounded`) with its own; a subdirectory's failures are one
ERROR record with their count and the first one's path and cause, and an
entry already gone (the go command trims too) is no failure. The walk goes
through `storagesweep.BuildCacheFS`, which the unit suite scripts, so no test
touches a real cache.

Worktrees are the reaper's (below), and every other log is its writer's own
retention's; the sweep touches neither. Every deletion is INFO with its path
(or, for logs, its workspace, file count and links; for the build cache, one
record a trim), reason and bytes; every
failure is ERROR and the sweep goes on.

## The landed-worktree reaper (`src/services/resources/internal/worktreereap`)

The merge queue retires the worktrees it merges. Agents also cut worktrees
for themselves, and a branch can land by a squash or a cherry-pick the queue
never saw, so the Resource Manager service (`src/services/resources`) sweeps
for them itself; the daemon only passes `ReapWorktrees` through. The decision is
PROGRAMMATIC; nothing about it is agentic. A live session is a running shim,
read from each node process's argv (`procmetrics.LiveShims`); a process table
that cannot be read ends the sweep at ERROR.

**Schedule.** One background loop (`worktree_reaper` in the service's `main.go`): the
closed workspaces' worktrees are swept AT ONCE when the daemon starts (below),
then a full sweep runs once a day, never earlier than `5m` after a start, its
day kept across restarts ("A sweep keeps its day across restarts" above). Time comes from an injected `Clock`; the unit suite fires
the schedule by hand and never sleeps. **One sweep at a time**: in process a
`TryLock` refuses a second (`ErrSweepRunning`), and across processes the sweep
holds `<lock dir>/worktree-reap.lock` (`src/shared/recordlock`) for its whole run,
so an incumbent and its handover successor never sweep together; the loser
records INFO and sweeps nothing. Both locks are `src/shared/sweepguard`'s, which
every background sweep runs under.

**The start's sweep** (`Options.ClosedOnly`, owner ruling 2026-11-11). Every
daemon start expires the closed workspaces' worktrees, on the reaper's own
background goroutine, so startup never waits for it. It is its OWN sweep and
not the first full sweep moved earlier: a daemon replaced before `5m` never
reaches its first full sweep (on 2026-11-10, a day of back-to-back deploys,
none did), while a full sweep at every start would run `git status` and a
merge-tree in every idle worktree of every repository every few minutes. The
closed-only sweep reads the registry first, skips a repository that has no
closed workspace idle past the idle threshold before asking git anything, and
otherwise judges only the worktrees closed workspaces name, by the same
gates and rules as a full sweep; it skips the leftovers and the landed
branches. It runs under the same guard and kernel lock, and its records read
"the closed-workspace sweep finished", never "the sweep finished".

**Which repositories.** Every row of `wsm.ListRepositories` -- the
repositories the daemon registered for its workspaces. The "default branch"
is whatever `gitclient.DefaultBranch` resolves for the repository at sweep
time (never a hardcoded `master`); it is resolved ONCE per repository to a
commit and its tree, and every worktree is judged against that pair.

**The landed rule.** A worktree has landed iff `git merge-tree --write-tree
--no-messages <default commit> <HEAD>` exits 0 with EXACTLY the default
commit's tree: merging the branch into the default branch would change
nothing. It is about CHANGES, not commits, so a merge, a cherry-pick and a
squash all count; a conflict (exit 1) or any other tree is not landed. It
needs git >= 2.38.

**The gates, in the order they are asked** (each keep is DEBUG
`daemon.worktreereap.keep` with its `reason`, and counted in the summary):

1. the main worktree (git's first listing entry, or the repository's own
   dir) and a bare entry -- never judged;
2. `locked` -- kept; `prunable` -- NOT removed: the repository gets one `git
   worktree prune` (INFO `daemon.worktreereap.prune` naming every entry);
3. the checkout of a registered workspace that is NOT CLOSED
   (`open_workspace`), the checkout of any workspace the fleet holds a LIVE
   SESSION for (`live_session`, `Fleet.Workspaces`), and a branch an open
   workspace was cut from (`parent_of_open_workspace`: a nested workspace
   merges into its parent's worktree);
4. a linked worktree ON the default branch (removing it would delete the
   default branch), an unborn HEAD, a directory that is not there;
5. **the idle gate** (`recently_active`): the newest of the worktree's admin
   files' mtimes (`<git dir>/worktrees/<name>/{HEAD,index,logs/HEAD}`, from
   `rev-parse --absolute-git-dir`; HEAD is required, the other two may be
   absent), the HEAD commit's COMMITTER time, and -- for a registered
   workspace -- the record's stamps (`workspacestate.Workspace.Stamps`: `created_at`,
   `last_activity_at`, `last_selected_at`, `merged_at` and the close), must
   be older than the threshold (`ZETTEL_WORKTREE_REAP_IDLE`, default
   `24h`). A record touched inside the threshold keeps its tree before git is
   asked anything about it. The admin files move on
   every checkout, add, commit, reset and rebase step; the committer time
   covers a commit written elsewhere; the record covers the daemon's own
   knowledge that somebody was there. The merge stamp is also what keeps a
   worktree the merge queue is retiring out of the sweep: the queue stamps
   `merged_at` before `closed` and before its own removal. Files in the tree
   are not read: a tree only qualifies when it is clean, and a clean tree is
   what its HEAD records. Activity is read BEFORE any probe, and
   `gitclient.IsClean` runs `git --no-optional-locks status`, so nothing the
   sweep runs can look like work;
6. dirty (`git status --porcelain` non-empty: modified OR untracked; ignored
   files do not count);
7. the landed rule (`merge_conflicts`, `unlanded`);
8. **the expiry rule** (`expiry.go`): a tree kept by 6 or 7 is EXPIRED once it
   has existed for `ZETTEL_WORKTREE_REAP_EXPIRE` (default 7 days) of
   UNBROKEN REPOSITORY ACTIVITY. Its clock starts at the later of its birth
   (the mtime of `<git dir>/worktrees/<name>/commondir`, which `worktree add`
   writes once) and the end of the repository's most recent full idle day
   (`RepoIdleGap`, 24h with no activity anywhere in the repository): a
   weekend or a holiday nobody worked restarts every clock, and a repository
   idle for a day RIGHT NOW expires nothing. The repository's activity is
   every reflog entry under its common dir (`logs/**` and every
   `worktrees/*/logs/HEAD`) plus its registered workspaces' stamps, read once per
   repository BEFORE the prune and every probe. A malformed reflog line, or
   a reftable repository (whose logs this reader does not parse), is an
   ERROR and the repository is not swept. The gates 1-5 run first, so an
   open workspace's checkout, a live session's, a locked tree and a tree
   touched in the last day never expire.

9. **the closed-workspace rule** (owner ruling 2026-11-11): a tree kept by 6
   or 7 that a CLOSED workspace names is EXPIRED once nobody has touched it
   for `ZETTEL_WORKTREE_REAP_CLOSED_EXPIRE` (default 3 days, by the idle
   gate's own reading, which counts the close), whatever the repository's
   activity. Nobody works in a closed workspace without reopening it, and
   `workspace.Open` restores a missing worktree from its kept branch and
   records where the expiry preserved its content. A closed workspace's
   LANDED tree still goes by the landed rule, branch and all. The worktree
   is found from the registry row that names its directory, in every
   registered repository; an open workspace's and a repository's main
   worktree are kept by gates 1 and 3.

**Removal.** `gitclient.RemoveCleanWorktree` -- the same door
`RemoveWorktree` is (the log sinks are detached first, the prune runs, the
postcondition decides) but WITHOUT `--force`, so a tree that became dirty
after it was judged is refused by git and kept (and re-attached to its
sinks). Only after the removal succeeds is the branch deleted, by
`gitclient.DeleteBranchAt` -- `git update-ref -d refs/heads/<b> <judged
head>`, git's compare-and-delete rather than `branch -D`, so a branch that
moved after it was judged survives with the commit nobody judged. A registered
workspace's row is left as it is (closed), exactly as the merge queue leaves
the workspaces it merges.

**Expiry.** NOTHING IS LOST: the tree is first preserved by
`gitclient.PreserveWorktree` -- HEAD, staged and unstaged changes and
untracked files (ignored files excepted) staged through a PRIVATE index into
one commit on top of HEAD -- at a create-only ref:
`refs/zettel/expired/<workspace id>/<UTC instant>` for a tree a workspace
names (the id outlives the worktree, so the open that restores the worktree
from its kept branch lists them with `worktreereap.PreservedRefs` and names
them at INFO under `daemon.workspace.open`, reapplying none; an open with no
branch left to restore from is refused, `OpenWorkspaceWorktreeUnrestorable`), `refs/zettel/reaped/<worktree name>/<UTC
instant>` for a tree no workspace names (the name goes on with git's own id for
the worktree when the two differ, as for one taken ready-made). The expiry's INFO record carries the
workspace's id and name, the worktree, its branch, the rule
(`expiry_rule`) and the ref. Only then is the tree
removed: a tree judged clean through `RemoveCleanWorktree` (so one dirtied
since is refused and kept), a tree judged dirty through `RemoveWorktree`
(`--force`; its changes are in the preservation). Its BRANCH IS KEPT, since
what it holds never landed. A failed preservation keeps the tree
(`preserve_failed`); a failed removal keeps the tree and its preservation
(`remove_failed`). Recover a reaped tree with `git worktree add <dir>
<preserved ref>` (the snapshot commit) or by checking out its kept branch.

**Leftovers** (`leftovers.go`). After its worktrees, each repository's
worktrees directory (`workspace.WorktreeParent`: a main worktree's sibling
`<repo>-worktrees`) is read, and every directory in it that git did NOT list
and that holds NOTHING BUT LOG LINKS -- symlinks named `*.log` directly in
`.claude/emacs` -- is removed (`os.RemoveAll`, which deletes the links and
never their targets under the state root). That is what a runtime re-making
its log link inside a worktree mid-removal left behind (eight under
`~/.config/doom-worktrees` on 2026-10-25). A directory holding anything else,
holding nothing, or named by an OPEN workspace is kept (`not_only_log_links`,
`open_workspace`). INFO `daemon.worktreereap.leftover` per removal. The
directory of ready-made worktrees (`worktreedir.ReadyDirName`) is passed over
by name: `src/daemon/internal/readyworktrees` alone empties it.

**On request** (`ReapWorktrees`, `zettel runtime reap-worktrees
[-preview] [-force]`): `SweepWith` runs one sweep now under the same guard
(`already_running`, `held_elsewhere`). A DRY RUN (`-preview`) judges exactly
as a sweep does and removes, prunes, preserves and deletes nothing. FORCE
skips the idle gate and the expiry window for the worktree of a CLOSED
workspace: landed, it is removed and its branch deleted at once; unlanded,
it is preserved and removed at once (listed `forced`, branch kept). An open
workspace's worktree and a worktree no workspace names are judged exactly as
without it.

**Records.** INFO `daemon.worktreereap.expire` per expiry (worktree, branch,
head, `unlanded_reason`, `born`, `repo_active_since`, `expiry_age`,
`expire_after`, `preserved_ref`, `preserved_sha`); INFO `daemon.worktreereap.remove` per removal (worktree, branch,
head, default branch and commit, `why`, `last_activity`,
`last_activity_signal`, `idle_for`) and INFO `daemon.worktreereap.branch` per
deleted branch; ERROR for any step that fails (`daemon.worktreereap.repo`,
`.judge`, `.remove`, `.branch`, `.prune`, `.expire`), after which the sweep goes on with
the next worktree or repository; INFO `daemon.worktreereap.sweep` for the
start and the summary (repositories, worktrees judged, removed and their dirs,
expired and their dirs, forced and their dirs, leftovers and their dirs,
branches deleted, pruned, kept by reason, failures, `dry_run`). A git the daemon's own
exit cancelled is INFO, never a failure. A registered repository whose main
worktree is gone is INFO and skipped.

**Priority.** The sweep takes no lock an interactive or prompt path takes: it
reads the registry (two short queries) and the fleet's live set (one read-lock
snapshot) once per sweep, and everything else is its own git children. Those
children are NOT niced: the daemon has no idiom for lowering a child's
priority (`tools/test/background.sh` is the test suites'), and git inherits the
daemon's own.
