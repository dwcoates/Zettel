# Cheap roster pushes: protobuf design record

The editor reads the roster and host streams on its command loop, so every byte
it is sent and does not use is time it does not answer keys. This record holds
the two contract decisions that cut what it is sent. Both are the
implementer's, made on 2026-12-23 from eight days of the editor's log and a 280 s
sample of the live roster stream.

## Landed changes

### 1. `zettel.v1.WatchWorkspaceRosterRequest` names its reader

What: a `reader` oneof with one arm, `editor`
(`zettel.v1.WatchWorkspaceRosterReaderEditor`, empty). A request that sets none is
a sidebar's and is served as before.

An editor's stream leaves out what only a sidebar draws: a row's
`fold_cover`, `recency_gutter` and `fold_hides`, the roster's `cold_gates`, and the
backlog's `spaces` (its `backlog_rows` carry the same rows). A change to nothing else
reaches it as a change that carries no row and no tree and moves the revision
alone.

Why: in the sample, 52 of the 66 whole-tree changes differed only in a fold cover
or a recency gutter, neither of which the editor draws, and each cost it a whole
apply of 91 rows.

Why the empty change is still sent: every change names the revision it is based on,
and a reader that missed one asks for the whole roster again. Skipping the push
would need a second revision per reader. The empty one is about 100 bytes and runs
no hook.

Rejected: a field mask in the request. The reader would then state fields the
daemon has to interpret, and a new sidebar field would reach every editor until
its mask was changed. Naming the reader keeps the choice in the daemon.

### 2. The host stream sends `mention_targets` to the selected workspace alone

What: no shape changed. `zettel.v1.WatchHostWorkspaceResponse.mention_targets` is
still the first thing a new subscriber is sent. A later set is sent only while the
workspace is the selected one; the others are sent the set in force once they are
selected, after that selection's answer, and only when it differs from the last one
their stream was sent.

Why: the targets are read only when the user types an `@` in the composer of the
workspace they are on. They were sent on every open workspace's stream whenever any
workspace changed, about 30 KB each, so 46 tabs cost 46 decodes.

Consequence: the set held for a workspace that is not selected may be an old one.
Nobody can type in its composer until it is selected, which sends the new set.
