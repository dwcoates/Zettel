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

## May the page skip an unreadable row that a newer push replaced before it was drawn?
- Raised by: area 9, `perf-webapp-feed` (change `feed-draw-newest-only`), 2026-12-23
- What changes: the page will draw a row only in its newest state. A row that its card
  cannot read is found out as it is drawn, so one replaced while it waited is no longer
  reported. Every row that is drawn still reports it, and a push with a field the page does
  not know is still refused as it arrives.
- Options: accept it (recommended: nobody would have seen that state, and a daemon that keeps
  sending unreadable rows is still reported by the newest one), or keep drawing every push of
  a row, which gives up the change: 300 waiting pushes of one response took 306 ms to draw
  and take 15 ms with it.
- Waits on the answer: landing `feed-draw-newest-only`, which is finished and tested
- Goes ahead without it: the team's other changes
