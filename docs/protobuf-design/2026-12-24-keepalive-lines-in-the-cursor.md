# A file's cursor says where its keep-alive lines are

A restarted sidecar must know which earlier records of a transcript a keep-alive produced, because later ones may descend from them. Today it reads everything before its position to find out, up to 1.7 GB for one day's transcripts, where the keep-alive lines are 29 MB of 1,207. If the cursor says where those lines begin, the sidecar reads them and nothing else.

Designed autonomously (no co-design was asked for). The behavior is `docs/optimization/SIDECAR.md`, "a restart reads only the keep-alive lines", agreed with `perf-store`.

## Assumptions

- Objective: a resumed reader learns the keep-alive lines before its position without reading the lines between them, and never from a set that lacks some of them.
- Systems: the sidecar, which states the set, and the store, which keeps and serves it. The shim writes no cursor. The daemon and the webapp do not see `store.v1`.
- The change is additive: no field or arm is changed or removed. A sidecar or a store that does not know the field goes on working as it did.

## Iteration sequence

1. The set on the cursor: one optional message on `store.v1.CursorState`.

## Landed changes

### store.v1.CursorState.keepalive, store.v1.CursorKeepalive and its two arms

- WHAT: an optional message whose arm is either the whole set of line offsets or the statement that the set last stated still holds.
- WHY TWO ARMS: an ordinary advance leaves the set as it was, and sending it whole each time would rewrite it on every batch. The two exclude each other, so they are a `oneof`.
- WHY ABSENT IS NOT EMPTY: absent on an advance is a writer that says nothing, and absent when served is a store that holds no complete set. Neither claims that the file has no keep-alives. An empty set does.
- WHY DISTANCES: keep-alive lines stand in small groups, so a distance from the line before takes one to three bytes where an offset would take four or five.
- WHAT THE STORE REFUSES: a statement with no arm, two lines at one offset, and a line at or past the cursor's own offset. All three are producer defects that would otherwise be found only at the next restart.
- WHY THE STORE KEEPS THE OFFSET THE SET IS COMPLETE TO, and why that offset is not on the wire: after a rollback, a sidecar that does not know the message moves the cursor without a word about the set, and a store that does not know it records an advance without it. The set would then lack the newest keep-alives and look whole. The store alone can see that, so it serves the set only while it is complete, and the reader has nothing to check.
- WHO MAY SAY "UNCHANGED": only a reader whose own last committed advance stated the set. A reader that has just resumed states the set whole, because the cursor it was handed may have been carried from an earlier spelling of the file's identity, under which the store keeps the set.

## Vetting

Nothing rests on an unverified assumption about an outside system, so there is no vetting register.
