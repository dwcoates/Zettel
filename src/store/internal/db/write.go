package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"google.golang.org/protobuf/proto"
	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/protohelpers/storewrite"
	"zettel/shim-store/internal/logging"
)

// BashRowWritten is one detached-run row this write produced, ready for the
// WatchBashRun fan-out. WriteSeq is the ordinal a watcher is pinned by; it
// never reaches the wire.
type BashRowWritten struct {
	RunID    string
	Row      *storev1.StoreAgentBash
	WriteSeq uint64
}

// LineWritten is one page line this write produced, ready for the fan-out to
// publish. WriteSeq is the store-internal ordinal a watcher is pinned by; it
// never reaches the wire.
type LineWritten struct {
	AgentID string
	Line    *storev1.StoreLineAt
	// Position is the line's row, first-insert order: which lines a book held
	// at an instant. Store-internal, as WriteSeq is; the wire's pointer to it
	// is opaque.
	Position int64
	WriteSeq uint64
	// Retired says this is not a line but the RETIREMENT of one (retire.go):
	// Line is the line as it was last served, at its own pointer, and a
	// watcher is sent it on the `retired` arm so it removes what it drew.
	Retired bool
	// Unstored says this is not a write: a streamed fragment, or an open
	// block's start with the text held in memory (openblocks.go). It carries
	// its row's pointer and WriteSeq.
	Unstored bool
	// key is the row's upsert_key. opens is the block a stored start leaves
	// open, and adds what an unstored fragment adds to one.
	key   string
	opens *openBlock
	adds  *fragmentAdded
	// endedBy is set on an unstored line whose block a later write of the same
	// hand-out ends: that write's WriteSeq. A reader whose page holds the write
	// is not sent the line (BookHandoff.Admits).
	endedBy uint64
}

// SkippedEntry is one batch entry the store left UNCHANGED because its
// upsert_key already names a row under a DIFFERENT book.
//
// RE-INGESTING ALREADY-STORED CONTENT IS IDEMPOTENT. A corrected converter
// re-reading the corpus writes the same cross-plane activity key under its
// now-right book, which disagrees with the legacy row an earlier ingest wrote;
// moving the row would teleport every pointer already handed out for it, so the
// stored row is kept and this entry is skipped. The skip is REPORTED rather
// than swallowed so the producer can fold it into its own catch-up summary, and
// it is a per-entry skip rather than a batch-fatal refusal, so the batch's
// genuinely-new entries still commit.
type SkippedEntry struct {
	UpsertKey string
	// FromBook is the book the stored row keeps, rendered for a human: "(none)"
	// for a never-served row, the agent id otherwise.
	FromBook string
	// ToBook is the book this skipped entry would have moved the row to.
	ToBook string
}

// UnplacedEntry is one batch entry the store did NOT STORE: a page line its
// producer wrote `owner_unknown` (store.v1 StorePageLineOwnerUnknown) where no
// stored row holds its upsert_key or the unit it is of, so it names no book the
// store could place it in. Nothing of it is committed and it is recorded at ERROR; the batch's other
// entries still commit.
type UnplacedEntry struct {
	UpsertKey string
	// Detail is the store's account, for a human and for logs.
	Detail string
}

// MisplacedFragment is one block whose fragment does not follow the text the
// store holds (store.v1 WriteBatchMisplacedFragment). Its producer states the
// block's whole text again.
type MisplacedFragment struct {
	ActivityID string
	// Detail is the store's account, for a human and for logs.
	Detail string
}

// WriteResult reports what one batch did. Absorbed is not a lesser success:
// a replayed batch whose write_ids all landed before is the SAME durable
// answer, and the producer retires it from its retry buffer either way.
type WriteResult struct {
	// Resent says the batch is one its writer numbered and the store had
	// already answered (writerbatch.go): it applied nothing, and Skipped and
	// Unplaced are the answer owed for it.
	Resent   bool
	Written  int
	Absorbed int
	// Skipped is the entries left unchanged as legacy book-conflicts (see
	// SkippedEntry). A skip commits nothing for that entry and keeps the stored
	// row, but the batch still commits every other entry.
	Skipped []SkippedEntry
	// Unplaced is the owner-unknown entries the store could not place (see
	// UnplacedEntry). Each committed nothing.
	Unplaced []UnplacedEntry
	// Misplaced is the blocks whose fragments the store could not place, each
	// once (see MisplacedFragment).
	Misplaced []MisplacedFragment
	// Delivered is how many fragments went to the watchers without being
	// stored. Each is in Lines too.
	Delivered int
	Lines     []LineWritten
	// BashRows is the bash rows this write produced, ready for the WatchBashRun
	// fan-out. A run's rows are published exactly as a book's lines are.
	BashRows []BashRowWritten
	// Locators is how many vendor task pairings this batch stated. A COUNT,
	// like Shapes: a re-stated pairing is absorbed and still counts.
	Locators int
	// Claims is how many shell run claims this batch stated. A COUNT, like
	// Locators: a re-stated claim is absorbed and still counts.
	Claims int
	// Shapes is how many residue shape observations this batch folded into the
	// catalog. A COUNT and not a list: the store's answer is the same whichever
	// row each landed on, and the producer already knows which hashes it sent.
	Shapes int
	// Restamped is the entries whose content was already stored exactly as
	// written, apart from the conversion version: the row took the new
	// version and write id and NOTHING ELSE (no write_seq bump, no watcher
	// told), so a re-derivation that still converts a record the same way
	// costs its readers nothing.
	Restamped int
	// Retired is how many rows this batch's retirements retired. Each is also
	// in Lines with Retired set, when it had a book to publish to.
	Retired int
	// blocks is where each block this batch touched stands, by upsert_key, so
	// its fragments are judged in order before anything is handed out.
	blocks map[string]*heldBlock
}

// bulkBounds bound ONE bulk transaction. A bulk batch whose entries exceed any
// of them is committed as several transactions, and the writer is yielded
// between them — so an interactive write that arrives while a bulk batch is
// being written waits for at most one of these, never for the whole batch.
//
// ALL THREE ARE NEEDED. Rows bound the index maintenance, bytes bound the WAL a
// transaction appends (one frame can be large), and time bounds what neither
// can predict: a loaded host, a cold page cache, a checkpoint. The time bound
// is checked AFTER each entry, so a transaction always applies at least one
// entry and a batch always makes progress.
//
// THE STORE'S SPLIT IS AUTHORITATIVE. A producer may bound its own batches too,
// and the sidecar does; nothing here depends on it, and nothing a producer sends
// can make a bulk transaction larger than this.
type bulkBounds struct {
	rows  int
	bytes int
	time  time.Duration
}

// The shipped bulk bounds. A healthy row costs ~3.5ms on the owner's largest
// measured database, so 64 rows is ~220ms of work on a quiet host and the
// 100ms time bound is what keeps a loaded one to a short hold.
const (
	DefaultBulkChunkRows  = 64
	DefaultBulkChunkBytes = 1 << 20
	DefaultBulkChunkTime  = 100 * time.Millisecond
)

func resolveBulkBounds(opts Options) bulkBounds {
	b := bulkBounds{rows: opts.BulkChunkRows, bytes: opts.BulkChunkBytes, time: opts.BulkChunkTime}
	if b.rows <= 0 {
		b.rows = DefaultBulkChunkRows
	}
	if b.bytes <= 0 {
		b.bytes = DefaultBulkChunkBytes
	}
	if b.time <= 0 {
		b.time = DefaultBulkChunkTime
	}
	return b
}

// WriteBatch commits one producer's batch — records and cursor advance — and
// returns what it wrote. The CLASS decides how it is committed, and the caller
// states it; the store never infers it from content.
//
// AN INTERACTIVE BATCH IS DURABLE OR NOTHING: one transaction. Every validation
// refusal happens BEFORE it opens and every storage failure rolls it back, so a
// caller that received a failure knows no row and no cursor moved. That
// certainty is what lets the shim hold the batch in a bounded in-memory buffer
// with no durable spill behind it.
//
// A BULK BATCH IS COMMITTED IN BOUNDED TRANSACTIONS (bulkBounds), yielding the
// writer between them so a queued interactive write goes next. The cursor
// advance and the shape observations ride the LAST transaction, so they still
// commit with the final entries they describe. A failure may therefore leave
// LEADING entries committed, never the cursor advance: the producer re-reads
// from its unadvanced cursor and the write ledger absorbs what already landed.
// On failure the result still carries what DID commit.
//
// EVERY COMMITTED TRANSACTION HANDS ITS OWN LINES OUT (openblocks.go), before it
// gives the write slot back, so a batch that fails later has already told the
// watchers of what it did commit. A batch of streamed fragments alone commits
// nothing, and takes the slot only while it reads a block's row back.
//
// A BATCH ITS WRITER NUMBERED TAKES WriteNumberedBatch INSTEAD. This one is for
// a batch nobody numbered, whose every applied write is recorded in the ledger
// as it lands, because its write ids are all the store will know a resend by.
func (d *DB) WriteBatch(ctx context.Context, producer string, class WriteClass, batch *storev1.EntryBatch, shapes []*storev1.ShapeObservation) (WriteResult, error) {
	return d.writeBatch(ctx, producer, class, nil, batch, shapes)
}

// writeBatch is WriteBatch and WriteNumberedBatch: NAMED is the batch's name
// when its writer numbered it, and nil when nobody did.
func (d *DB) writeBatch(ctx context.Context, producer string, class WriteClass, named *storev1.WriterBatch, batch *storev1.EntryBatch, shapes []*storev1.ShapeObservation) (WriteResult, error) {
	var result WriteResult
	base := logging.Fields{Operation: "store.db.write-batch", Table: "entry", Producer: producer, WriteClass: class.String()}

	routes, blamed, err := validateBatch(base, producer, class, batch, shapes)
	if err != nil {
		if named != nil {
			// THE NUMBER ANSWERS FIRST (CommittedBatchAnswer says why).
			answer, committed, lookupErr := d.CommittedBatchAnswer(ctx, named, err)
			if lookupErr != nil {
				return result, lookupErr
			}
			if committed {
				return answer, nil
			}
		}
		return result, d.refuse(blamed, err)
	}
	if onlyFragments(routes, batch, shapes) {
		return d.deliverFragments(ctx, base, class, named, routes)
	}
	cursor := batch.GetCursorAdvance()

	remaining := routes
	for transaction := 1; ; transaction++ {
		// THE PAIRINGS RIDE THE FIRST TRANSACTION, the one carrying the agent's
		// first rows, so a lookup can answer from the moment any of them is
		// durable. A later transaction's failure leaves them committed, and the
		// re-read re-states them into the absorbing insert.
		var first pairings
		if transaction == 1 {
			first = pairings{locators: batch.GetAgentLocators(), claims: batch.GetShellRunClaims()}
		}
		part, consumed, err := d.writeTransaction(ctx, base, class, named, transaction, remaining, cursor, shapes, first, batch.GetRetirements())
		if err != nil {
			if transaction > 1 {
				// THE LEADING TRANSACTIONS STAY COMMITTED, and the record says so,
				// because a reader of the refusal alone would conclude nothing
				// moved. The cursor did not advance, so the re-read replays them
				// into the ledger's absorption.
				d.log.LogVerbose(base, "bulk batch failed after {committed} committed transaction(s) written={written} absorbed={absorbed}; the cursor advance did not commit and the leading entries will be absorbed on the re-read",
					logging.Values{"committed": transaction - 1, "written": result.Written, "absorbed": result.Absorbed})
			}
			return result, err
		}
		result.merge(part)
		remaining = remaining[consumed:]
		if len(remaining) == 0 {
			return result, nil
		}
	}
}

// validateBatch is every check a batch must pass before a transaction opens,
// and the routes its entries resolve to. A refusal comes back with the fields
// its record names it by: BASE, and the offending entry where there is one.
func validateBatch(base logging.Fields, producer string, class WriteClass, batch *storev1.EntryBatch, shapes []*storev1.ShapeObservation) ([]routed, logging.Fields, error) {
	if producer == "" {
		return nil, base, invalidFieldf("producer", "producer is empty — every write is attributed")
	}
	if !class.valid() {
		return nil, base, invalidSitef(SiteWriteClassUnset, "write_class",
			"write_class is unset — every write states whether it is interactive or bulk, and the store never guesses")
	}
	if batch == nil {
		return nil, base, invalidFieldf("batch", "batch is unset")
	}
	entries := batch.GetEntries()
	cursor := batch.GetCursorAdvance()
	locators := batch.GetAgentLocators()
	claims := batch.GetShellRunClaims()
	if len(entries) == 0 && cursor == nil && len(shapes) == 0 && len(locators) == 0 && len(claims) == 0 {
		return nil, base, invalidFieldf("batch", "batch carries neither entries nor a cursor advance nor a shape observation nor an agent locator nor a shell run claim")
	}

	// Validation first and whole, so a refusal names the offending entry
	// without a transaction ever having been opened.
	routes := make([]routed, 0, len(entries))
	for i, entry := range entries {
		r, err := classify(entry, i)
		if err != nil {
			fields := base
			fields.WriteID = entry.GetWriteId()
			fields.UpsertKey = entry.GetUpsertKey()
			return nil, fields, err
		}
		routes = append(routes, r)
	}
	if cursor != nil {
		if err := validateCursorState(cursor); err != nil {
			return nil, base, err
		}
	}
	if err := validateRetirements(batch.GetRetirements(), cursor); err != nil {
		return nil, base, err
	}
	// THE SHAPE CATALOG IS VALIDATED WITH EVERYTHING ELSE, before any
	// transaction opens, so a malformed observation refuses the batch whole
	// rather than half-committing the records beside it.
	for i, shape := range shapes {
		if err := validateShapeObservation(shape, i); err != nil {
			return nil, base, err
		}
	}
	for i, locator := range locators {
		if err := validateAgentLocator(locator, i); err != nil {
			return nil, base, err
		}
	}
	for i, claim := range claims {
		if err := validateShellRunClaim(claim, i); err != nil {
			return nil, base, err
		}
	}
	return routes, base, nil
}

// merge folds one committed transaction's outcome into the batch's.
func (r *WriteResult) merge(part WriteResult) {
	r.Resent = r.Resent || part.Resent
	r.Written += part.Written
	r.Absorbed += part.Absorbed
	r.Skipped = append(r.Skipped, part.Skipped...)
	r.Unplaced = append(r.Unplaced, part.Unplaced...)
	r.Misplaced = append(r.Misplaced, part.Misplaced...)
	r.Delivered += part.Delivered
	r.Lines = append(r.Lines, part.Lines...)
	r.BashRows = append(r.BashRows, part.BashRows...)
	r.Shapes += part.Shapes
	r.Restamped += part.Restamped
	r.Retired += part.Retired
	r.Locators += part.Locators
	r.Claims += part.Claims
}

// pairings are the batch's joins of a vendor id with the identity every plane
// books under: the subagent locators and the shell run claims. They ride a
// batch's first transaction.
type pairings struct {
	locators []*storev1.AgentLocator
	claims   []*storev1.ShellRunClaim
}

// writeTransaction commits ONE transaction of a batch: every remaining entry
// for an interactive write, or a bounded prefix of them for a bulk one. It
// reports how many entries it consumed, and applies the shapes and the cursor
// advance only when it consumed the last of them. Its outcome is returned only
// once it has COMMITTED; a rolled-back transaction contributes nothing.
//
// A NUMBERED BATCH (NAMED) IS CHECKED AGAINST ITS WRITER HERE, WITH THE WRITE
// SLOT HELD, so two attempts of one batch cannot both read that it is new. One
// already committed is answered and nothing of it is applied.
func (d *DB) writeTransaction(ctx context.Context, base logging.Fields, class WriteClass, named *storev1.WriterBatch, transaction int, routes []routed,
	cursor *storev1.CursorState, shapes []*storev1.ShapeObservation, joins pairings, retirements []*storev1.StoreRetirement) (WriteResult, int, error) {
	var result WriteResult
	consumed := 0

	// THE CLOCK STARTS BEFORE THE TRANSACTION, AND THE WAIT IS MEASURED APART
	// FROM THE WORK. A batch queues on the process-wide write slot behind
	// whatever else this store is writing, and timing only the total made that
	// queue look like a slow statement: the owner's store reported a 3822ms
	// `write_batch` for SIX rows whose statements are all single indexed seeks.
	// `lock_wait_ms` is the queue — the half that says to look at what ELSE is
	// writing — and `exec_ms` is the rest, the half that says to look at this
	// transaction or at the host it ran on.
	started := d.mono()
	var lockWait time.Duration
	defer func() {
		fields := base
		fields.LockWait = lockWait
		d.traceStatement(ctx, StatementWriteBatch, "entry", fields, int64(consumed))
		d.observeWriteTransaction(StatementWriteBatch, "entry", fields, started, int64(consumed), transaction)
	}()

	d.log.LogVerbose(logging.Fields{
		Operation: "store.db.write-batch", Table: "entry", Producer: base.Producer, WriteClass: class.String(), Transaction: "BEGIN IMMEDIATE",
	}, "starting transaction {transaction} entries_remaining={entries_remaining} shapes={shapes} cursor_advance={cursor_advance}",
		logging.Values{"transaction": transaction, "entries_remaining": len(routes), "shapes": len(shapes), "cursor_advance": cursor != nil})

	tx, release, err := d.beginWrite(ctx, class)
	lockWait = d.mono().Sub(started)
	if err != nil {
		// A CALLER THAT HUNG UP WHILE QUEUED GETS ITS OWN CANCELLATION BACK.
		// The database was never touched and nothing about it failed, so
		// dressing the wait's end as a storage failure would tell the producer
		// to retry a batch its own caller has already abandoned — and would
		// write an error record for a healthy store.
		if IsContextError(err) {
			return WriteResult{}, 0, d.refuse(base, err)
		}
		return WriteResult{}, 0, d.refuse(base, storagef(err, "begin write transaction"))
	}
	// LIFO: the rollback runs first, then the slot is released. Releasing
	// before the transaction ended would let the next writer begin against a
	// lock this one still holds, which is the contention the gate removes.
	defer release()
	defer d.endTx(tx, base)
	began := d.mono()
	// A WRITE THAT HOLDS THE SLOT RUNS TO ITS END, whether or not its caller
	// still waits. The shim gives one write a time limit and sends the batch
	// again, so a write dropped with its caller would be started over each time,
	// and one the disk needs longer for than the limit would never land. Run to
	// its end, it is committed by the time the resend gets the slot, and the
	// resend is answered by its number. A bulk batch stops between its
	// transactions, where the next one asks for the slot on its caller's context.
	ctx = context.WithoutCancel(ctx)

	if named != nil {
		answer, committed, err := d.answeredBefore(ctx, tx, base, named)
		if err != nil {
			return WriteResult{}, 0, d.refuse(base, err)
		}
		if committed {
			return answer, len(routes), nil
		}
	}

	nextSeq, err := d.currentWriteSeq(ctx, tx)
	if err != nil {
		return WriteResult{}, 0, d.refuse(base, err)
	}
	now := d.now()

	var landed landedProgress
	if named != nil {
		landed = landedProgress{}
	}
	frameBytes := 0
	for i, r := range routes {
		if class == WriteBulk && i > 0 && d.bulkFull(i, frameBytes, began) {
			break
		}
		consumed = i + 1
		frameBytes += len(r.frame)
		if err := d.applyEntry(ctx, tx, base, r, landed, cursor, &nextSeq, now, &result); err != nil {
			return WriteResult{}, 0, err
		}
		if class == WriteBulk && d.bulkEntryApplied != nil {
			d.bulkEntryApplied()
		}
	}
	final := consumed == len(routes)

	if err := d.applyAgentLocators(ctx, tx, joins.locators, now); err != nil {
		return WriteResult{}, 0, d.refuse(base, err)
	}
	result.Locators = len(joins.locators)
	if err := d.applyShellRunClaims(ctx, tx, joins.claims, now); err != nil {
		return WriteResult{}, 0, d.refuse(base, err)
	}
	result.Claims = len(joins.claims)

	if final {
		// THE RETIREMENTS RIDE THE CURSOR ADVANCE'S TRANSACTION, AFTER EVERY
		// ENTRY. A record's retirement and the rows it now converts to are one
		// re-derivation, and the cursor advance past that record is what says it
		// happened: split them and a re-read cut short could retire a row whose
		// replacement never committed, or commit the position past a record
		// whose stale row still stands and will never be re-read.
		if err := d.applyRetirements(ctx, tx, base, retirements, &nextSeq, now, &result); err != nil {
			return WriteResult{}, 0, err
		}
		// THE CATALOG COMMITS WITH THE CURSOR ADVANCE THAT CONSUMED THE LINES IT
		// DESCRIBES. Split them and an advance that survived a lost catalog
		// write takes the shape with it: the bytes are past the cursor, nothing
		// re-reads them, and the shape is gone for good. Both ride the LAST
		// transaction of a split bulk batch for the same reason.
		if err := d.applyShapes(ctx, tx, shapes); err != nil {
			return WriteResult{}, 0, d.refuse(base, err)
		}
		result.Shapes = len(shapes)
		if cursor != nil {
			if err := d.upsertCursor(ctx, tx, cursor, now); err != nil {
				return WriteResult{}, 0, d.refuse(base, err)
			}
		}
	}

	if named != nil {
		if err := d.recordBatchWriter(ctx, tx, named, result, now); err != nil {
			return WriteResult{}, 0, d.refuse(base, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return WriteResult{}, 0, d.refuse(base, storagef(err, "commit write transaction"))
	}
	d.metrics.countRows(result)
	if d.transactionCommitted != nil {
		d.transactionCommitted(class)
	}
	// STILL HOLDING THE SLOT, so transactions are handed out in the order they
	// committed.
	d.handOut(ctx, base.Producer, named, &result, true)
	d.reportMisplaced(base, result.Misplaced)
	d.log.LogVerbose(logging.Fields{
		Operation: "store.db.write-batch", Table: "entry", Producer: base.Producer, WriteClass: class.String(), Transaction: "BEGIN IMMEDIATE",
	}, "transaction {transaction} committed written={written} delivered={delivered} absorbed={absorbed} restamped={restamped} retired={retired} skipped={skipped} lines={lines} shapes={shapes} locators={locators} claims={claims} cursor_advance={cursor_advance} final={final}",
		logging.Values{"transaction": transaction, "written": result.Written, "delivered": result.Delivered, "absorbed": result.Absorbed, "restamped": result.Restamped, "retired": result.Retired, "skipped": len(result.Skipped), "lines": len(result.Lines), "shapes": result.Shapes, "locators": result.Locators, "claims": result.Claims, "cursor_advance": final && cursor != nil, "final": final})
	return result, consumed, nil
}

// bulkFull reports whether a bulk transaction that has applied `applied`
// entries carrying `frameBytes` bytes, and began executing at `began`, must
// commit before taking another.
func (d *DB) bulkFull(applied, frameBytes int, began time.Time) bool {
	return applied >= d.bulk.rows || frameBytes >= d.bulk.bytes || d.mono().Sub(began) >= d.bulk.time
}

// applyEntry applies one validated entry inside an open write transaction:
// absorb it, skip it, or upsert it.
//
// WHAT IT PUTS IN THE LEDGER is what the entry row will not be able to answer:
//
//   - the write it DISPLACES from the row (rememberDisplaced, displaced.go),
//     and progress of its own batch it overtakes (rememberOvertaken);
//   - its own id, when the batch is not NUMBERED, because that id is all the
//     store will know a resend by;
//   - its own id, on the FILE plane whatever the batch, because only the batch
//     that lands it says which file and offset it came from, and the sweep
//     (prune.go) reads that from the ledger row;
//   - its own id, when it lands after its unit's conclusion and the conclusion
//     is written again over it: the row then names the conclusion's write, so
//     nothing else would remember that this one was applied.
//
// LANDED is the numbered batch's progress so far, and nil when nobody numbered
// the batch.
func (d *DB) applyEntry(ctx context.Context, tx *sql.Tx, base logging.Fields, r routed, landed landedProgress, cursor *storev1.CursorState,
	nextSeq *uint64, now int64, result *WriteResult) error {
	fields := base
	fields.WriteID = r.writeID
	fields.UpsertKey = r.upsertKey
	if r.book.Valid {
		fields.BookAgentID = r.book.String
	}

	// A FRAGMENT THAT SAYS WHERE IT BEGINS IS NEVER A ROW, so nothing below
	// applies to it.
	if r.fragment != nil {
		return d.applyFragment(ctx, tx, fields, r, result)
	}

	absorbed, err := d.absorbedBefore(ctx, tx, r.writeID)
	if err != nil {
		return d.refuse(fields, err)
	}
	if absorbed {
		result.Absorbed++
		d.log.LogVerbose(fields, "write absorbed: this write_id already landed entries_index={entries_index}", logging.Values{"entries_index": r.index})
		return nil
	}

	if r.ownerUnknown {
		placed, unplaced, err := d.placeUnownedLine(ctx, tx, r)
		if err != nil {
			return d.refuse(fields, err)
		}
		if unplaced != nil {
			result.Unplaced = append(result.Unplaced, *unplaced)
			failed := fields
			failed.Level = "error"
			failed.ErrorCause = unplaced.Detail
			d.log.Log(failed, "entry not stored: it is owner_unknown and no stored row holds its upsert_key, so it names no book entries_index={entries_index}", logging.Values{"entries_index": r.index})
			return nil
		}
		r = placed
		fields.BookAgentID = r.book.String
		d.log.LogVerbose(fields, "owner_unknown entry placed in the book that holds its upsert_key or its unit entries_index={entries_index}", logging.Values{"entries_index": r.index})
	}

	verdict, err := d.applyIdentityPolicy(ctx, tx, fields, &r)
	if err != nil {
		return d.refuse(fields, err)
	}
	retiredFrom, prior := verdict.retiredFrom, verdict.prior
	if skip := verdict.skip; skip != nil {
		// A LEGACY BOOK-CONFLICT IS A SKIP, NOT A BATCH-FATAL REFUSAL. The
		// stored row is kept, this entry lands nothing (no upsert, no ledger
		// row, so a later replay skips it again — idempotent), and the batch's
		// other entries still commit.
		//
		// THE STORE LOGS THE PER-ENTRY SKIP AT DEBUG. A skip is a benign
		// idempotency outcome the store cannot contextualize; it still RETURNS
		// the skipped entry in result.Skipped so the sidecar — which knows the
		// ingest context — summarizes and decides. Left at warn, re-ingesting
		// the corpus emitted one warn per already-stored entry and flooded a
		// cold re-scan's strict harvest. The skip is still reported to the
		// caller; only the store's own severity drops.
		result.Skipped = append(result.Skipped, *skip)
		d.log.LogVerbose(fields, "entry skipped: upsert_key already names a row under book \"{from_book}\"; the stored row is kept and this entry (book \"{to_book}\") is not applied — re-ingesting already-stored content is idempotent entries_index={entries_index}",
			logging.Values{"from_book": skip.FromBook, "to_book": skip.ToBook, "entries_index": r.index})
		return nil
	}

	held, err := d.fileTerminalHeld(ctx, tx, r)
	if err != nil {
		return d.refuse(fields, err)
	}
	if held {
		// THE TRANSCRIPT'S TERMINAL OUTRANKS THE STREAM'S (owner ruling
		// 2026-09-27). The file plane's terminal carries the spool's exit code
		// and output; the stream plane's says only that the run ended. The
		// stored row is kept, this entry lands nothing (no upsert, no ledger
		// row, no watcher row), and the writer is answered success: this is an
		// expected precedence decision, not a fault. A LOST terminal says
		// neither, so only another LOST is held by one.
		result.Absorbed++
		info := fields
		info.Level = "info"
		d.log.Log(info, "stream-plane bash terminal not applied: the row already holds the file plane's terminal, which outranks it entries_index={entries_index}", logging.Values{"entries_index": r.index})
		return nil
	}

	ending, err := lostOverEnding(r, prior)
	if err != nil {
		return d.refuse(fields, err)
	}
	if ending != nil {
		if err := d.closeOnHeldEnding(ctx, tx, ending, now); err != nil {
			return d.refuse(fields, err)
		}
		result.Absorbed++
		info := fields
		info.Level = "info"
		d.log.Log(info, "stream-plane LOST terminal not applied: the row already says how the run ended entries_index={entries_index}", logging.Values{"entries_index": r.index})
		return nil
	}

	if err := d.refuseLostOverSettled(ctx, tx, r); err != nil {
		return d.refuse(fields, err)
	}

	// A CALL TO A TOOL THE SESSION DOES NOT OFFER STAYS ONE (notoffered.go),
	// whichever plane wrote the unit last.
	if err := d.carryNotOffered(fields, &r, prior); err != nil {
		return d.refuse(fields, err)
	}

	// AN ENDING THAT SAW NO OUTPUT KEEPS THE LOST TERMINAL'S (lostoutput.go).
	if err := d.carryLostOutput(fields, &r, prior); err != nil {
		return d.refuse(fields, err)
	}

	if said, err := d.settleStart(fields, &r, prior); err != nil {
		return d.refuse(fields, err)
	} else if said {
		result.Absorbed++
		d.log.LogVerbose(fields, "a start carrying its block's text reached a closed row; it does nothing entries_index={entries_index}", logging.Values{"entries_index": r.index})
		return nil
	}

	reassert, err := d.concludedAfter(fields, r, prior)
	if err != nil {
		return d.refuse(fields, err)
	}

	if prior != nil && retiredFrom == "" {
		unchanged, err := sameContentBarVersion(r, prior)
		if err != nil {
			return d.refuse(fields, err)
		}
		if unchanged {
			return d.restamp(ctx, tx, fields, r, cursor, prior, now, result)
		}
	}

	if r.workflowNotImplemented {
		// DURABLE, NEVER DROPPED, and loud: the row lands whole so nothing is
		// lost, and the warning says why nothing serves it yet.
		warn := fields
		warn.Level = "warn"
		d.log.Log(warn, "workflow ingestion not implemented this wave — the entry is stored as never-served residue and the workflow table is untouched entries_index={entries_index}", logging.Values{"entries_index": r.index})
	}

	// A CONCLUSION ABOUT TO BE WRITTEN AGAIN IS NOT DISPLACED: the row ends
	// naming it, so the row itself goes on answering for it.
	if reassert == nil {
		if err := d.rememberDisplaced(ctx, tx, r.upsertKey, verdict.stored); err != nil {
			return d.refuse(fields, err)
		}
		if err := d.rememberOvertaken(ctx, tx, landed, r, now); err != nil {
			return d.refuse(fields, err)
		}
	}
	if err := d.landRow(ctx, tx, fields, r, nextSeq, now, result, retiredFrom, true); err != nil {
		return err
	}
	if landed == nil || r.plane == planeFile || reassert != nil {
		if err := d.recordApplied(ctx, tx, r, cursor, *nextSeq, now); err != nil {
			return d.refuse(fields, err)
		}
	} else {
		landed.note(r, *nextSeq)
	}
	// THE CONCLUSION IS SAID AGAIN AFTER THE LATE WRITE (settledguard.go), so
	// every reader sees the unit's lifecycle in order and the row ends on it.
	if reassert != nil {
		return d.landRow(ctx, tx, fields, *reassert, nextSeq, now, result, "", false)
	}
	return nil
}

// landRow upserts R under the next write ordinal, places it in its book and
// its turn indexes, and adds it to RESULT for the watchers. APPLIED is a
// producer's write: its lifecycle is recorded, and RETIREDFROM names the
// retired kind it supersedes; a reassertion the store makes itself
// (concludedAfter) records none, since the write it repeats already did.
func (d *DB) landRow(ctx context.Context, tx *sql.Tx, fields logging.Fields, r routed,
	nextSeq *uint64, now int64, result *WriteResult, retiredFrom string, applied bool) error {
	*nextSeq++
	seq := *nextSeq
	position, firstInsertedAtMs, err := d.upsertEntry(ctx, tx, r, seq, now)
	if err != nil {
		return d.refuse(fields, err)
	}
	// EVERY BOOKED ROW IS PLACED IN THE SAME TRANSACTION AS ITS WRITE, so the
	// order index never has a hole a page would have to skip or guess across.
	var place servedPlace
	if r.book.Valid {
		place = placeOf(r.entry, firstInsertedAtMs)
		if err := d.placeRow(ctx, tx, position, r.book.String, place); err != nil {
			return d.refuse(fields, err)
		}
		// THE TURN-PROMPT INDEX IS KEPT IN THE SAME TRANSACTION, so a page's
		// turn heads (turnhead.go) never miss a prompt that is stored.
		if err := d.writeTurnPrompt(ctx, tx, position, r.book.String, r); err != nil {
			return d.refuse(fields, err)
		}
		// THE TURN-LINE INDEX TOO, from the place just written, so a head's
		// `between` never misses a step that is stored.
		if err := d.writeTurnLine(ctx, tx, position, r.book.String, r, place); err != nil {
			return d.refuse(fields, err)
		}
		// THE DELIVERY INDEX TOO, so GetPeerRecipient never misses a delivered
		// message that is stored.
		if err := d.writePeerDelivery(ctx, tx, position, r.book.String, r); err != nil {
			return d.refuse(fields, err)
		}
		// THE ASK INDEX TOO, so GetLiveWork never misses an ask left open.
		if err := d.writeAskLine(ctx, tx, position, r.book.String, r); err != nil {
			return d.refuse(fields, err)
		}
	}
	if applied {
		if err := d.applyLifecycle(ctx, tx, r, now); err != nil {
			return d.refuse(fields, err)
		}
	}
	if retiredFrom != "" {
		// ONCE PER KEY by construction: the row now holds a real kind, so no
		// later write to it takes this branch again (until it is retired anew).
		info := fields
		info.Level = "info"
		what := "a retired keep-alive row"
		if retiredFrom == kindRetired {
			what = "a page line the file plane's re-derivation retired"
		}
		d.log.Log(info, "{what} was superseded by a real record old_kind={old_kind} new_kind={new_kind} entries_index={entries_index}",
			logging.Values{"what": what, "old_kind": retiredFrom, "new_kind": r.kind, "entries_index": r.index})
	}
	if applied {
		result.Written++
	}
	switch r.kind {
	case kindPageLine, kindHookDropped:
		// A HOOK LINE IS PUBLISHED LIKE ANY LINE, and that is the only time it
		// is ever served: the row keeps none of it (kindHookDropped).
		written := LineWritten{
			AgentID:  r.book.String,
			Line:     lineAt(position, r.pageLine, r.entry.GetTurn(), place),
			Position: position,
			WriteSeq: seq,
			key:      r.upsertKey,
		}
		if frame, isBlock := lineBlockFrame(r.pageLine); isBlock {
			open := d.blockOfRow(r.upsertKey, r.book.String, position, seq, r.entry.GetTurn(), place, r.pageLine)
			d.noteBlockRow(result, r.upsertKey, r.book, open)
			if frame.says == saysStart {
				written.opens = open
			}
		}
		result.Lines = append(result.Lines, written)
	case kindBash:
		result.BashRows = append(result.BashRows, BashRowWritten{
			RunID:    r.runID.String,
			Row:      r.bashRow,
			WriteSeq: seq,
		})
	}
	verbose := fields
	verbose.Position = encodePointer(position).GetValue()
	verbose.WriteSeq = seq
	d.log.LogVerbose(verbose, "entry written kind={kind} entries_index={entries_index}", logging.Values{"kind": r.kind, "entries_index": r.index})
	return nil
}

// refuse records one refusal and hands the error back for the server to shape
// into a typed failure arm.
//
// WHO OWNS THE RECORD DEPENDS ON WHOSE FAULT IT IS, and that is the whole rule.
//
//   - A REFUSED REQUEST (ErrInvalid, ErrStalePointer) belongs to the CALL, and
//     only the server knows the call: its rpc, its request id, its producer.
//     This layer's record would name a statement and a table and tie the
//     refusal to nothing, so it is a VERBOSE trace here and the server writes
//     the single normal-level record. Emitting both put two normal-level
//     records on one refusal and made "every error is logged exactly once" false
//     wherever anyone counted.
//   - A STALE POINTER IS NOT AN ERROR AT ALL. It is an ordinary race — the
//     caller walked a book that moved — and its recovery is a repaint. Logging
//     it at `error` meant a healthy store wrote error records during normal
//     operation, which is exactly how an error log stops being read.
//   - A CANCELED CALL IS NOBODY'S FAULT. The caller's context ended before the
//     statement did, so the database never failed and no operator action
//     exists; it is recorded at `info` and the error is still returned.
//   - A STORAGE FAILURE is this layer's own, with statement and table context
//     nothing above can supply, so it stays a normal-level `error` record here
//     and the server answers with a verbose trace instead of a second one.
func (d *DB) refuse(fields logging.Fields, err error) error {
	fields.ErrorCause = err.Error()
	if fields.Operation == "" {
		fields.Operation = "store.db"
	}
	if errors.Is(err, ErrInvalid) || errors.Is(err, ErrStalePointer) || errors.Is(err, ErrStaleWriteMark) || errors.Is(err, ErrUnknownAgent) {
		fields.Level = "debug"
		if site := RefusalSite(err); site != "" {
			fields.RefusalSite = site
		}
		d.log.LogVerbose(fields, "refused as a caller's error: {cause}", logging.Values{"cause": err.Error()})
		return err
	}
	// A CALLER THAT HUNG UP IS NOT A STORAGE FAILURE. Every statement here runs
	// under the request's own context, so a client that closed its connection,
	// a watch whose consumer went away, or an rpc whose deadline passed
	// cancels the statement mid-flight and the driver hands back
	// context.Canceled. Nothing about the database went wrong, and nothing an
	// operator can do would have prevented it: the store's own live store
	// logged `store.db.live-work` at ERROR for a GetLiveWork the caller
	// abandoned, which is a healthy store writing an error record during
	// ordinary operation — exactly how an error log stops being read, and the
	// same reasoning that already put a stale pointer below `error`.
	//
	// IT IS STILL RECORDED, at normal verbosity, and the error is still
	// RETURNED unchanged for the server to shape into its failure arm. An
	// abandoned call that left no record at all would be indistinguishable
	// from one that never arrived.
	if IsContextError(err) {
		fields.Level = "info"
		d.log.Log(fields, "abandoned: the caller's context ended before the statement finished: {cause}", logging.Values{"cause": err.Error()})
		return err
	}
	fields.Level = "error"
	d.log.Log(fields, "refused: {cause}", logging.Values{"cause": err.Error()})
	return err
}

// currentWriteSeq reads the global write ordinal inside the transaction, so
// every write of this batch is ordered after every write that committed before
// it and before every write that commits after.
func (d *DB) currentWriteSeq(ctx context.Context, tx *sql.Tx) (uint64, error) {
	var seq uint64
	if err := tx.QueryRowContext(ctx, newestWriteSQL).Scan(&seq); err != nil {
		return 0, storagef(err, "reading the current write ordinal")
	}
	return seq, nil
}

// absorbedSQL binds the write id twice. Each half is one seek of a unique
// index. At package scope so the suite EXPLAINs the production text.
const absorbedSQL = `SELECT 1 FROM write_ledger WHERE write_id = ?
	  UNION ALL
	  SELECT 1 FROM entry WHERE write_id = ? AND plane = 1
	  LIMIT 1`

// absorbedBefore reports whether this exact write already landed, by asking
// the WRITE LEDGER and the `entry` row together.
//
// NEITHER ALONE ANSWERS IT. `entry.write_id` holds only the LATEST write
// applied to a row, so on its own it read a replay of a SUPERSEDED write (w1
// after w2 settled the same upsert_key) as never-seen, re-applied it over the
// newer content, and bumped write_seq, re-delivering the regressed line to
// every live watcher. And a numbered batch's stream-plane write has no ledger
// row while the entry names it; it gets one when another write displaces it
// (displaced.go).
//
// THE ENTRY IS ASKED FOR STREAM-PLANE WRITES ONLY. A file-plane write is in the
// ledger from the moment it lands until the sweep removes it (prune.go), and
// past that a sidecar re-reading it is a restamp, not an absorption.
func (d *DB) absorbedBefore(ctx context.Context, tx *sql.Tx, writeID string) (bool, error) {
	var one int
	switch err := tx.QueryRowContext(ctx, absorbedSQL, writeID, writeID).Scan(&one); {
	case err == nil:
		return true, nil
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	default:
		return false, storagef(err, "probing write_id %q", writeID)
	}
}

// recordApplied writes the ledger row for one applied write, IN THE SAME
// TRANSACTION as the row it applied. Split them and a crash between the two
// would either lose the absorption fact (a replay regresses the row) or claim
// one that never happened (a write is silently dropped). applyEntry says which
// writes are recorded as they land.
//
// THE ROW IS STAMPED WITH THE BATCH'S SOURCE POSITION WHERE THERE IS ONE, and
// that stamp is the whole basis of the ledger's retention (see prune.go). It is
// the batch's `cursor_advance` — the file these rows were read from and the
// offset the producer's NEXT read starts at, which is strictly above every
// offset the batch's own rows came from, so subtracting from it can only ever
// keep a row too long. A FILE-plane entry in a batch that advanced no cursor,
// and every STREAM-plane entry, are stamped NULL and are kept forever: neither
// names a byte the store could measure a re-read against.
func (d *DB) recordApplied(ctx context.Context, tx *sql.Tx, r routed, cursor *storev1.CursorState, writeSeq uint64, now int64) error {
	const insertSQL = `INSERT INTO write_ledger (write_id, upsert_key, write_seq, applied_at_ms, source_file_id, source_offset)
	  VALUES (?,?,?,?,?,?)`
	var sourceFile sql.NullString
	var sourceOffset sql.NullInt64
	if r.plane == planeFile && cursor != nil && cursor.GetFileId() != "" {
		sourceFile = sql.NullString{String: cursor.GetFileId(), Valid: true}
		sourceOffset = sql.NullInt64{Int64: cursor.GetOffset(), Valid: true}
	}
	if _, err := tx.ExecContext(ctx, insertSQL, r.writeID, r.upsertKey, writeSeq, now, sourceFile, sourceOffset); err != nil {
		return storagef(err, "recording write_id %q in the write ledger", r.writeID)
	}
	return nil
}

// applyIdentityPolicy decides what the batch does with an entry whose
// upsert_key already names a stored row. `upsert_key` names one thing, and an
// upsert supersedes that thing's CONTENT, never its identity — so a write that
// would give the row a different identity is not a supersession. There are two
// kinds of identity change, and they are NOT the same fault:
//
//   - A KIND CHANGE is a corruption with no legitimate cause: a served page
//     line becoming an unservable residue row (or the reverse) under a pointer
//     that still exists. Nothing ever re-ingests a row as a different KIND of
//     thing, so this stays a batch-fatal refusal, exactly as before. The
//     returned error is the strict SiteUpsertChangesIdentity refusal, still
//     available for any caller that wants the strict verdict.
//   - A BOOK MOVE is what a corrected re-ingest of ALREADY-STORED content looks
//     like: an earlier ingest booked the row under book A and the converter now
//     books the same key under its corrected book B. Moving the row would
//     teleport every pointer already handed out for it out of the book the
//     caller read it from, so the stored row is KEPT and the entry is SKIPPED —
//     reported to the caller (never swallowed), but not fatal to the batch. A
//     first insert has no identity to change, and a same-book supersede keeps
//     it, so both return (nil, nil) and the caller applies the upsert.
//
// THE ONE KIND CHANGE THAT IS A SUPERSESSION: a row stored under the RETIRED
// `keepalive` kind. The shim that predated "nothing of a keep-alive is stored"
// tagged a backgrounded subagent's frames arriving during a keep-alive turn,
// so such a row can sit under a real record's upsert_key; refusing the real
// record parked its producer's whole file. No keep-alive row is ever served or
// written again, so the retired row names nothing a pointer could hold, and
// the real record takes the key. The caller is told through `retiredFrom`.
//
// A ROW THE FILE PLANE'S RE-DERIVATION RETIRED (kindRetired) IS THE SECOND. It
// was a page line and still holds its book and position; a real page line under
// the same key in the SAME book takes it back where it stood, so a pointer
// already served for it names the line again. Into another book it is the
// ordinary book-move skip, and as any other kind the ordinary refusal.
//
// A HOOK LINE LANDING ON A ROW STORED AS A PAGE LINE IS NOT AN IDENTITY CHANGE
// EITHER (hookLineDropsStoredLine): it is the same line, stored before the
// store stopped keeping hook records, and the write supersedes it in place as
// any same-kind write would.
//
// The stored row is handed back (`stored`) whenever the write takes it, and
// again as `prior` whenever it was superseded in place, so the caller can see
// whether the write changes anything at all.
func (d *DB) applyIdentityPolicy(ctx context.Context, tx *sql.Tx, fields logging.Fields, r *routed) (identityVerdict, error) {
	row := &storedRow{}
	switch err := tx.QueryRowContext(ctx,
		`SELECT position, write_id, write_seq, plane, book_agent_id, kind, frame, last_written_at_ms FROM entry WHERE upsert_key = ?`, r.upsertKey).
		Scan(&row.position, &row.writeID, &row.writeSeq, &row.plane, &row.book, &row.kind, &row.frame, &row.lastWrittenAtMs); {
	case errors.Is(err, sql.ErrNoRows):
		// A first insert has no identity to change.
		return identityVerdict{}, nil
	case err != nil:
		return identityVerdict{}, storagef(err, "reading the identity of row %q", r.upsertKey)
	}
	if row.kind == kindKeepaliveRetired && r.kind != kindKeepaliveRetired {
		return identityVerdict{stored: row, retiredFrom: row.kind}, nil
	}
	if row.kind == kindRetired && r.kind == kindPageLine {
		if row.book.Valid != r.book.Valid || row.book.String != r.book.String {
			return identityVerdict{skip: &SkippedEntry{UpsertKey: r.upsertKey, FromBook: nullableBook(row.book), ToBook: nullableBook(r.book)}}, nil
		}
		return identityVerdict{stored: row, retiredFrom: row.kind}, d.carryStoredStamps(fields, r, row.frame)
	}
	if row.kind != r.kind && !hookLineDropsStoredLine(row.kind, r.kind) {
		return identityVerdict{}, invalidSitef(SiteUpsertChangesIdentity,
			entryField(r.index, "agent_update"),
			"entries[%d] (upsert_key=%q) would change the row's kind from %q to %q — an upsert supersedes a row's content, never its identity",
			r.index, r.upsertKey, row.kind, r.kind)
	}
	if row.book.Valid != r.book.Valid || row.book.String != r.book.String {
		return identityVerdict{skip: &SkippedEntry{
			UpsertKey: r.upsertKey,
			FromBook:  nullableBook(row.book),
			ToBook:    nullableBook(r.book),
		}}, nil
	}
	if err := d.carryStoredStamps(fields, r, row.frame); err != nil {
		return identityVerdict{}, err
	}
	return identityVerdict{stored: row, prior: row}, nil
}

// identityVerdict is what applyIdentityPolicy decided about a write and the row
// its key already names. All unset is a first insert.
type identityVerdict struct {
	// skip is the entry left unapplied, because its row is in another book.
	skip *SkippedEntry
	// stored is the row this write takes over: the one whose write id the row
	// stops naming (displaced.go). Unset on a first insert and on a skip.
	stored *storedRow
	// prior is stored again when the write supersedes it in place, and unset
	// when it was a retired row, which holds no content to compare with.
	prior *storedRow
	// retiredFrom is the retired kind the write supersedes, "" otherwise.
	retiredFrom string
}

// hookLineDropsStoredLine reports whether a write of kind `incoming` onto a row
// of kind `stored` is a hook line superseding the page line its key held from
// before kindHookDropped existed (a pre-rule shim's start, its outcome landing
// after the store began dropping hook records).
func hookLineDropsStoredLine(stored, incoming string) bool {
	return stored == kindPageLine && incoming == kindHookDropped
}

// placeUnownedLine places a page line its producer wrote `owner_unknown` in the
// book that already holds its upsert_key, or else in the one that holds the unit
// its activity belongs to (store.v1 StorePageLineOwnerUnknown).
//
// THE UNIT'S ROW NAMES THE BOOK OF A ROW FILED APART FROM IT. The run of a subagent
// a SendMessage resumed has a row of its own beside the send's card, under the same
// activity id, and it belongs where the card is. When a background subagent sent the
// message, the shim never knows the owner, so every frame of the run is
// `owner_unknown` and no write would ever open the row: the run's terminal was
// dropped, and the run stayed live. The card's book is also what the run's
// `detached_work` row takes its owner from (unitRowKey).
//
// THE PLACED LINE IS THE WRITE A KNOWN BOOK WOULD HAVE MADE. The entry is
// re-built with the stored row's book on the envelope, that book as the
// frame's attribution, and the stored row's top_level, and is classified
// again from the top -- so every check a booked line passes, it passes, and
// nothing after this point can tell the two apart.
//
// A KEY NO STORED ROW HOLDS, of a unit with no row either, or one held only by a
// never-served row, names no book: the entry is answered unplaced, never filed in a
// guessed one.
func (d *DB) placeUnownedLine(ctx context.Context, tx *sql.Tx, r routed) (routed, *UnplacedEntry, error) {
	book, topLevel, held, err := bookHolding(ctx, tx, r.upsertKey)
	if err != nil {
		return routed{}, nil, err
	}
	if !held {
		activity := pageLineActivity(r.entry.GetAgentUpdate().GetServeableFrame())
		if unit := unitRowKey(activity.GetActivityId().GetValue()); unit.Valid && unit.String != r.upsertKey {
			if book, topLevel, held, err = bookHolding(ctx, tx, unit.String); err != nil {
				return routed{}, nil, err
			}
		}
	}
	if !held {
		return routed{}, &UnplacedEntry{UpsertKey: r.upsertKey,
			Detail: "no stored row holds this upsert_key or the unit it is of, so an owner_unknown write names no book"}, nil
	}
	if !book.Valid {
		return routed{}, &UnplacedEntry{UpsertKey: r.upsertKey,
			Detail: "the stored row that would name the book is never served and has none, so an owner_unknown write names none"}, nil
	}
	entry := proto.Clone(r.entry).(*storev1.StoreEntry)
	update := entry.GetAgentUpdate()
	line := update.GetServeableFrame()
	owner := &conversationv1.AgentId{Value: book.String}
	line.Book = &storev1.StorePageLine_PageAgentId{PageAgentId: owner}
	line.GetAgentItem().GetAgentFrame().AgentId = owner
	if topLevel.Valid {
		update.TopLevel = &conversationv1.AgentId{Value: topLevel.String}
	}
	placed, err := classify(entry, r.index)
	if err != nil {
		return routed{}, nil, err
	}
	return placed, nil, nil
}

// bookHolding reads the book and the top_level of the row stored under a key, and
// whether there is one.
func bookHolding(ctx context.Context, tx *sql.Tx, upsertKey string) (book, topLevel sql.NullString, held bool, err error) {
	switch err := tx.QueryRowContext(ctx,
		`SELECT book_agent_id, top_level FROM entry WHERE upsert_key = ?`, upsertKey).Scan(&book, &topLevel); {
	case errors.Is(err, sql.ErrNoRows):
		return sql.NullString{}, sql.NullString{}, false, nil
	case err != nil:
		return sql.NullString{}, sql.NullString{}, false, storagef(err, "reading the book of row %q to place an owner_unknown write", upsertKey)
	}
	return book, topLevel, true, nil
}

// storedRow is the row an upsert found under its key: what the identity policy
// judged and what the unchanged-content test compares against.
type storedRow struct {
	position int64
	// writeID is the write the row names now, and lastWrittenAtMs when it
	// landed.
	writeID         string
	writeSeq        uint64
	plane           int64
	book            sql.NullString
	kind            string
	frame           []byte
	lastWrittenAtMs int64
}

// sameContentBarVersion reports whether a FILE-PLANE write would store exactly
// what the row already holds, apart from the conversion version that produced
// it.
//
// IT IS WHAT MAKES A RE-DERIVATION FREE FOR ITS READERS. When the sidecar's
// conversion advances it re-reads whole transcripts, and nearly every record
// converts exactly as before; superseding each such row would bump its
// write_seq and re-deliver it to every standing watch, which for a reader is a
// whole conversation replayed for nothing. Only the file plane's own re-writes
// are judged this way: a stream-plane write is the shim telling live readers
// something, and whether they have heard it before is not the store's call.
//
// THE TURN AND THE PLACE HAVE ALREADY BEEN CARRIED (carryStoredStamps), so a
// write that differs only by omitting a stamp the row already holds is the
// same content.
func sameContentBarVersion(r routed, prior *storedRow) (bool, error) {
	if r.plane != planeFile || prior.plane != planeFile {
		return false, nil
	}
	stored, err := readStoredFrame(prior.frame)
	if err != nil {
		return false, storagef(err, "the stored frame of row %q cannot be decoded to compare its content", r.upsertKey)
	}
	incoming := proto.Clone(r.entry).(*storev1.StoreEntry)
	stored.ConversionVersion, incoming.ConversionVersion = nil, nil
	// The write id is a coordinate, not content: the version is digested into
	// it, so an unchanged record re-read under a new version mints a new one.
	stored.WriteId, incoming.WriteId = "", ""
	return proto.Equal(stored, incoming), nil
}

// restamp records a file-plane write whose content the row already holds: the
// row takes the write's id, frame (which carries the new conversion version)
// and ledger row, and NOTHING that a reader can observe changes — its write_seq
// stays, so no watch replays it, no line is published, and no lifecycle table
// is touched, since those were derived from the same content already.
//
// THE WRITE IT DISPLACES NEEDS NOTHING KEPT: both are file-plane writes, and a
// file-plane write went in the ledger, with its own source, when it landed.
func (d *DB) restamp(ctx context.Context, tx *sql.Tx, fields logging.Fields, r routed, cursor *storev1.CursorState, prior *storedRow, now int64, result *WriteResult) error {
	if _, err := tx.ExecContext(ctx, `UPDATE entry SET write_id = ?, frame = ? WHERE position = ?`, r.writeID, r.frame, prior.position); err != nil {
		return d.refuse(fields, storagef(err, "restamping row %q with its new conversion version", r.upsertKey))
	}
	if err := d.recordApplied(ctx, tx, r, cursor, prior.writeSeq, now); err != nil {
		return d.refuse(fields, err)
	}
	result.Restamped++
	verbose := fields
	verbose.Position = encodePointer(prior.position).GetValue()
	verbose.WriteSeq = prior.writeSeq
	d.log.LogVerbose(verbose, "entry restamped: the row already holds this content; it takes conversion_version={conversion_version} and nothing a reader observes changes entries_index={entries_index}",
		logging.Values{"conversion_version": r.entry.GetConversionVersion(), "entries_index": r.index})
	return nil
}

// carryStoredStamps keeps a row's FIRST turn stamp and its FIRST stated
// conversation place across every later write of it, which is what
// StoreEntry.turn and StoreEntry.place promise: a fact never moves between
// turns, and no write moves a row within its book, whichever plane wrote it
// last.
//
// THE PLANES DO NOT KNOW THE SAME THINGS. The shim stamps the turn it had open;
// the sidecar stamps only a turn the vendor's records name, and a Zettel
// turn's id is in none of them — so the file plane's copy of a unit the stream
// plane already stamped arrives unstamped, and superseding the row whole would
// erase the stamp. An unstamped write therefore inherits the stored turn, and a
// write naming a DIFFERENT turn (the stream plane settling a detached unit
// while a later turn is open) keeps the stored one. A stored row with no stamp
// takes whatever the write carries, which is how a row the file plane wrote
// first is stamped when the stream plane's copy lands.
//
// THE PLACE FOLLOWS THE SAME RULE. The shim states the instant it observed a
// fact and the sidecar the vendor record's own timestamp, so the two planes'
// copies of one unit routinely state different places; the first one stated
// stands. A row stored with no place (a producer that could state none, or a
// row written before places existed) takes the first place a later write
// states — the one way a row moves within its book.
//
// The write's envelope is rewritten in place and re-serialized, because the
// stored blob is the one home of the turn (decodeLineAt serves it from there)
// and the place the order index is written from (placeRow).
func (d *DB) carryStoredStamps(fields logging.Fields, r *routed, stored []byte) error {
	prior, err := readStoredFrame(stored)
	if err != nil {
		return storagef(err, "the stored frame of row %q cannot be decoded to read its turn and place", r.upsertKey)
	}
	rewritten := false
	if kept := prior.GetTurn(); kept != nil {
		incoming := r.entry.GetTurn()
		if incoming.GetValue() != kept.GetValue() {
			if incoming != nil {
				d.log.LogVerbose(fields, "row keeps its first turn: stored_turn=\"{stored_turn}\" write_turn=\"{write_turn}\" entries_index={entries_index}",
					logging.Values{"stored_turn": kept.GetValue(), "write_turn": incoming.GetValue(), "entries_index": r.index})
			}
			r.entry.Turn = kept
			rewritten = true
		}
	}
	if kept := prior.GetPlace(); kept != nil {
		incoming := r.entry.GetPlace()
		if !proto.Equal(incoming, kept) {
			if incoming != nil {
				d.log.LogVerbose(fields, "row keeps its first stated place: stored_place={stored_at_ms}.{stored_ordinal} write_place={write_at_ms}.{write_ordinal} entries_index={entries_index}",
					logging.Values{"stored_at_ms": kept.GetAtMs(), "stored_ordinal": kept.GetOrdinal(), "write_at_ms": incoming.GetAtMs(), "write_ordinal": incoming.GetOrdinal(), "entries_index": r.index})
			}
			r.entry.Place = kept
			rewritten = true
		}
	}
	if !rewritten {
		return nil
	}
	frame, err := storedFrame(r.entry)
	if err != nil {
		return storagef(err, "re-serializing row %q with its stored turn and place", r.upsertKey)
	}
	r.frame = frame
	return nil
}

// nullableBook renders a book column for a human, distinguishing the never-served
// NULL from an agent whose id happens to be empty (which cannot occur).
func nullableBook(book sql.NullString) string {
	if !book.Valid {
		return "(none)"
	}
	return book.String
}

// upsertEntry writes the row and returns the position it occupies.
//
// `position` IS NEVER IN THE UPDATE CLAUSE. That omission is the whole
// stability guarantee of a StoreItemPointer: an upsert supersedes the row's
// content whole and leaves its place in the book exactly where the first insert
// put it, so a caller paging through a book cannot have a settling unit teleport
// past it.
//
// IT ALSO RETURNS THE ROW'S FIRST-INSERT INSTANT, which no upsert rewrites: the
// receipt instant a row with no stated place is ordered and served by.
func (d *DB) upsertEntry(ctx context.Context, tx *sql.Tx, r routed, writeSeq uint64, now int64) (int64, int64, error) {
	const upsertSQL = `INSERT INTO entry (
	    upsert_key, write_id, write_seq, plane, kind, book_agent_id, run_id, top_level, frame,
	    first_inserted_at_ms, last_written_at_ms)
	  VALUES (?,?,?,?,?,?,?,?,?,?,?)
	  ON CONFLICT(upsert_key) DO UPDATE SET
	    write_id = excluded.write_id,
	    write_seq = excluded.write_seq,
	    plane = excluded.plane,
	    kind = excluded.kind,
	    book_agent_id = excluded.book_agent_id,
	    run_id = excluded.run_id,
	    top_level = excluded.top_level,
	    frame = excluded.frame,
	    last_written_at_ms = excluded.last_written_at_ms
	  RETURNING position, first_inserted_at_ms`
	frame := r.frame
	if r.kind == kindHookDropped {
		// THE RECORD IS NOT KEPT: only the envelope's identity and stamps.
		stamps, err := hookStampsFrame(r.entry)
		if err != nil {
			return 0, 0, storagef(err, "serializing the stamps of hook line upsert_key=%q", r.upsertKey)
		}
		frame = stamps
	}
	var position, firstInsertedAtMs int64
	err := tx.QueryRowContext(ctx, upsertSQL,
		r.upsertKey, r.writeID, writeSeq, r.plane, r.kind, r.book, r.runID, r.topLevel, frame, now, now,
	).Scan(&position, &firstInsertedAtMs)
	if err != nil {
		return 0, 0, storagef(err, "writing entry upsert_key=%q write_id=%q", r.upsertKey, r.writeID)
	}
	return position, firstInsertedAtMs, nil
}

// validateCursorState is the base function for store.v1.CursorState.
func validateCursorState(c *storev1.CursorState) error {
	if c.GetFileId() == "" {
		return invalidFieldf("cursor_advance.file_id", "cursor_advance.file_id is empty — the cursor's identity is what survives the vendor's renames")
	}
	if c.GetPath() == "" {
		return invalidFieldf("cursor_advance.path", "cursor_advance.path is empty (file_id=%q)", c.GetFileId())
	}
	if c.GetOffset() < 0 {
		return invalidFieldf("cursor_advance.offset", "cursor_advance.offset is negative (file_id=%q offset=%d)", c.GetFileId(), c.GetOffset())
	}
	if ref := storewrite.ValidateCursorKeepalive(c, "cursor_advance"); ref != nil {
		return invalidSitef(ref.Site, ref.Field, "%s", ref.Detail)
	}
	return validateCursorConversion(c)
}

// validateCursorConversion is the base function for store.v1.CursorConversion
// on a cursor advance: REQUIRED, with a real version and a stated state.
//
// A POSITION WITH NO CONVERSION BEHIND IT IS ONE NO RE-DERIVATION CAN REASON
// ABOUT. The sidecar decides whether a file's rows predate its conversion from
// this and nothing else, so an advance that omitted it would read, on the next
// boot, as a file every byte of which a superseded conversion produced.
func validateCursorConversion(c *storev1.CursorState) error {
	conv := c.GetConversion()
	switch {
	case conv == nil:
		return invalidSitef(SiteCursorConversionUnset, "cursor_advance.conversion",
			"cursor_advance.conversion is unset (file_id=%q) — every advance states the conversion the file was read under", c.GetFileId())
	case conv.GetVersion() == 0:
		return invalidSitef(SiteCursorConversionUnset, "cursor_advance.conversion.version",
			"cursor_advance.conversion.version is 0 (file_id=%q), which names no conversion", c.GetFileId())
	}
	switch state := conv.GetState().(type) {
	case *storev1.CursorConversion_Current:
		return nil
	case *storev1.CursorConversion_Healing:
		if state.Healing.GetThrough() <= c.GetOffset() {
			return invalidSitef(SiteCursorConversionUnset, "cursor_advance.conversion.healing.through",
				"cursor_advance.conversion.healing.through=%d is not past the offset %d (file_id=%q) — a re-read that has reached where the older conversion stopped is `current`",
				state.Healing.GetThrough(), c.GetOffset(), c.GetFileId())
		}
		return nil
	default:
		return invalidSitef(SiteCursorConversionUnset, "cursor_advance.conversion.state",
			"cursor_advance.conversion sets no state arm (file_id=%q)", c.GetFileId())
	}
}

// upsertCursor advances one file's reader position IN THE SAME TRANSACTION as
// the records read at it. That co-commit is the entire exactly-once contract:
// split them and a crash between the two either loses records or duplicates
// them.
func (d *DB) upsertCursor(ctx context.Context, tx *sql.Tx, c *storev1.CursorState, now int64) error {
	const upsertSQL = `INSERT INTO cursor (file_id, path, offset, carry, updated_at_ms)
	  VALUES (?, ?, ?, ?, ?)
	  ON CONFLICT(file_id) DO UPDATE SET
	    path = excluded.path, offset = excluded.offset,
	    carry = excluded.carry, updated_at_ms = excluded.updated_at_ms`
	// BEFORE THE OFFSET MOVES, because it is judged against the offset the
	// cursor has until now.
	if err := d.carryCursorKeepalive(ctx, tx, c); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, upsertSQL, c.GetFileId(), c.GetPath(), c.GetOffset(), c.GetCarry(), now); err != nil {
		return storagef(err, "advancing cursor file_id=%q", c.GetFileId())
	}
	// THE CONVERSION BOOKKEEPING IS PART OF THE ADVANCE, in the same
	// transaction: a position committed without it would be read back as one a
	// superseded conversion produced.
	var through sql.NullInt64
	if healing := c.GetConversion().GetHealing(); healing != nil {
		through = sql.NullInt64{Int64: healing.GetThrough(), Valid: true}
	}
	if _, err := tx.ExecContext(ctx, upsertConversionSQL, c.GetFileId(), c.GetConversion().GetVersion(), through); err != nil {
		return storagef(err, "recording the conversion of cursor file_id=%q", c.GetFileId())
	}
	if err := storeCursorKeepalive(ctx, tx, c); err != nil {
		return err
	}
	offset := c.GetOffset()
	d.log.LogVerbose(logging.Fields{
		Operation: "store.db.write-batch", Table: "cursor", FileID: c.GetFileId(), Path: c.GetPath(), Offset: &offset,
	}, "cursor advanced conversion_version={conversion_version} healing={healing}",
		logging.Values{"conversion_version": c.GetConversion().GetVersion(), "healing": through.Valid})
	return nil
}

// upsertConversionSQL binds (file id, conversion version, healing_through or
// NULL). At package scope so the suite EXPLAINs the production text.
// An advance that leaves the conversion as it stands, which is nearly every one,
// writes no page of this table.
const upsertConversionSQL = `INSERT INTO cursor_conversion (file_id, version, healing_through)
  VALUES (?, ?, ?)
  ON CONFLICT(file_id) DO UPDATE SET
    version = excluded.version, healing_through = excluded.healing_through
  WHERE version IS NOT excluded.version OR healing_through IS NOT excluded.healing_through`

// fileTerminalHeld reports whether r is a stream-plane bash TERMINAL arriving
// at a row that already holds a file-plane terminal. That is the one
// supersession the store refuses by plane: for a bash run's terminal the file
// plane outranks the stream plane, never the reverse. Every other write —
// any non-bash row, any non-terminal arm, a file-plane write, a stream write
// over a stream-plane or non-terminal row — supersedes as usual.
//
// A LOST TERMINAL OUTRANKS NO ENDING, whichever plane wrote it. It says "we
// stopped seeing it", so a stream-plane ending, such as the stop a stand-down
// makes, replaces it. Holding it kept a run a person stopped drawn as lost for
// good. A stream-plane LOST over it says nothing new and is held.
func (d *DB) fileTerminalHeld(ctx context.Context, tx *sql.Tx, r routed) (bool, error) {
	if r.kind != kindBash || r.plane != planeStream || !BashRowIsTerminal(r.bashRow) {
		return false, nil
	}
	var plane int64
	var stored []byte
	switch err := tx.QueryRowContext(ctx,
		`SELECT plane, frame FROM entry WHERE upsert_key = ?`, r.upsertKey).Scan(&plane, &stored); {
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case err != nil:
		return false, storagef(err, "reading the plane of bash row %q", r.upsertKey)
	}
	if plane != planeFile {
		return false, nil
	}
	entry, err := readStoredFrame(stored)
	if err != nil {
		return false, storagef(err, "the stored frame of bash row %q cannot be decoded", r.upsertKey)
	}
	held := entry.GetAgentUpdate().GetBash()
	return BashRowEndsRun(held) || (BashRowIsTerminal(held) && bashIsLost(r.bashRow.GetFrame())), nil
}
