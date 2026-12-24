# A deploy that finds no editor

Designed autonomously.

## Landed changes

### `zettel.v1.DeployComponentOutcome.no_editor`

- What: an empty arm, `zettel.v1.DeployNoEditor`, for the elisp of a deploy
  that found no Emacs connected.
- Why: `up_to_date` says every running instance reports the fresh build. With
  no instance connected nothing was compared, and on 2026-12-23 a deploy
  answered it while the editor ran an older build, linked to an older daemon.
- Rejected: a count of the editors checked on `DeployUpToDate`. A count of zero
  would still sit under an arm that says the editor is current, and every
  reader would have to compare it.
- Rejected: carrying the build on the arm. `DeployComponentOutcome.build` names
  the fresh build for every arm.
- An Emacs that connects later is decided by its own stream's first frame
  (`WatchDaemonResponse.elisp_current` or `reload_elisp`), so nothing is owed by
  the deploy.
- Consequence: a client older than the arm refuses the answer to a `Deploy` it
  sent itself. Emacs and the `zettel` command are both rolled out with it.
