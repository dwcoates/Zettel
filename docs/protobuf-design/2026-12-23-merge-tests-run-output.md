# A merge's test output is read when its tab is drawn

A merge's settled test run carried its whole painted output in the durable row
of its tab. On 2026-12-23 the 3,539 rows of `durable_feed_rows` held 321 MB, of
a state database whose live pages came to 400 MB. 181 rows over 100 kB held
313 MB of it, every one of them a run's tab, and nearly all of each was
`frontend.v1.FeedMergeTestSuite.output`. Every feed that loads holds its
workspace's rows in the daemon's memory and sends them to the page, though a
reader opens few of those tabs.

The run's row now says which suites have output, and the page asks for the
output when it draws the run's tab.

## Landed changes

### `frontend.v1.FeedMergeTestSuite` gains `output_stored`

- **What.** `optional FeedMergeTestSuiteOutputStored output_stored = 10`, an
  empty message. Set, the daemon holds output for the suite; unset, there is
  none and no output box is drawn.
- **Why a message and not a bool.** Presence is the fact, and a later prop of
  the box (its line count, say) has a place to land.

### `frontend.v1.FeedMergeTestSuite.output` is retired in place

- **What.** The field stays declared and readable. No settled run is published
  or stored with it any more.
- **Why not `reserved`.** The outgoing daemon of a handover keeps writing rows
  with inline output, after the successor's layout step has run and while the
  successor relays its feeds to a page of the new build. A page refuses a frame
  that carries a field it cannot describe, and the daemon refuses such a stored
  row. Reserved, one busy workspace with a finished merge in its feed would lose
  its whole page for the length of the handover.
- **What retires it.** Once no build that writes it can still be the outgoing
  daemon, and the workspaces open across that deploy are purged, the field is
  reserved and its three readers go: the page's inline spans, the row write's
  split, and the layout step's.

### `frontend.v1.FeedMergeTestsRunPaintedOutput`

- **What.** One run's output, whole: per suite, its name and its spans. It is
  both what the read answers and what the store holds, compressed.
- **Why one message for both.** The stored form is exactly the drawn form, as a
  durable row's is. A second model would need a mapping that changes nothing.

### `zettel.v1.ReadMergeTestsRunOutput`

- **What.** A unary read. The request is the workspace and the run's row, echoed
  as the `frontend.v1.FeedId` the page already holds. The answer is the run's
  whole output, or `no_stored_output` naming the row.
- **Why the row and not a ledger and a round.** The row id is unique in its
  workspace, the page holds it typed, and it already encodes the merge's ledger
  and the round. A second key would be a second spelling of one identity.
- **Why the whole run and not one suite.** The tab draws every suite's output,
  as it did, so one request fills it.
- **`no_stored_output` is an error.** The page asks only for a run whose row
  says it has output, and output is stored before any row says so, so this
  answer means a defect. The page shows it in the tab and on its warning strip,
  and never draws an empty box.

## Order and lifetime

- The output is stored BEFORE the row that marks it is published. A page can
  therefore never ask for output that is not there yet, and a daemon that dies
  between the two leaves output nothing names, which the workspace's deletion
  removes.
- A run can settle more than once in one row: a gate that starts over without a
  failure takes its settled run live again. Live, the row marks no suite; its
  next settling replaces the stored output and then marks the row. The page asks
  once per settling and drops an answer that arrives for an earlier one.
- A store that fails is an ERROR in the log, and the run is published without
  the mark.
- Output is deleted with its workspace and by nothing else. A conversation reset
  drops the feed's rows and leaves it, because a merge still running redraws its
  settled runs into the fresh feed, marked as before.

## Across the deploy that lands it

- **The outgoing daemon after the layout step.** The successor's step moves the
  stored output while the outgoing daemon still serves. A feed that daemon
  already loaded is untouched. A feed it loads for the first time after the step
  finds runs marked with a field it has no descriptor for: it logs one ERROR per
  such row and draws the tests tab without that run, until it hands the
  workspace over. An abandoned rollout leaves it so until the next one. Nothing
  stored is lost. Expect those records (`a durable row carries fields this build
  has no descriptor for`) from the outgoing build in that deploy's check.
- **Why it is accepted.** Layout 175 set the precedent. Leaving the rows inline
  and splitting them as the new build loads them would keep the whole cost this
  change removes until every workspace had been opened once.
- **Rows the outgoing daemon writes after the step** stay inline, in most cases
  for their workspace's life, because a settled run is seldom written again.
  They draw as before. They are only the merges that settled a run during the
  handover.

## The fix gate

`frontend.v1.FeedFixGate` shares `FeedMergeTestsRunOutput`, but its card has only
ever drawn the live tracker's view, which carries no output. It stores nothing
and asks for nothing, and looks as it did.

## Alternatives that lost

- **Reading the output back from the merge log.** The logs are pruned on their
  own clock, and an open workspace's old bubble must still show its output.
- **A page of output per suite, or a stream.** No reader pages it: the tab draws
  the run whole. The largest run is a few megabytes on a local socket.
- **Compressing the rows and keeping the shape.** It shrinks the file and leaves
  the daemon's memory and every feed page as they were.
