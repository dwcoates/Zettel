# Zettel Optimization: questions for the owner

Only what truly cannot be settled without the owner. Any lead or implementer
commits here, with the change the question relates to. Look for an existing entry
first. Once the owner has answered, the team that raised it acts on the answer
and removes the entry in the same change.

UX changes and behavior the owner would notice belong here and are not built
unasked. Internal contracts do not: settle those and report them.

Each entry:

    ## The question, in plain words
    - Raised by: area and workspace, date
    - Options: each option, and the one recommended with its reason
    - Waits on the answer: what is held
    - Goes ahead without it: what is not

## May agents' own Go commands in this repository build with `-trimpath`?
- Raised by: area 6 Builds, `test-builds`, 2026-12-23
- What it is about: a Go command an agent runs by hand stores its results under
  its worktree's own path, so every worktree keeps its own copy. That was about
  a quarter of the 110 GB Go build cache on 2026-12-23. Test runs and deploys
  already pass `-trimpath` and share one copy.
- Options:
  - Set `GOFLAGS=-trimpath` under `env` in the repository's
    `.claude/settings.json`. Recommended: hand-run commands then reuse what the
    gates compiled. Panics in hand-run programs show module paths instead of full
    file paths.
  - Leave it. The cache stays within its bound, but useful entries are pushed
    out of it sooner.
- Waits on the answer: that one setting, because it is Claude Code's own config.
- Goes ahead without it: everything else in the area.

## How old a daemon database must a new version still open?

Today a new Zettel opens a database written by any version since October, by
running up to 263 upgrade steps in turn. Your own database takes each step once
and never needs it again. The steps matter only to an install that has not been
updated for a while.

- Raised by: Pruning, `test-pruning`, 2026-12-23
- Options:
  1. Recommended: open databases up to 30 days old. An older one is refused with a
     message naming the release to install first, which still holds every step. The
     old steps and their tests go, some 170 tests and 3,800 lines at most, in the
     most expensive unit test package there is.
  2. Keep every step for good. Each new step then makes every older step's test
     slower.
- Waits on the answer: removing old steps and their tests.
- Goes ahead without it: making the package's other tests cheaper.
