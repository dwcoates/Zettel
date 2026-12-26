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

- **What.** The field stays declared, readable and written. A settled run is
  published and stored with it for as long as a build from before the change can
  read the state database, and with the mark after that ("Across the deploy that
  lands it").
- **Why not `reserved`.** The outgoing daemon of a handover keeps writing rows
  with inline output, and so does its successor beside it. A page refuses a
  frame that carries a field it cannot describe, and the daemon refuses such a
  stored row. Reserved, one busy workspace with a finished merge in its feed
  would lose its whole page for the length of the handover.
- **What retires it.** Once every database a build can meet has finished the
  move below, the field is reserved and what handles it goes: the page's inline
  spans, the row write's split, the merge's inline publication and the move.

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

- The output is stored BEFORE the row that marks it is published. The store
  answers the merge whether it stored it; when it did not, because an older build
  can still read the file, the run is published with its output inline. A page can
  therefore never ask for output that is not there yet, and a daemon that dies
  between the two leaves output nothing names, which the workspace's deletion
  removes.
- A run can settle more than once in one row: a gate that starts over without a
  failure takes its settled run live again. Live, the row marks no suite; its
  next settling replaces the stored output and then marks the row. The page asks
  once per settling and drops an answer that arrives for an earlier one.
- A store that fails is an ERROR in the log, and the run is published with its
  output inline and no mark, so nothing is lost.
- Output is deleted with its workspace and by nothing else. A conversation reset
  drops the feed's rows and leaves it, because a merge still running redraws its
  settled runs into the fresh feed, marked as before.
- A row can go from inline to marked under an open tab, its run unchanged. The
  page keeps the boxes it drew from the row and asks for nothing.

## Across the deploy that lands it

NO STORED ROW IS MARKED WHILE A BUILD FROM BEFORE THE CHANGE CAN READ THE FILE.
Such a build has no descriptor for the mark: it logs an ERROR for each marked row
and draws the tests tab without that run. A handover lasts as long as a busy
workspace holds the outgoing daemon, and three daemons can run at once, so the
layout step cannot say when that is over.

- **The layout step adds shapes and moves nothing.** Layout 271 makes the table
  of outputs, the table that records a finished move, and the statement below.
- **`layout.alone_through`** is the newest layout at which a daemon has been the
  only one on the file, NULL until one has. A build of an older layout refuses to
  open the file, and none was running when the statement was made, so none reads
  it after. It never goes down.
  - A successor states it once its older daemons have ended (`rollout`'s
    `lastDaemonsDuties`), apart from the contract steps.
  - An ordinary boot that finds no other daemon states it. One that boots beside
    an older daemon states it once every daemon it found has ended.
  - Both state it with the proof `internal/lastdaemon` makes from the life locks
    after the file is stamped: looked for before, one could open the file in
    between.
  - A file this build creates holds no older form and is created with it.
  - It never says more than the file's own stamp refuses. A file whose last steps
    are contracts that failed can still be opened by the builds between.
  - Nothing states it when another daemon still runs, or when whether one does
    could not be read. The older form then stands and a later daemon states it.
- **Every write of a run reads the statement in its own transaction**: the merge's
  store of the output, a row's write, and a row held while joining, which is
  decided when the promotion writes it. Before 269 the run is stored inline, as it
  was; from 269 on it is split.
- **The rows stored inline by then are moved in the background**, one at a time,
  by the daemon that made the statement, on a database connection of the pass's own
  (`passstore.go`), so no read of the daemon waits for it and a write waits
  for one row at most: the two take turns. Each row is
  read, then split and compressed, then replaced only if its stored bytes are
  still those that were read. No commit of the pass is flushed, except the log's
  header at the first one after the pass copied the log into the database: a power
  cut can undo the last few moves, and the next start makes them again. A row that
  does not decode is recorded at ERROR and left. Once every row has been moved the pass is recorded
  as finished (`stored_row_moves`) and no later start repeats it: every write
  since the statement is split, so no inline row can appear again.
- **A feed already loaded keeps its inline output** in memory until it loads
  again, and draws as before.
- **An open page of the previous build** never draws a marked run. It subscribes
  to nothing of a daemon of another build until the deploy reloads it, and it
  refuses a frame that carries a field it cannot describe.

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
- **Moving the rows in the layout step.** It runs at the join, while the older
  daemon still reads them, and each run that daemon loaded after it would be an
  ERROR and a missing run.
- **Landing the readers first and the marks in a later deploy.** An older daemon
  can outlive both deploys, so the failure would be rarer and not impossible.
