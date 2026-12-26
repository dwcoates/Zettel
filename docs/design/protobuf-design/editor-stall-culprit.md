# Editor stall culprits

The editor's `editor_stall` latency said how long its command loop was held,
never by what: after the 2026-11-25 12:32 deploy Emacs hitched 92 times in a
minute and no record named the work. Each stall now carries the work that held
the loop, so the stall is attributable from the shared log and the metrics.

## Assumptions (autonomous design)

- Objective: name, per stall, the timer, command, daemon connection handler,
  garbage collection or untimed remainder that held the loop longest.
- Systems: Emacs (measures and reports), the daemon (validates and records).
  No frontend component.
- Non-additive changes: none. `EDITOR_LATENCY_KIND_STALL` stays accepted.

## Landed changes

### `zettel.v1.ReportedEditorStall` and `ReportLatenciesRequest.editor_stalls`

- WHAT: a new repeated field of the request carries each stall with an
  `EditorStallCulprit`, a oneof of the kind of work (timer, process filter,
  process sentinel, command, garbage collection, unattributed). Timer and
  command name an `EditorStallFunction` (named symbol, or anonymous); filter
  and sentinel name the Zettel rpc method.
- WHY a separate message rather than a culprit field on
  `ReportedEditorLatency`: the culprit means nothing for the other editor
  latency kinds (an elisp reload, an input wait), so a field beside the kind
  enum would fail the adjacent-exclusivity test.
- WHY `EDITOR_LATENCY_KIND_STALL` is kept: Emacs and the daemon reload apart.
  An Emacs running the older stall.el keeps sending it to a newer daemon, and
  a stall queued by the older stall.el before a hot reload is still in the
  queue the reloaded latency-report.el sends. Both are recorded as the same
  `editor_stall` latency, without a culprit. It can be removed once no editor
  runs the older code.
- WHY the label vocabulary is closed this way: the rpc method is validated
  against the Zettel service descriptor; a function label names only
  Zettel's own functions (prefix `zettel`), folding every other into
  `other`. Emacs's own record carries every name, so a foreign culprit is
  still diagnosable from the log.
- Consequence accepted: a set-but-unassigned culprit (a newer editor's arm)
  is recorded under source `unknown` rather than refused.

### 2026-12-23: nine more kinds of work, and the host's sleep

Assumptions (autonomous design):

- Objective: no stall without a true name, and no host sleep counted as one.
  From 2026-12-15 to 2026-12-23, 1,280 of 1,697 s had none.
- Systems: Emacs (measures, reports, logs), the daemon (validates, takes the
  host's sleep out, records). No frontend component.
- Non-additive changes: none. `EditorStallUnattributed` stays accepted from an
  editor that has not reloaded, and a new editor never sends it.

#### `zettel.v1.EditorStallCulprit.work`

- WHAT: arms `redisplay`, `process_output`, `command_hooks`, `native`,
  `blocked`, `input_probe`, `stall_record`, `stall_report` and `elisp_reload`,
  each its own message, empty but for `EditorStallCommandHooks`, which carries
  the command as `EditorStallCommand` does.
- WHY `native` and `blocked` in place of one remainder: they call for opposite
  work. The first computes, the second waits.
- WHY the sampler's three steps are three arms: they are slow for unrelated
  reasons (window events, the log file, the report's queue).
- WHY a foreign process's output carries no name: Emacs calls every filter and
  sentinel under the same bindings and tells none which process it is for. The
  editor's record lists the processes still there when it is written.

#### `ended_at_ms` of `zettel.v1.ReportedEditorStall` and `ReportedEditorLatency`

- WHAT: the instant the measured stretch ended, optional.
- WHY: a stall is reported seconds after it ended, and later still when the
  daemon was away, so without it the
  daemon cannot tell which of the host's sleeps it overlaps. An editor that has
  not reloaded sends none, and its stall is recorded whole.
- WHY the daemon decides and not the editor: Emacs has no clock that stops while
  the host sleeps.

#### `zettel.v1.ReportLatenciesSuccess.slept_stalls`

- WHAT: each reported stall the host slept through part of, by its
  `ended_at_ms`, with the seconds slept.
- WHY in the answer: the editor's log is what ranks stalls by their full names,
  so the sleep the daemon found has to reach it.
- WHY outside the outcome oneof: it says what the daemon found, whether or not
  metrics are on.
- Rollout: an older editor refuses a field it does not know, and is never sent
  this one, since only a stall with `ended_at_ms` can be named here.
