# What a directory move breaks in a running or installed Zettel

Date: 2026-12-26. Read-only trace of the question: can a Zettel that is already
running or installed, at its old version, build, gate and deploy a commit in
which the directories of the agreed target tree have moved?

"Confirmed" means the line was read in this checkout (or in the `0.681.5` tag).
"Inferred" means it follows from those lines and was not run.

## The agreed target tree

The `src/services/` grouping is agreed: `chessboard`, `login`, `news-digest`,
`resources`, `watcher`, `wifi` (with `wifi-helper` as `wifi/helper`) and
`learn`.

## Who reads what, and when

- **OLD** means the value is compiled into, or was loaded by, the running or
  installed version. A move breaks it unless that version is replaced first.
- **NEW** means the value is read from the files of the commit being landed, so
  the move can change it in the same commit.
- A landing changes the main checkout in place. A running OLD process then reads
  NEW files at OLD paths until it is replaced.
- Untracked files (`webapp/dist`, the shim's `dist` and `node_modules`,
  `daemon/bin/`) do not move with `git mv`.

## Findings on the services' build and deploy paths

### The daemon-module services (chessboard, login, news-digest, resources, watcher, wifi)

Safe to move in one landing. Confirmed:

- The OLD daemon passes only target names to the build
  (`daemon/internal/deploy/builder.go:37`, `Targets`) and runs NEW
  `bin/build-frontend.sh` (`builder.go:203`).
- Where each service's source is, is NEW:
  `bin/build-frontend.sh:270` onward (`WIFI_DIR="$ROOT/daemon"` and its
  `_PACKAGE`, and the same pair for each service), and
  `bin/lib-deploy-stamp.sh:475` (`deploy_stamp_go_target`, which names
  `daemon` and `./cmd/zettel-<name>` for all six).
- The staged paths and the installed paths are `cache-bin/zettel-<name>` and the
  binaries under Zettel's home (`proto/vocab/staged-build.json`). They do not
  name a source directory and must not change.
- launchd and systemd entries run the installed binaries under Zettel's home,
  never the checkout (confirmed in this machine's plists).
- No Go code of the daemon reads a service's source directory at run time.

What the move itself has to do:

- **Go module boundary.** All six commands import `zettel/daemon/internal/...`
  packages, and most of those packages are also the daemon's. A directory at
  `src/services/` is outside `daemon/`, so it cannot be part of module
  `zettel/daemon`. It needs either its own module whose path is under
  `zettel/daemon/` (Go's `internal/` rule is by import path; inferred, not
  built here), or shared packages moved out of `internal/`.
- Packages only one service imports today (confirmed with `go list -deps`;
  these are the ones that are that service's own):
  - chessboard: `chessboard`, `chessboardmetrics`
  - news-digest: `newsdigest`, `newsdigestrpc`, `newsdigeststore`
  - resources: `resourcesrpc`, `storagesweep`, `webfootprint`
  - watcher: `ghclient`, `prwatch`, `slackwatch`, `watcherhost`,
    `watcherserver`, `watcherstore`
  - wifi: `hotspotdata`, `wifimetrics`
  - login: none
- Update in the same commit: `go.work`, `bin/build-frontend.sh`,
  `bin/lib-deploy-stamp.sh`, `daemon/components.json`, the rule tests in
  `daemon/reposcans/daemonrules/`, and the roster's `GoTrees` and suite inputs
  (`testrun/roster/roster.go:958`), which must cover `src/`.
- `watcher` and `news-digest` run with `--prompts-dir {module}/prompts`
  (`daemon/requirements.json`). That path moves with `harness/`, not with the
  services.

### learn

Safe in one landing. `LEARN_DIR` is NEW (`bin/build-frontend.sh:267`), the root
`requirements.json` includes `learn/requirements.json` as data, and `go.work`
lists `./learn`.

### wifi-helper (to `src/services/wifi/helper`)

**Not safe as a plain move.** Confirmed:

- The OLD daemon runs `bash <checkout>/wifi-helper/build.sh {out} --reuse
  {installed}` (`daemon/internal/deploy/builder.go:221`). This is the same in
  `0.681.5`. With the script gone, every deploy fails at build step `wifi`.
- `proto/vocab/staged-build.json` records the command as
  `wifi_helper_command`, and a test holds the daemon's builder to it.

The smallest way through, in one landing: keep `wifi-helper/build.sh` as a
forwarder that `exec`s the new script with the same arguments, point the new
daemon and `requirements.json` (`build.module`) at the new path, and delete the
forwarder in a later landing, once no install still runs the old daemon.

`wifi-helper/build.sh` hashes its own sources, `build.sh` included
(`source_hash`). Moving it changes its relative paths to `bin/`, so the hash
changes and the app is built and signed once more, which can ask for the
keychain password (inferred).

## The other planned moves

### `bin/` scripts to `tools/`: not safe in one landing

OLD names (confirmed):

| Named by | Path | When it breaks |
|---|---|---|
| `daemon/internal/deploy/builder.go:203` | `bin/build-frontend.sh` | every deploy |
| `daemon/internal/deploy/servicetool.go:118` | `bin/requirements.sh` | every deploy that ensures a service or holder |
| `daemon/internal/merge/remediationfinish.go:99` | `bin/land-direct.sh` | a deploy remediation landing |
| `.zettel/lifecycle.yaml`, from the daemon's own build (below) | `bin/test-all.sh` | the merge gate |
| the same | `bin/deploy-landing.sh` | the deploy hook |
| the same | `bin/push-release.sh` | the queue-drained release push |
| `daemon/internal/lifecycleconfig/stages.go:111` | `bin/hooks/slack-merged-reaction.sh` | the default post-deploy hook |
| `daemon/cmd/zettel/logsreader.go:65` | `bin/logs.sh` | stays in `bin/` |
| `lisp/daemon.el:184` | `bin/build-frontend.sh` | a cold start or build from a running Emacs |
| `lisp/commands.el:545`, `lisp/doctor.el:221` | `bin/push-release.sh`, `bin/requirements.sh` | those commands, until Emacs reloads |

**The daemon reads its own repository's `lifecycle.yaml` from a copy built into
it** (`daemon/internal/lifecycleconfig/lifecycleconfig.go:100`, `Pinned`;
`bin/build-frontend.sh`, `daemon_config_flags`). Editing the file in the same
commit as a move does not help: the running daemon gates that commit with the
old script paths.

A first landing must therefore put each script at its new path, leave a
forwarder at the old one, and name the new path in `lifecycle.yaml`, the daemon
and Emacs. Once that daemon is deployed, a second landing removes the
forwarders.

`bin/zettel`, `bin/zettel-emacs`, `bin/zettel-emacs-refresh`,
`bin/zettel-install` and `bin/logs.sh` stay, so the links and the launcher that
name them hold.

### `daemon`, `shim/claude`, `webapp`, `proto`, `emacs/*`: not safe in one landing

OLD names (confirmed):

- Live install locations, compiled into the daemon:
  `daemon/internal/deploy/install.go:66-82`
  (`agent-shim/claude/shim/dist/main.js`, `webapp/dist`,
  `daemon/bin/zettel`).
- The checkout's locations: `daemon/internal/checkout/checkout.go:18` (the
  marker `proto/vocab/home.json`, which is how a daemon binary finds its
  checkout) and `:119-160` (vocab, shim bundle, webapp dist, `prompts`,
  `requirements.json`, the shim's build stamp).
- The elisp build: `daemon/internal/buildid/buildid.go:73` and `:121`
  (`lisp/loader.el`, `lisp/<module>.el`).
- The running Emacs: its root is the parent of the directory its `lisp/` files
  stand in (`lisp/daemon.el`), and it refuses a reload pushed for any other
  root (`lisp/elisp-build.el:418`). `lisp/daemon.el:145` and `:212` name
  `webapp/dist` and `daemon/bin/zettel`.
- The running shim resolves the module as four directories above its own
  `dist/` (`agent-shim/claude/shim/src/metaprompt.ts:45`).

Not OLD: the staged layout under `--out` is an interface the OLD daemon reads
(`proto/vocab/staged-build.json`, "a fact here may be added but never removed or
changed"). A move of sources must keep the staged paths as they are.

What would happen on a one-landing move (inferred): the OLD daemon installs the
new build at the old paths, the successor daemon looks for its bundle, webapp
and marker at the new ones, and the elisp build read fails at the deploy's
decide step.

What the version deployed first must do:

1. Take every live path (marker, vocab, shim bundle and stamp, webapp dist,
   daemon binary, prompts, elisp loader and modules, metaprompts, script paths)
   from a description of the layout that it reads from the checkout, anew at
   each deploy, instead of compiled constants. A tracked file at a fixed path,
   which the move rewrites, does this.
2. Hand the successor daemon and each new shim the new locations.
3. Have Emacs accept a reload of the repository root after its `lisp/` moved, or
   require a restart of Emacs. `emacs/init/` and `emacs/doom/` need one either
   way.

Old shim processes outlive a deploy until their work ends, and read their
metaprompt files at each session start, so a file they name must stay until they
are replaced.

### `metaprompt*.md` and `prompts/` to `harness/`: not safe in one landing

- The OLD shim reads `metaprompt.md`, `metaprompt-lead.md`,
  `metaprompt-merge-queue.md` and `metaprompt-queue-bypass.md` at the checkout's
  root, at each session start (`metaprompt.ts:59-77`), and fails the start when
  one is missing.
- The OLD daemon reads `<checkout>/prompts` (`checkout.go:142`), and the
  installed `watcher` and `news-digest` service entries pass it as
  `--prompts-dir`.
- `lisp/input.el:192` names `../metaprompt.md`.

It needs the same layout-reading version first, and every old shim replaced
before the root files go.

### `store`, `sidecar/claude`, `shim/lock`, `shim/vendor-holder`, `sockethold`, `logging`, `launcher`, `metrics`: safe in one landing

The OLD daemon passes target names only, and NEW scripts resolve their sources.
Their requirement manifests are reached through the `includes` list of the root
`requirements.json`, which is data
(`daemon/internal/holderensure/holderensure.go:90`). Update `go.work`, the
modules' `replace` lines, the build and stamp scripts, the manifests and the
roster in the same commit.

`launcher/EmacsStarter/starter.c` is read by `bin/requirements.sh:2424` (NEW),
and the installed starter calls `bin/zettel-emacs`, which stays.

`shim/lock` and `shim/vendor-holder` are built by the script and installed into
Zettel's home, so they do not wait on the shim itself.

### `tree-sitter-tldr`: one landing, with a gap in a running Emacs

`lisp/prompt-entries.el:88` names `tree-sitter-tldr/tldr_prompt/src` under the
checkout. The daemon links the grammar at build time (NEW). A running Emacs that
has not yet reloaded looks at the old path (inferred).

### `tests/` (`e2e`, `testdata`), `tools/test/` (`testrun`, `testservice`): safe in one landing

No running component reads them; the gate runs the runner the NEW tree builds
(`bin/test-all.sh:163`, `$MODULE_ROOT/testrun`). This holds only while
`bin/test-all.sh` itself stays where the running daemon's copy of
`lifecycle.yaml` names it.

### `assets/`, `scripts/`, `hooks/`

- `images/`: `lisp/status.el:1261` and `:1420` read `../images`. The reload that
  follows a deploy moves Emacs on; images drawn before it may be missing
  (inferred).
- `scripts/`: no running component names it. Safe.
- `hooks/`: `lisp/emoji.el:380` copies the hook into a repository when asked, so
  installed copies are unaffected. Safe.

## Skill links, command links, git hooks

- `~/.claude/skills/<name>` links to `<main checkout>/skills/<name>`, and
  `~/.local/bin/{zettel,zettel-emacs,zettel-emacs-refresh}` to
  `<main checkout>/bin/`. A deploy does not relink them; only
  `bin/zettel-install` does (`bin/requirements.sh`, `install_skill_link`,
  `install_command_link`). `skills/` and those commands stay, so nothing breaks.
- Each skill's `zettel` link points at `../../bin/zettel`. Stays.
- `core.hooksPath` is `<main checkout>/.githooks`. Stays.

## Updating other installs

No updater was found. An install updates by pulling into its checkout and then
either deploying with its running daemon or restarting cold (inferred). Every
"version deployed first" above therefore means a release every install must pass
through: pull to it, deploy, and only then pull further. The alternative for one
who skipped it is to stop Zettel, pull, run `bin/zettel-install` and start
again, so that no old process takes part.

## Removing the root `config.el`, `packages.el` and `doctor.el`

`config.el` also carries the module list an install at `0.681.5` or older reads
to name a checkout's elisp build (confirmed in that tag's `buildid.go`: it reads
`config.el`, not `lisp/loader.el`). Removing it needs:

1. A bridge release that still has `config.el`, which an install at `0.681.5`
   or older deploys before anything newer; or the stop-and-reinstall route
   above.
2. Any Doom configuration that loads Zettel's root directory as a module moved
   to the documented way: `doom/` on `doom-module-load-path` and `zettel` under
   `:app`. `packages.el` and `doctor.el` serve only the root-directory way.
3. In the removing commit: `zettel-released-module-list` and its two tests
   (`lisp/test-rules-modules.el`, "The root's config.el"), the fallback for a
   checkout from before the move (`lisp/elisp-cache.el:127` and its case in
   `lisp/test-elisp-cache.el`), the three names in the roster's ERT inputs and
   always-run list, and the "Entry points" and module-list lines of `AGENTS.md`.

## Legacy scripts

- `bin/zettel_workspace` and `bin/zettel_workspace_open`: nothing in the
  repository runs them but their two harnesses (`testrun/roster/roster.go`), and
  `AGENTS.md` mentions the harnesses. No requirement links them onto `PATH`.
  Whether the user runs them by hand cannot be told from the repository.
- `bin/loc-analyze.sh`, `bin/async-probe.sh`, `bin/async-probe-gaps.sh`:
  nothing names them but themselves (and the two probes each other). Unused as
  far as the repository shows.

None of them was deleted.

## Documents a running version reads at their old path

None is read as a file by running code. Running code only names some in
messages (`docs/USER-GUIDE.md` in `daemon/internal/usersetup/usersetup.go:11`
and `lisp/verbs.el`), and the standing prompts give agents
`docs/LEAD-NOTES.md`; both are text that the move updates, and the old text
stands until the next deploy. `bin/land-direct.sh` finds the remediation
changelog by the pattern `*REMEDIATION-CHANGELOG.md`, so it follows a move. No
document had to be left behind.

## Closing note, 2026-12-27: the moves have landed

Every move traced above has landed, and the forwarders and temporary blocks they
needed are removed. The layout file the moves read arrived in `0.739.2`. The
harness, the backends under `src/`, the Emacs directories, the webapp and shim,
the scripts, and the daemon and protocol moved in the landings from `0.739.2` to
`0.744.0`. The root's `config.el`, `packages.el` and `doctor.el` were removed
last, once the owner's own Doom configuration loaded
`src/emacs/doom/app/zettel/adapter.el` instead.
