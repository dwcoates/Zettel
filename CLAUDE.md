# CLAUDE.md

Zettel is a workspace app for Claude Code agents, fronted by Emacs. The rules
for working on it are in `AGENTS.md`, and each system's own directory has an
`AGENTS.md` too. Read the ones for what you are changing.

## Layout

- `src/emacs/lisp/`: the Emacs frontend and its tests.
- `src/emacs/init/`: the init directory Zettel Emacs starts with, and the packages it pins.
- `src/emacs/doom/`: what loads Zettel in a Doom Emacs of the user's own.
- `src/tree-sitter-tldr/`: the grammars of the TLDR tree.
- `assets/`: the images Emacs and the webapp draw.
- `src/daemon/`: the resident Go daemon and the `zettel` command.
- `src/shim/claude/`: the shim that drives the Claude SDK.
- `src/webapp/`: the browser interface.
- `src/services/`: the auxiliary services, one directory and Go module each
  (the knowledge graph service is `src/services/learn/`).
- `src/store/`, `src/sidecar/claude/`: the record store and the file-plane
  sidecar.
- `src/shim/lock/`, `src/shim/vendor-holder/`, `src/sockethold/`: the processes
  that run beside the shim and the daemon.
- `src/logging/`: the shared logging library, Go and TypeScript.
- `src/shared/`: the Go module the daemon and the services share.
- `src/launcher/`: the macOS app.
- `src/metrics/`: the metrics store's manifest and scrape config.
- `src/proto/`: the wire contract, and the code generated from it.
- `tools/`: the scripts, each with its test beside it: `build/`, `deploy/`,
  `install/`, `diagnose/`, `lint/`, `lib/` (the shell libraries) and `test/`,
  which also holds the test runner (`runner/`), the test service (`service/`)
  and the timing history.
- `tests/`: the end-to-end suite (`e2e/`) and the test data several systems
  share (`testdata/`).
- `skills/`: the skills Zettel installs.
- `harness/`: the metaprompts (`metaprompt/`) and the daemon's prompt briefs
  (`prompts/`). The root `metaprompt.md` and `prompts` only forward there for a
  version already running.
- `bin/`: the commands, the installer (`bin/zettel-install`) among them.
- `docs/`: `user/` (the user guide), `developer/` (how each system works),
  `design/`, `plans/` (unfinished), `decisions/`, `operations/`,
  `investigations/`, `archive/`, `optimization/` and `todo.md`.

Where a new file goes is "Where files go" in
`skills/zettel-update-harness/SKILL.md`. A scan fails an unlisted entry in the
root or directly in `docs/`, `src/` or `src/services/`.

## Testing

- Every addition or change has corresponding tests, one case per edge case.
- Tests run through `zettel test run`, naming only the tests the change added or
  changed. The full suite is the merge queue's gate. The `zettel-tests` skill
  says how.
- One test file per source module: tests for `src/emacs/lisp/status.el` go in
  `src/emacs/lisp/test-status.el`.
