# Page stall culprits

A page's `page_stall` latency said how long its main thread was held, never by
what: 335 stalls of three days, 151 seconds of a shown page answering nothing,
named no work. Each stall now carries the kind of work that held the thread,
as an editor stall does (`editor-stall-culprit.md`), so the metrics rank the
causes and the page's `page.stall` record names each one.

## Assumptions (autonomous design)

- Objective: name, per reported page stall, the kind of work that held the
  page's main thread longest, and the rpc when it was the daemon's.
- Systems: the webapp (measures and reports), the daemon (validates and
  records). No frontend component: nothing here is drawn.
- Non-additive changes: none. `REPORTED_LATENCY_KIND_PAGE_STALL` stays
  accepted.

## Landed changes

### `zettel.v1.ReportedPageStall` and `ReportLatenciesRequest.page_stalls`

- WHAT: a new repeated field of the request carries each stall with its
  workspace and a `PageStallCulprit`, a oneof of the kind of work: stream
  frames, unary answers, animation frames, timers, observers, the editor's
  calls, the page's boot, rendering, or unattributed. Stream and unary name
  the Zettel rpc method.
- WHY a separate message rather than a culprit field on `ReportedLatency`: the
  culprit means nothing for the other kinds, so a field beside the kind enum
  would fail the adjacent-exclusivity test.
- WHY not `ReportedEditorStall`: a page's stall belongs to a workspace, and a
  page and Emacs run different work. The two oneofs share only `timer` and
  `unattributed`, which mean the same in both and keep one label each.
- WHY the culprit is a KIND, with the pieces of one kind added together: a
  stall is often many short frames of one stream, none long alone. The metric
  counts each stall once, so it names the kind with the largest total.
- WHY frames, timers, observers, editor calls and the boot carry no name: the
  page's names for them are its own, so the daemon could check none of them
  against a closed set, and an unchecked label is an unbounded one. The page's
  `page.stall` record names its ten longest causes.
- WHY an rpc the daemon does not know is labeled `other` rather than refused,
  as a filter of the editor's is: a page outlives the daemon that served it,
  so it may name a method the serving daemon's schema lacks, and refusing the
  batch would lose every latency beside it.
- WHY `REPORTED_LATENCY_KIND_PAGE_STALL` is kept: a page loaded before this
  change keeps sending it to the daemon that replaced its own. Both are
  recorded as the same `page_stall` latency. It can be removed once no page
  runs the older code.
- Consequence accepted: a set-but-unassigned culprit (a newer page's arm) is
  recorded under source `unknown` rather than refused.
- Consequence accepted: `ReportLatenciesRecorded.recorded` and
  `ReportLatenciesPartlyRecorded` now count page stalls with the latencies,
  since both name a workspace that may have closed.
