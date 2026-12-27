# The checkout's layout

Every running component reads where Zettel's own files stand from one tracked
file, `.zettel/layout.json`, so a landing that moves a directory rewrites that
file and the version already running can still gate, build and deploy it. The
file also marks a directory as a checkout of Zettel. It never moves.

## The file

- Every path is relative to the repository root.
- `sources` are tracked: the render vocabulary, the prompts and metaprompts,
  the Lisp, Emacs and Doom directories, the scripts, the manifests, the images
  and the grammar.
- `artifacts` are built: the daemon binary, the shim bundle and the webapp
  dist. Their stamps stand beside them.
- An entry is never removed or renamed, because a version already running asks
  for it by name. A new entry may be added.
- A missing or malformed file, or a missing entry, is an error naming the file.
  There is no default.

## One resolver per runtime

`src/proto/vocab/layout.json` is the contract, and each resolver is asserted
against it:

| Runtime | Resolver |
|---|---|
| Go | `src/shared/layout` (fixtures: `src/shared/layout/layouttest`) |
| TypeScript | `src/shim/claude/src/layout.ts` |
| Emacs Lisp | `src/emacs/lisp/checkout-layout.el` |
| shell | `tools/lib/lib-layout.sh` |

- `src/daemon/reposcans/layoutcopies_test.go` fails a compiled copy of a listed
  location in a running component. Build, test and lint scripts are exempt,
  since each runs from the commit it is part of.
- A requirements manifest writes `{layout:NAME}` for a source.
- `.zettel/lifecycle.yaml`'s script paths are not in the layout: they are
  compiled into the daemon (`lifecycleconfig`, Pinned), so a script it names
  moves behind a forwarder.

## Sources and built artifacts

A source is looked up in the layout anew at each use, since a landing moves it
under a running process.

A built artifact does not exist at a new location until a deploy installs it.
So the installed places are recorded in `.zettel/installed.json`, which git
ignores:

- A build in place and a deploy write it. A daemon booting from where the
  layout names it writes it when there is none.
- Where there is no record, the artifacts are where the layout names them.
- A record that cannot be read in full is an error, never passed over for the
  layout.
- The daemon (`src/daemon/internal/installed`), the build and the commands
  (`bin/zettel`, `bin/zettel-emacs`, `bin/zettel-runtime`) find the installed
  artifacts through it.

## The window between a landing and the end of its deploy

1. The landing updates the checkout in place. The sources are at their new
   places at once. The artifacts, being untracked, stay where they were
   installed.
2. The running daemon goes on serving, spawning shims and being found by the
   commands at the recorded places.
3. The deploy builds, installs at the places the new layout names, and only
   then moves the record there.
4. The daemon hands over, even when its own build did not change: the
   successor is spawned from the newly installed binary and reads the record,
   so it serves the new webapp and replaces each shim with one from the new
   bundle.

A deploy that fails before the record moves leaves it where it was. One that
rolls back after moving it puts it back. Either way the daemon runs from the
old places, and the next deploy tries again.

- The old artifacts are left where they were, since running shims still read
  them. They are untracked, so they stay until removed by hand.
- The shim takes its module kind from the nearest `package.json`, which a
  moved source tree takes away from above an installed bundle, so the daemon
  writes one beside the bundle.
- A service whose definition names a source (the Watcher and the news digest,
  with `--prompts-dir`) has its definition applied again by every deploy, so a
  moved source reaches it.

## Forwarders

A running process can hold a location it read before the landing: the Watcher
and the news digest hold `--prompts-dir` until the deploy applies their
definitions, and an Emacs older than the move holds the metaprompt's path until
it restarts. The root's `prompts` and `metaprompt.md` are symbolic links into
`harness/` for them, held to the layout by
`src/daemon/reposcans/harnessforwarders_test.go`. A later landing removes them.

The scripts moved from `bin/` and `scripts/` into `tools/`. What a running or
installed version names without reading the layout keeps a forwarder at its old
place, which execs the new script with the same arguments and environment
(`tools/test/test-forwarders.sh`). All are temporary for the reorganization,
and one later landing removes them together:

| Old place | Who names it |
|---|---|
| `bin/test-all.sh`, `bin/test-all.sh.accepts` | the merge gate of a daemon already running, and the flags it reads beside the runner |
| `bin/with-cpu-load.sh` | a daemon already running, which looks for it beside the runner |
| `bin/deploy-landing.sh` | the lifecycle a daemon already running compiled in |
| `bin/hooks/slack-merged-reaction.sh` | the default hook a daemon already running compiled in |
| `bin/build-frontend.sh`, `bin/requirements.sh` | installs older than the layout |

The same later landing removes, with them:

- the `/scripts/` block of the root `.gitignore`, which keeps a checkout clean
  of what it still held untracked there;
- `tools/test/test-forwarders.sh`, its roster entries, and the forwarders'
  names in `src/daemon/reposcans/layout_test.go`.

## Each runtime

- The shim finds its checkout by the layout file above its own bundle, and
  resolves each metaprompt through the layout at each session start.
- Emacs finds its checkout by the layout file above the Lisp it loaded, and
  takes the module directory from the root the daemon pushes. A reload after
  the Lisp directory moved loads the modules, and the byte-compiled cache,
  from the new one.

What still needs an Emacs restart after `src/emacs/init/` or `src/emacs/doom/` moves:

- `src/emacs/init/`'s init files are read only as Zettel Emacs starts.
- `src/emacs/doom/`'s files are read as Doom starts, syncs or runs its doctor.
