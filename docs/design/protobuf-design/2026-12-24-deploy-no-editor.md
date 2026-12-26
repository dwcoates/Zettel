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
- A deploy with this arm never counts as one that changed nothing, so its
  check stands: the elisp it put in the checkout was compared with no editor.
- Consequence: a client older than the arm refuses the answer to a `Deploy` it
  sent itself. An Emacs still on older elisp can meet that once, in the
  handover that brings the arm in. The deploy itself is unaffected.
- `frontend.v1.FeedHotReloadSkipped` draws it on the hot reload's card. Its
  comment now also covers a step with nothing connected to act on.

### `zettel.v1.UpdateProductionCheckError.not_yet_adopted`

- What: the refusal of a fold naming a workspace an older daemon still serves.
- Why: the refusal had no arm, so the lead read an unnamed failure and the
  daemon wrote a warning for each. A fold closes one workspace and prompts the
  other, so it is refused before it writes and asked again after the handover.
- Rejected: folding anyway and closing later. The sites would have moved with
  the folded workspace still open and no way to fold it again.
