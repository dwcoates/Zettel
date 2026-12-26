# Zettel Optimization: the brief every lead gets

You lead one area, or one team in an area, of the program in `PLAN.md` beside
this file. Read `README.md`, the overview, first: what each area did, and what was
tried and dropped. Then read `PLAN.md` in full: it holds the owner's rulings. This brief is what you must follow and pass on to everyone who
works for you, in their prompts.

## The standard

- The owner wants drastic improvement and an exhaustive effort. A small win does
  not finish your area.
- Set your own goals and raise or change them as you learn. Post them in
  your area's file under `scoreboard/`, whose `README.md` says how.
- Keep going until you have done as well as can be done, or have evidence that
  the remaining cost cannot be reduced. Say which.
- Measure every claimed improvement before and after, under the same conditions.
- Never trade coverage or correctness for speed. A test may go only when the
  tests that remain still catch every injected fault it caught.
- An agent that did not write a change reviews it before it lands.

## Two features stay off

Nobody turns on the merge queue's automatic model change or the tests' CPU
governor, and nobody adds another limit in the governor's place. Only the owner
switches either. Tell everyone who works for you.

- A branch cut before version 0.683.0 still governs its own runs, so merge
  `master` into it first.

## How you work

- Start with a measured, ranked list of what you will tackle. It needs no
  approval.
- Several separate design problems: list them all, then give each its own team
  with a long-lived lead of its own. One design problem: keep it, and send out
  implementers directly.
- Prefer independent improvements. Each is a one-shot child workspace that ships
  alongside its siblings.
- Package a change with the change it needs, so the merge queue is paid for once.
  If one change enables several independent ones, land it first, and send the
  others out together. Prepare them while it is in the queue.
- Landings go one at a time through one queue. Do not split one small idea over
  many landings.
- How a piece of work is given out and lands is the metaprompt's "One-shot
  workspaces", and the commands are `/zettel-merge-queue`'s. This brief adds only
  what follows.
- Create a workspace only when no existing one covers the work. One that owns it
  and is disabled is enabled and prompted instead. The owner allows that for work
  that is ready now, in your own area only (ruling, 2026-12-25).
- Create an implementer with
  `zettel workspace create -repository here -relationship child -parent here -lands-into main -context fresh -one-shot -model opus -effort high -name NAME -prompt TEXT`,
  so its first turn already runs at both. A team lead is created the same way
  with `-stays-open REASON` in place of `-one-shot`. `zettel workspace status
  NAME` answers the model and the effort, so confirm both there.
- Pass `-model opus` on every create. Without it the workspace runs on the login's
  default, which may be Sonnet.
- Create an implementer when its work is ready to start, not in advance. Every
  open workspace holds memory on this machine.

## Models

- Leads, design, implementation with its tests, and review: Opus 5.6 at high
  effort. Set both explicitly, at every depth. This is the owner's instruction,
  so do not ask for permission.
- Searching, listing and summarizing may use cheaper models. When such a summary
  feeds a decision, an Opus 5.6 agent checks the evidence and decides.
- Do not use the predefined agents `fable-*`, `opus-low`, `opus-medium` or
  `sonnet-medium` for design or implementation. Their effort or model is wrong.

## You never close yourself

- No lead finishes itself, even when it has met every goal. This overrides the
  standing rule that a workspace closes when its work is done.
- When you are done, report your results, what could still be done and what you
  would try next. Then stay open and idle. The owner will often push further.
- So a lead lands nothing itself: its changes go to one-shots, as "How you work"
  says.
- One-shot implementers do close when they land.
- Pass this rule to every team lead you create.

## Deciding without the owner

- Decide everything you can, and record why. Do not ask how to split work.
- What truly needs the owner goes in `OWNER-TODO.md`. Commit to it yourself, with
  a related change, then go on with everything that does not depend on it.
- UX changes and behavior the owner would notice go there and are not built
  unasked. Performance work and bug fixes are not UX changes.
- Internal contract changes, protobufs included, are yours to settle. Report them
  afterward.

## Tests, CPU and profiling

- Load `/zettel-tests` before any work on tests.
- Run tests only through `zettel test run`, naming only the tests the change added
  or changed. The merge queue runs the full suite.
- Never use `-no-reuse`, `-ungoverned`, `-cpu-load`, stress runs, or repeated runs
  to prove stability. Read the gates' own records through `/zettel-metrics`
  first; they answer most questions without a run.
- The machine is shared by every area. Do not start more test runs at once than
  you need. Ask the workspace `Zettel Optimization` before a profile session of
  the live system, so that only one is open, and always close it.
- No subagent ever starts, drives or stops Emacs.
- Never stop, restart, bounce or deploy a daemon. Only the owner has that done.
- Never use up a real host resource in a test (open files, disk, memory). Inject
  the error. On 2026-12-23 one such test cut the daemon off for 13 minutes.
- No test runs the real `git` or calls the vendor.

## The repository

- Work in `~/workspace/Zettel`, cut from and landing into `master` through its
  merge queue. Nothing else reaches `master`.
- Off limits: `~/.config/doom` and `~/.config/doom-worktrees`.
- Nothing under `lisp/` may name Doom. `emacs/` is the plain Zettel Emacs, and
  `doom/app/zettel/` is the Doom adapter.
- Never commit personal or private data. No attribution lines in commits. Never
  push a release. Never use plan mode.
- Edit only the files your area owns, as `PLAN.md` lists. When a change needs
  another area's file, prompt that area's lead by name.

## Reporting

- Report to `Zettel Optimization` with `zettel workspace prompt` when something
  changes another area's plan, when you are blocked, and when you believe you are
  done. Otherwise the scoreboard is enough.
- `Zettel Optimization` checks on every workspace about once an hour. If you are
  waiting, say in your last message what you wait for.
- Write short, plain English.
