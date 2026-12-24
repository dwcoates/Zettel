# Create with effort

A workspace's reasoning effort could be set only by a second command, after its
session had started. On a workspace created without a prompt that command was
refused with a false reason (the model does not accept the effort). The owner
asked that a create take the effort as it takes the model, that the refusal
tell the truth, and that a workspace's status answer both.

## Assumptions (autonomous design)

- What a model accepts is known from the catalog the login last served
  (`account_model_catalogs`), whose rows carry each model's capabilities.
  Evidence tier: existing code (`topbar.acceptedLevels`,
  `workspace.CreationCatalog`).
- The level a session starts at is the workspace's recorded pick, which every
  StartSession states (`Fleet.startSessionRequest`). A create therefore records
  a pick, and the first turn already runs at it. No shim contract changes.
- Why the old refusal was false: a workspace that never had a session has no
  model on its topbar, so no catalog row matched it, and "nothing known" and
  "takes no level" were one answer (`topbar.EffortLevels` answered false for
  both).

## Iteration sequence

The create's field and its two refusals, then SetEffort's two refusals, then
the status fields. Every response keeps its existing outcome oneof.

## Landed changes

### `CreateWorkspaceRequest.effort`

- WHAT: an optional `conversation.v1.AgentEffortLevel`. UNSET means the login's
  own level. A present UNSPECIFIED is Connect InvalidArgument.
- WHY: a second command races the first turn, which runs at the wrong level.
- The enum is imported, never respelled: it is a closed set of scalars, not a
  state.
- Consequence: the field is part of a create's identity (`createKey`) and of a
  create held for the network, or two creates differing only in effort would
  join and a held one would forget its level. Both spellings omit an unset
  effort, so a request naming none keys as it did before.

### `CreateWorkspaceError.effort_not_supported` / `.effort_capabilities_unknown`

- WHAT: the first names the levels the model does accept (empty means it takes
  none). The second says the level cannot be checked.
- WHY: a level the model does not take must be refused loudly, before anything
  is named or built, beside the model's own check.
- Unknown is refused rather than accepted: a level accepted unchecked would
  fail at bring-up, where only the log says so, and the workspace would run at
  another level. This matches `model_catalog_unknown`.
- The model checked is the one the session starts under: the create's, else the
  forked workspace's, else the login's default. A fork of a transcript records
  no model, so its `model` field is unset and the caller names one.
- A fork given an effort records the model it was checked against as its own.
  With none recorded a fork starts under whatever its transcript last ran on,
  which could differ from the model checked. A fresh session records none: the
  login's default is what both the check and the start read.
- A fork of a workspace with no conversation is refused as that, not as an
  unknown effort.

### `SetEffortError.capabilities_unknown` / `.cold_gate`

- WHAT: `not_supported` now means only that the model is known not to take the
  level.
- WHY: the old arm stated a falsehood in both of these cases. The cold gate was
  found while tracing the first: a parked session withholds its controls, which
  also read as "takes no level".
- With no session, the level is checked against the login's catalog and kept;
  the shim is started for it, as every topbar pick on a sessionless workspace
  already does (owner request, 2026-10-29). A shim gone or unreachable is no
  session either.
- A request answered with a failure changes nothing: the level is only tried in
  memory while a session that may have just started is asked, and is recorded
  once it stands. Otherwise a refused level came into force at the next start.
- `capabilities_unknown` and not `no_session`: a live session whose model never
  stated its capabilities is the same case.

### `WorkspaceStatus.model` / `.effort`

- WHAT: the model as it was named, and the level in force or the one the next
  session starts at.
- WHY: a caller confirms both without opening the workspace.
- The model is the recorded choice, never the vendor's resolution of it, so a
  caller that passed `opus` reads `opus` back.
- With no session the recorded pick outranks the level the last shim pushed,
  which is not the next one's. The pick clears that pushed level when it is
  made with no session live.
- A fork not made yet answers no model unless one was recorded for it: it will
  run on its source's conversation, never on the login's default.
- A shim that confirms another level than the pick it was put back at is logged
  at ERROR with both levels; the status then answers what the shim pushed.

## Implementation notes

- Reading a catalog row's effort support is one helper shared by the topbar and
  the create (`internal/effortlevel`), answering unknown, none, or the levels.
- The daemon's typed-refusal filler carried no enum fields; it now carries one
  and a list of them.
- Emacs sends no effort on a create, so its decoder names neither new create
  arm, as for the other arms only an agent's request can meet.
