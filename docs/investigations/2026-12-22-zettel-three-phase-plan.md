# Zettel: rename, self-contain, extract (2026-12-22)

Status: written, not started. The owner gives the go-ahead for each phase.
This plan replaces the single-cutover plan of 2026-11-22, which was never
tracked.

The `zettel-extraction` workspace does all three phases itself, committing
directly on master (owner ruling, 2026-12-22). The merge queue is paused and
every other workspace is drained before the work begins (owner ruling,
2026-12-03), so nothing else moves master while it runs.

## Goal

Rename Zettel to Zettel and move it into its own public repository,
`dwcoates/Zettel`, where a fresh clone plus one install command gives a
working app that shares nothing with any other Emacs or Doom on the machine.

- **Zettel Workspace** is what is now Zettel.
- **Zettel Learn** is what is now called zettel (the chats and knowledge
  graph, `zettel/`, `zettel.v1`).

## Why three phases

Each phase ends with the full suite green on master and a running system.
Only the last one changes repositories.

1. **Rename.** Everything is named Zettel, still in the doom repository.
2. **Self-contain.** Zettel runs on its own Emacs, its own Doom and its own
   state, installed by one command, still in the doom repository.
3. **Extract.** The tree moves to `dwcoates/Zettel`, and the open workspaces
   move with it.

## Owner rulings that stand

- The repository is public (2026-11-22). The doom repository is already
  public and pushed, so carrying its history over publishes nothing new
  (2026-12-03).
- `zettel.v1` becomes `learn.v1` (2026-11-22).
- Elisp prefixes are `zettel-workspace-` and `zettel-learn-`. Shared code uses
  `zettel-` (2026-11-22).
- No aliases for renamed names: skills, commands and `defcustom`s are renamed
  outright (2026-11-22).
- No personal settings ship. Anything personal Zettel needs is asked for by
  the install (2026-11-22).
- No usage-accrued or personal data is tracked. A path is a configurable
  value, never a literal (2026-11-23).
- Open workspaces are moved, not copied (2026-11-23).
- Before the extraction the queue is paused and every workspace is drained
  (2026-12-03).
- State is copied before a swap, never moved, so the old install can be
  started again (2026-12-03).
- The pinned Emacs and the pinned Doom are dependencies the install provides.
  Where they sit on disk is not part of the requirement (2026-12-22).
- Everything Zettel installs or stores lives under one root outside the
  repository (2026-12-22).

## Phase 1: rename

### The name map

The map is one tracked table, and a script applies it. Nothing is renamed by
hand.

| Today | After |
|---|---|
| `zettel/` (the service) | `learn/` |
| `zettel.v1` | `learn.v1` |
| elisp `zettel-` names of the Learn feature | `zettel-learn-` |
| elisp `zettel-` | `zettel-workspace-` |
| `zettel.v1` (222 proto files) | `zettel.v1` |
| `ZETTEL_*` environment variables | `ZETTEL_*` |
| the `zettel` command | `zettel` |
| skills `zettel-*` | `zettel-*` |
| `.zettel/lifecycle.yaml` in every managed repository | `.zettel/lifecycle.yaml` |
| `~/.cache/zettel` | `~/.cache/zettel` |
| launchd labels, log file names, the MCP server name, the `zettel:meta` markers | the same, under `zettel` |

Protobuf packages that carry no product name (`conversation.v1`, `store.v1`
and the rest) keep their names.

### Order inside the rename

The Learn rename runs first. Today "zettel" means the Learn feature, so
`zettel` → `learn` must finish before `zettel` → `zettel`, or the two
meanings collide in one pass. That holds for `zettel.v1` above all: the name
is freed by Learn and then taken by the main contract.

`zettel.v1` is safe to reuse because nothing persists it. It appears only in
the procedure names the daemon calls on the Learn service, and the two are
deployed together.

### Steps

1. Write the map and the script (`scripts/rename/`), with unit tests of the
   transform: each row of the map, the ordering above, and a second run that
   changes nothing.
2. Add a source scan that fails on any tracked file still spelling
   `zettel`, `zettel`, `ZETTEL` or `Zettel`, with the map itself
   as the only exemption. Docs are renamed too, so the scan needs no list of
   exceptions.
3. Rename the protobuf packages and regenerate bindings, as a contract change.
4. Run the script over the tree, then fix what a script cannot: prose that
   reads wrong, generated files, and build outputs.
5. Write the one-time state migration, run by the deploy.
   - It copies `~/.cache/zettel` to `~/.cache/zettel` and leaves the
     original in place.
   - It rewrites the stored names that are persisted: repository lifecycle
     paths, protobuf type names in stored rows, and the meta markers in
     stored conversations.
   - It removes the old launchd services and installs the renamed ones.
   - Each step has a test, and a failure aborts with nothing half-written.
6. Update the install skill and its manifests in the same change.
7. Commit on master. No other branch exists to carry over, since every
   workspace was drained first.

### What a resumed session sees

A session resumed after the rename has the old command and skill names in its
earlier turns. Its system prompt and its skills are loaded fresh and carry the
new names, and the old names are simply gone. No alias and no instruction
about the old names is added.

### Gate

The full suite, run on master through the daemon's test runner since the
queue is paused, then a deploy with the owner present, because the deploy
stops every service under its old name and starts it under the new one.

## Phase 2: self-contain

### State and paths

- Every runtime path comes from one resolver per language: Go
  `internal/paths`, elisp `zettel-paths.el`, shell `install/lib/paths.sh`, and
  Swift in the launcher.
- A source scan fails on a hardcoded state path or a hardcoded path to the
  doom checkout.
- Everything Zettel installs or stores lives under one root, `ZETTEL_HOME`.
  - It defaults to the platform's application data directory:
    `~/Library/Application Support/Zettel` on macOS, `~/.local/share/zettel`
    on Linux.
  - It holds the Emacs build, the Doom checkout, the store, the events
    database, the metrics, the logs and the caches.
  - The repository folder holds only source, so moving or cloning it again
    loses nothing and rebuilds nothing, and every worktree shares one Emacs
    build.
- A second install on one machine sets `ZETTEL_HOME` to another directory.
  Launchd labels, the Emacs server name and the socket directory carry a hash
  of the root, so two installs cannot collide.
- Socket paths are asserted under the 104-byte macOS limit at startup, and the
  socket directory is short whatever the root is.

### Emacs and Doom

- The install builds zettel-emacs at its pinned revision into `ZETTEL_HOME`.
- The install fetches Doom at a pinned commit into `ZETTEL_HOME`, and
  `DOOMDIR` is a tracked `doom/` directory in the repository.
- Every `package!` in the tracked `doom/packages.el` carries a `:pin`, and a
  scan fails on one that does not. Doom has no lockfile of its own.
- The pins live in one file. `requirements.json` already pins Emacs, so the
  Doom commit joins it there instead of in a second lockfile.
- The launcher starts only that Emacs with only that Doom. It never resolves
  `emacs` from `PATH`, never reads another Emacs or Doom directory, and a
  missing binary is an error naming the install command.
- The personal doom config stops loading the module at the end of this phase.

### Install

- `bin/zettel-install` (`.claude/install.sh` until phase 3 moves it) does
  everything deterministic and never asks a question. `--check` reports one status per requirement: `ok`, `installed`,
  `needs-user`, or `failed` with its cause.
- The `/zettel-install` skill handles what needs a person or judgment, and a
  test asserts every value the user supplies has a row in the guide's Setup table.

### What ships

- Work-specific features become optional features configured in the user's
  own untracked config. The tree is audited again at the time, since it has
  changed since the November audit.
- Recorded captures are re-recorded through the anonymizer, real Slack URLs
  in tests become synthetic ones, and personal paths leave the docs.
- A public-content scan fails on a personal path, a real Slack host, a work
  name, or an email address that is not a fixture's.
- The metaprompt is split: the product's harness stays tracked, and the
  owner's personal rules move to `config/metaprompt.md` in Zettel's home.
- The repository gets the MIT license (owner ruling, 2026-12-22).

### Built here for phase 3

- Nothing. The workspaces move while every service is stopped for the switch,
  so the move is a tested one-time migration of phase 3, not a verb: a running
  daemon would hold the old directory in memory, and a stopped one holds
  nothing (2026-12-23).

### Layout

The subsystem directories stay at the top level, with `learn/`, `doom/` and
`install/` beside them. The earlier `workspace/` wrapper is dropped: Learn is
one service among several, so a two-way split no longer describes the tree.

### Gate

The full suite, then a fresh clone installed into a scratch `ZETTEL_HOME` and
launched by a script beside the running install. Naming everything from the
root is what lets the two run at once.

## Phase 3: extract

1. The queue is still paused and every workspace still drained.
2. Run `git filter-repo` to keep the module's directory as the new root,
   along with the repository-level files it needs (the lifecycle file, the git
   hooks, the agent definitions). Check for large blobs before the first push.
3. Push to `dwcoates/Zettel`, and set up its lifecycle file, its merge queue
   and CI on clean macOS and Linux runners.
4. Install from the new clone into a second `ZETTEL_HOME` beside the old
   install, with a copy of the state. Check it, then stop the old install.
   The old root and the old tree stay until the owner confirms.
5. Move each open workspace whose work is Zettel's.
   - Its branch is recreated from Zettel's main branch, since it was drained.
   - Its worktree is created at `<clone>-worktrees/<name>`.
   - Its record moves to the Zettel repository with its name, links, parent
     and summary.
   - Its Claude session directory moves to the new folder key.
   - Workspaces whose work is not Zettel's stay in the doom section.
6. One commit in the doom repository removes the module, its packages and its
   lifecycle steps. The owner's `init.el` keeps `zettel` under `:app`, with one
   line naming the directory the adapter is in (phase 4, "How a configuration
   loads Zettel"), so no file of Zettel stays behind.
7. The old worktrees are removed once the owner confirms.
8. The doom repository's history is rewritten to hold only the owner's own
   configuration (owner ruling, 2026-12-23): every path that moved to Zettel is
   removed from every commit, and a commit left empty goes with it. It happens
   last, after Zettel's repository is verified and every workspace has moved,
   from a complete bundle kept as a backup.

**The two histories** (owner ruling, 2026-12-23)

- Zettel's history holds only the commits that touch Zettel, with build outputs
  and vendored packages removed from it.
- A commit that touched both becomes one commit in each repository. Both keep
  its message, author and date, and each holds only the changes to the files
  that repository owns. Their hashes differ.
- The split is by whole file. The top-level `config.el` belongs to the
  configuration, so its every change stays there.
- A commit that touched one side appears only in that side's repository.

## Phase 4: no Doom required

The owner added this on 2026-12-23. It starts once phase 3 is done, with the
question of whether it can be done and how, before any code.

**The goal** is that Zettel works as a standalone Emacs package for someone who
does not use Doom, and loses nothing for someone who does.

**The boundary** (owner, 2026-12-23): Zettel is an app that depends on Emacs,
with its own Lisp, and runs beside any Emacs configuration.

- The two repositories are mutually exclusive and share no code. No file or
  function lives in both, and neither needs the other's code to build, test or
  run.
- What stays in a person's configuration is configuration alone: the lines that
  load Zettel, their values for its settings, and their own agent rules.
- A Zettel test holds the boundary: it fails when Zettel's Lisp loads a file of
  a personal configuration, or calls a function that neither Zettel, Emacs nor a
  package Zettel declares defines. The adapter is the one place Doom's names
  are allowed.
- The Lisp does nothing in an Emacs that is not Zettel's build.
- The Doom that phase 2 installs is a stopgap, and goes when this phase ends.
  The owner's Emacs is never moved onto it.

### How a configuration loads Zettel

- **Doom** loads it through the Doom adapter, a module directory that ships in
  Zettel's repository and holds no feature of Zettel.
  - `packages.el` declares the Emacs packages Zettel needs, so `doom sync`
    installs them.
  - `config.el` adds Zettel's Lisp to the load path, runs `(require 'zettel)`,
    and binds its keys under the leader with Doom's `map!`.
  - `doctor.el` reports Zettel's health in `doom doctor`.
  - The person's `init.el` loads the adapter by listing `zettel` under `:app`,
    beside one line that names the directory of Zettel's installed copy the
    adapter is in.
- **`use-package` or plain Lisp** needs no adapter: the configuration adds the
  load path and runs `(require 'zettel)`.
- The installer builds Zettel Emacs, the services and the commands. The install
  skill works out which of these a person's configuration needs, and adds it
  with their agreement.

### Whether, and how (2026-12-23)

**It can be done.** `lisp/` names about 60 of Doom's functions and variables,
and they fall into eight groups. None is something only Doom can do: the largest
group sits on `persp-mode`, a package of its own that Zettel can require.

| What Zettel takes from Doom today | What it becomes |
| --- | --- |
| The loader at the root's `config.el`, which only Doom's module system finds | `lisp/zettel.el`, which provides `zettel` |
| `+workspace-*` and Doom's persp-mode setup | `lisp/perspectives.el`: Zettel's own functions on persp-mode, and its own setup of it when nothing else has set it up |
| `map!` | `lisp/keys.el`: the leader keys are one table in a plain keymap, and a key for one editing state goes through evil when evil is loaded, else into the plain map |
| `after!`, `modulep!` | `with-eval-after-load`, and no condition: persp-mode is required |
| The dashboard | Zettel's own splash buffer, which is also the buffer shown when there is nothing else |
| `+popup-*`, `+vterm/toggle`, `doom/escape`, `+magit/quit-all` | Zettel's own function for each |
| `doom-env-file` | a setting naming the environment file, which the installer writes from the login shell |
| The first-file and first-buffer hooks run while idle | a hook of Zettel's, run once when Emacs is first idle after the startup |

**The seams.** Where Doom has its own version of something Zettel does, Zettel
has one variable or hook, documented as public, whose default is Zettel's own.
The adapter sets it. Zettel's Lisp never asks whether Doom is there.

**The adapter** is `doom/app/zettel/` (`packages.el`, `config.el`, `doctor.el`),
so `(add-to-list 'doom-module-load-path "<checkout>/doom")` and `zettel` under
`:app` load it. It holds every Doom name:

- It loads Zettel on `doom-after-modules-config-hook`. As a plain `:app` module
  Zettel once loaded before Doom's default bindings, which then took its keys.
  The hook runs after every module and before the person's own `config.el`.
- It gives the leader table to `map!`, points the seams at Doom's versions, and
  carries the advice on Doom's own workspace commands.

**Without Doom, Zettel Emacs is complete too.** The installed app starts with
Zettel's own init directory (`emacs/`): plain Emacs with the packages Zettel uses, each
cloned at a pinned commit into Zettel's home and compiled there. It takes the
place of the stopgap Doom, reads the person's additions from `config/` as before,
and shares nothing with another Emacs.

**Moving the loader takes two landings.** A running Emacs reloads by reading the
module list from the root's `config.el`. The first landing teaches it to read
`lisp/zettel.el` when there is one, and the second moves the list. The root's
`config.el` then only loads the adapter, and goes once the owner's configuration
names the adapter.

**What holds the boundary.** A test byte-compiles every source in an Emacs with
only the declared packages, and fails on a function nothing defines, and on any
name of Doom's in `lisp/`. The Lisp suites run in that Emacs.

### The work

- The `zettel-extraction` workspace may split the decoupling across Opus
  subagents, by file or module, to shorten its wall clock time without lowering
  its quality. It creates no child workspace for it (owner ruling, 2026-12-23).
- Every Doom function, macro and variable Zettel calls gets an equivalent of
  Zettel's own, behind Zettel's names.
- The first count, of direct uses in `lisp/` and `config.el`, is about 35 Doom
  names. Most are the workspaces module (`+workspaces-*`, `+workspace/*`),
  the leader map and `map!`, `after!`, and the dashboard.
- What Zettel gets from Doom without naming it is not in that count, and is the
  first thing to measure: the packages Doom installs and pins (persp-mode,
  evil, company, treemacs, magit, vterm), its hooks, its popup rules, its
  `doom env` file, and its theme.
- The check is a plain Emacs, with no Doom on the machine, that loads the
  package and passes the same suites as the Doom one.
- The home, the starter and the command built in phase 2 do not depend on
  Doom, so they stay.

## Phase 5: the merge queue's context optimization and the test CPU governor become settings

The owner added this on 2026-12-23. It starts once phase 4 is deployed.

**The goal** is that the work of the `Zettel Optimization` workspace, which is
critical and has tokens to spend, is never handed to a smaller model, and that
the CPU governor never colors its test performance measurements.

### The merge queue's context optimization

A workspace entering the merge queue is compacted and switched to Sonnet
(`daemon/internal/merge/enqueuecompaction.go`). Each half becomes a setting of
its repository.

- The `zettel` command turns the whole optimization on or off for a repository,
  or either half alone: only the compaction, or only the model switch.
- `merge-queue status` reports the setting of each queue's repository.
- The `zettel-merge-queue` skill documents the setting, and states the general
  rule: a new queue feature or a change like this one updates the status report
  to show it, in the same change.
- Once deployed, the model switch is turned off for Zettel's repository. The
  compaction stays on.

### The test CPU governor

- The `zettel` command turns the CPU governor of test runs on or off. Today a
  run leaves it only by its own `-ungoverned -as-user`.
- Once deployed, it is turned off.

### Done, and the completion notice

- **No workspace waiting on this project is told it is complete before phase 5
  is done**: both settings deployed, the model switch off for Zettel, and the
  governor off. This comes on top of the earlier conditions, that phase 4 is
  deployed and every workspace has moved.
- The notice to `Zettel Optimization` says that the governor is off, that it
  must not turn it back on, and that it must make sure all of its leads and
  their implementers know not to either.

## Open questions for the owner

1. **Which Doom settings Zettel ships**, reviewed when the tracked `doom/` is
   written.
