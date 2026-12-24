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

## After a deploy that replaces the daemon, should the hot reload card's elisp row finish?

- Raised by: handovers, `emacs-stream-at-handover`, 2026-12-24
- Today the row reads "waits for the new daemon" until the next deploy, because
  nothing tells the card when the new daemon has checked Emacs.
- Options: (recommended) the row finishes when Emacs connects to the new daemon,
  reading "every Emacs runs the fresh elisp" or "pushed to 1 Emacs, which loads
  it itself", because that is when it is decided; or leave the row as it is.
- Waits on the answer: that one row of the merge queue lead's card.
- Goes ahead without it: everything else. Emacs itself is reloaded either way.
