# One bubble for a merge queue lead's landing

SUPERSEDED (2026-12-27): a lead's landing draws the merge bubble of its record
(`docs/design/merge-bubble/README.md`), and `FeedLanding` is read from stored rows
alone.

The merge queue lead's feed drew one landing as several bubbles: one per gate
attempt (`frontend.v1.FeedFixGate`) and one for its deploy's hot reload
(`frontend.v1.FeedHotReload`). The owner ruled (2026-12-25) that one landing is
one bubble, with a tab per phase.

Designed autonomously (create-or-update-protobufs, autonomous mode).

## Assumptions

- ASSUMPTION (objective): a landing is a lead's finish from its first gate
  attempt to the hot reload of the deploy that carries it. A finish sent back
  to fix is the same landing; a finish made after a deploy is a new one.
- ASSUMPTION (systems): proto, daemon (merge, hotreload, the durable feed
  rows), webapp. Emacs lisp draws no feed row and is untouched.
- ASSUMPTION (non-additive): the two activity arms are retired, and stored rows
  carry them, so the daemon carries each stored row over.

## Iteration sequence

One frontend component, top-down: bubble → head → tab → the two phases it
already had messages for. No rpc: the shown tab is the reader's own view state.

## Landed changes

### `frontend.v1.FeedLanding` (`FeedTurnActivity.landing = 15`)

- WHAT: a head (label, badge word), the landing's state (the merge tabs' own
  live and settled leaves), and its tabs. A tab is an id and a oneof of the two
  phases, `testing` (`FeedFixGate`) and `reloading` (`FeedHotReload`), both
  embedded whole.
- WHY THE BADGE WORD IS ON THE WIRE: between two tabs the lead is fixing or
  landing, which no tab says, so a word picked by the client from the newest tab
  would be a derivation, and a wrong one.
- WHY THE TAB HAS NO LABEL FIELD: each phase already carries its label
  (`FeedFixGateHead.label`, `FeedHotReloadHead.label`), which nothing else draws
  now. A label beside it would be the same fact twice in one element.
- WHY `testing` AND `reloading` ARE ARMS, NOT A KIND ENUM: each has its own
  panel, and the arm holds exactly that panel's facts.

### `FeedTurnActivity.fix_gate` (13) and `hot_reload` (14) retired

- WHAT: both tags and names are reserved.
- WHY: a landing is the only place either is drawn, and two ways to draw one
  phase would let the bubbles drift apart again.
- Consequence: a stored row of either kind is carried into a landing of one tab,
  under its own row id, when it is read. The stored bytes are rewritten in the
  background once no older build can read the file (`src/daemon/AGENTS.md`,
  `layout.alone_through`), never by a layout step.

Obviated-declaration sweep: `FeedFixGate`, `FeedHotReload` and their families
all stay, as the tabs' panels. Nothing else was obviated.

## Consequences

- The bubble has two writers in the daemon, the gate and the hot reload, so one
  owner (`src/daemon/internal/leadlanding`) composes it: each writer hands over only
  its own tab.
- The bubble is live between gate attempts, so whatever ends a finish without a
  deploy must settle it. The daemon does so where a finish ends, and at boot for
  one an earlier daemon left live.
