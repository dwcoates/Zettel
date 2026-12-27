---
name: zettel-update-harness
description: Change the agent harness Zettel gives its agents — the metaprompt every session loads, a repository's AGENTS.md or CLAUDE.md, a skill, the daemon's prompt briefs, or any agent convention — by putting each instruction in its ONE right home, removing every restatement of it elsewhere, keeping a skill's availability (global, or this repository only) in step, and landing it through the merge queue. Use whenever any instruction to agents is added, changed, moved or retired, whenever the user asks to "update the metaprompt", "put this in AGENTS.md", "make a skill for this" or to codify a rule, whenever a rule turns out to be stated in more than one place, and whenever a skill should become available to other repositories or stop being so.
argument-hint: "<the instruction to add, change, move or retire>"
lineage_root: user.dodge.skills.zettel-update-harness
---

## What This Skill Does

Places one harness change in its one home and lands it. Every instruction to agents lives in exactly one place; every other file that needs it points there. The homes, and the test that picks each:

| Home | Holds | Test |
|---|---|---|
| A memory | a fact about the user, or one that holds only for a period | It would be wrong to tell every future agent as a standing rule. |
| The user's rules (`config/metaprompt.md` in Zettel's home) | what THIS user wants of every agent: the engineering values that hold everywhere, their git, testing and writing preferences | It would still hold in an unrelated repository on an unrelated task, and another user of Zettel could want otherwise. |
| Zettel's metaprompt (`harness/metaprompt/base.md`) | how ANY agent works inside Zettel: how it uses the application on every task, and how its responses are laid out | It holds on every task, for every user of Zettel. |
| A GLOBAL skill | the procedure for one kind of task or tool that agents need in ANY repository, Zettel's application verbs included | It is needed only while doing that task, and outside Zettel's own repository too. |
| A REPOSITORY skill | the procedure for one kind of task that only work on this repository's own code needs | It is needed only while doing that task, and only here. |
| A repository's `AGENTS.md` | the facts and contracts of that codebase: architecture, its invariants, how to build and test it, its conventions | It would still hold for a different person contributing to that repository. |

## Arguments

| Argument | Behaviour |
|---|---|
| `<the instruction to add, change, move or retire>` | The one harness change to place and land. |

## Steps

1. Classify the change.
  - a. Walk the home table top to bottom and take the FIRST home whose test the instruction passes.
  - b. When the instruction passes more than one test, take the narrowest home that is loaded everywhere the instruction applies.
  - c. CRITICAL: how agents behave when using Zettel as an application, in any repository, NEVER goes in an `AGENTS.md`. It goes in Zettel's metaprompt when it applies to every task, and otherwise in a GLOBAL skill.
  - d. A memory is never written here: propose it in the response's memory branch, as the metaprompt's memory rule requires, and stop.

2. Find the instruction's current home and every restatement of it.
  - Search both metaprompts (Zettel's and the user's), every `AGENTS.md` and `CLAUDE.md` in the repository, every skill, and the daemon's prompt briefs for the rule's wording and its subject.
  - Record each hit as either the home (step 1's answer) or a restatement.

3. Write the instruction in its home, and only there.
  - *NOTE*: a workspace with other work in hand, a lead included, hands the change to a one-shot child before this step, and the child runs steps 3 to 5.
  - a. A skill home is edited through `/create-or-update-skill`, dispatched in an `Agent` (`subagent_type: sonnet-medium`) that edits only that skill and returns `DONE` or `FAILED: <reason>` as its last line.
    - `DONE`: continue to step 3b.
    - `FAILED`: IMMEDIATELY stop and surface the reason.
  - b. Every restatement found in step 2 is replaced by a one-line pointer naming the home, or deleted where no pointer is needed.
  - c. NEVER restate the instruction in a second file "so it is loaded". A home that is not loaded where the instruction applies is the wrong home: return to step 1.

4. Keep skill availability in step (only when a skill is created, renamed, retired, or moves between GLOBAL and REPOSITORY).
  - a. A GLOBAL skill has a row in `/zettel-install`'s skill availability table AND an install requirement that links it into the user's skills directory.
  - b. A REPOSITORY skill has a link in this repository's own skills directory and NO global link.
  - c. A retired skill keeps a retired requirement, so a machine that linked it has the link removed.
  - d. The repository's tests check that the availability table and the requirements agree; run them with the touched suites.

5. Land the change.
  - Invoke `/zettel-merge-queue` and finish the workspace that wrote the change, placement back.
  - *NOTE*: the metaprompt is read back by its own suites, so a metaprompt edit runs those suites at the gate like any code change.

## Where files go

The rules for this repository's directory tree. A new file goes where the table
says, and `src/daemon/reposcans/layout_test.go` fails a landing that adds an
unlisted entry to the root or directly to `docs/`, `src/` or `src/services/`.

| Directory (as it is today) | Holds |
|---|---|
| `src/daemon/`, `src/emacs/lisp/`, `src/emacs/init/`, `src/emacs/doom/`, `src/launcher/`, `metrics/`, `src/proto/`, `src/tree-sitter-tldr/` | one system each, with its tests |
| `src/services/<name>/` | one auxiliary service behind the daemon each, a Go module of its own with its `AGENTS.md`: `chessboard`, `login`, `news-digest`, `resources`, `watcher`, `wifi` (its helper app in `wifi/helper/`), and `learn` |
| `src/services/AGENTS.md` | what every auxiliary service and platform service keeps |
| `src/launcher/`, `src/metrics/` | the macOS app and the metrics store, one system each, with its tests |
| `src/shared/` | the Go module the daemon and the services share |
| `wifi-helper/` | only the forwarder an older daemon's deploy runs |
| `src/shim/claude/`, `src/webapp/` | the shim that drives the Claude SDK, and the browser interface |
| `src/shim/AGENTS.md` | what every vendor's shim keeps |
| `src/store/`, `src/sidecar/claude/`, `src/shim/lock/`, `src/shim/vendor-holder/`, `src/sockethold/` | the store, the sidecar and the processes beside the shim and the daemon, one Go module each |
| `src/logging/` | the logging library every runtime records through (`go/`, `ts/`) |
| `tests/e2e/`, `tests/testdata/` | the end-to-end suite, and the test data several systems share; one system's own test data goes beside that system |
| `tools/{build,deploy,install,diagnose,lint,test}/`, `tools/lib/` | the scripts, grouped by what they do, and the shell libraries, each script's test and private fixtures beside it |
| `tools/test/` | also the test runner (`runner/`), the test service (`service/`) and the timing history (`test_time.csv`) |
| `bin/` | commands only: `zettel`, `zettel-install`, `zettel-runtime`, `zettel-emacs`, `zettel-emacs-refresh`, `logs.sh`, beside the temporary forwarders of `docs/developer/checkout-layout.md` |
| `harness/metaprompt/`, `harness/prompts/` | the metaprompts and the daemon's briefs |
| `metaprompt.md`, `prompts` (at the root) | only the forwarding links to `harness/` for a version already running |
| `skills/` | every skill, one copy, linked for each vendor |
| `src/emacs/` | the three Emacs directories above, and the commit hook the Lisp installs (`prepare-commit-msg-emoji.sh`) |
| `.githooks/` | this repository's own hooks |
| `assets/` | images |
| `docs/user/` | the user guide |
| `docs/developer/` | how each system works today, the logging contract included |
| `docs/design/` | design records: `protobuf-design/` and the `design-*.md` files |
| `docs/plans/` | work not finished: plans and proposals |
| `docs/decisions/` | the owner's rulings, judgment-call logs and policies |
| `docs/operations/` | lead notes, the remediation changelog and `release/` |
| `docs/investigations/` | dated records, named `YYYY-MM-DD-<subject>.md` |
| `docs/archive/` | finished and superseded plans, audits, status files and mockups; archive, never delete |
| `docs/optimization/` | the optimization program's records |
| `docs/todo.md` | deficiencies whose fix cannot start yet |
| the root | `README.md`, `LICENSE`, `AGENTS.md`, `CLAUDE.md`, `requirements.json`, `go.work`, `go.work.sum`, dotfiles, and the loose files a later move takes away |

- A NEW SYSTEM GETS ITS OWN DIRECTORY, never a corner of another system's.
- A plan moves from `docs/plans/` to `docs/archive/` once the code shows it built.
- A new root, `docs/`, `src/` or `src/services/` entry is added to the scan's approved list only when
  these rules give it that place.

The agreed TARGET tree, which landings are still moving the code to: the table
above is where things are today. `docs/investigations/2026-12-26-directory-move-trace.md` says which
moves need a version deployed first.

| Target | Holds |
|---|---|
| `src/` | one directory per system (`services`, `shared`, `launcher`, `metrics`, `store`, `sidecar`, `shim`, `sockethold`, `logging`, `daemon` and `proto` exist already): `daemon`, `shim/{claude,lock,vendor-holder}`, `sidecar/claude`, `store`, `webapp`, `emacs/{lisp,init,doom}`, `launcher`, `metrics`, `sockethold`, `proto`, `logging`, `tree-sitter-tldr` |
| `src/services/` | the auxiliary services behind the daemon: `chessboard`, `login`, `news-digest`, `resources`, `watcher`, `wifi` (with `wifi/helper`), `learn` |
| `tests/` | `e2e`, and `testdata` that belongs to no single system |
| `harness/` | `metaprompt/{base,lead,merge-queue,queue-bypass}.md` and `prompts/` |
| `assets/` | images |

## Notes

- CRITICAL: One instruction, one home. A second copy anywhere is a defect to remove, never a convenience to keep.
- CRITICAL: NEVER put Zettel's application behavior in an `AGENTS.md`; only contributors to Zettel's own code read it.
- IMPORTANT NOTE: A memory change is proposed, never written, by this skill.
- IMPORTANT NOTE: Editing a file outside the current repository still needs the user's per-use permission; this skill grants none.
- IMPORTANT NOTE: A notice the daemon sends one workspace about another (a retarget, a new child or sibling, a landing, a close) is written as concisely as it can be: only what the receiver needs to act or to know, no pleasantries, no restating what it already knows, one or two short sentences. Keep the "notice only" line brief and list names rather than describing them.
- CRITICAL: NEVER merge by hand; the merge queue is the only path to the main branch.
