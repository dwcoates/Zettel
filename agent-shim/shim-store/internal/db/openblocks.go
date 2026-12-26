package db

// openblocks.go — THE TEXT OF EVERY OPEN BLOCK, held in memory, and the
// hand-out of lines to their watchers.
//
// A STREAMED FRAGMENT IS DELIVERED, NOT STORED. A response or a thinking block
// arrives as a start, many fragments and a closing frame that carries the whole
// text. A fragment that says where it begins is added to the text held here and
// handed to the watchers of its book; no row is written for it, so a batch of
// fragments alone commits nothing, and takes the write slot only to take a block
// back. The block's ROW stays its start. opentext.go writes the text into that row
// while a block stays open.
//
// ONE MUTEX COVERS THE TEXT AND THE HAND-OUT, and that is what the three
// promises below rest on. Every committed transaction hands its lines out under
// it, before it gives the write slot back, so commits are handed out in the
// order they committed.
//
//   - Order: a watcher gets the fragments and the commits of its book in the
//     order the shim sent them, because a writer sends one batch at a time and
//     a batch is answered only after its hand-out.
//   - The handoff: a watch joins the live lines and copies the text of its
//     book's open blocks in one step (FollowBook), so every fragment is in the
//     copy or in the live lines, and in one of them only.
//   - A resend delivers once: the number of a batch that commits nothing is
//     kept here, and is judged and moved in the same step as its fragments.
//
// NOTHING SLOW RUNS UNDER IT: no disk read, no write, no log record. A block's
// text is only ever added to, so a copy of it is the slice as it stood.
//
// A BLOCK TAKEN BACK INTO MEMORY IS STARTED AGAIN. The text of a quiet block
// leaves memory once its row holds it (opentext.go), and a store that has just
// come up holds nothing. A watch opened then is given no start for the block,
// since none is held, and its reader may have less text than the row. So the
// fragment that brings the block back is handed out behind the block's start with
// the row's text, in the same step (fold): no watch can join between the two,
// and no reader meets a fragment past the text it has.
//
// THE WRITE SLOT IS HELD WHILE A BLOCK IS TAKEN BACK (takeBackAndDeliver), from the
// read of its row to the hand-out. So no commit stands between the two, nor one
// whose lines are still to be handed out: a block somebody closed is seen closed,
// and no start of it goes out behind a page that already showed the close. It
// happens once per quiet spell of a block, once per restart of the store, and for
// each batch of fragments that trails a close the sidecar wrote first. A batch that writes rows too can carry a block's fragments and its close, and its
// own window then does the same; those fragments name the close (nameEndings).
//
// THE WINDOW AFTER A COMMIT AND BEFORE ITS HAND-OUT is where the row and the
// memory disagree: the row may be closed while the block is still held as open.
// A reader that lands there is right all the same, because it reads the memory
// FIRST and the rows second, and a row that is no longer a start wins
// (FollowBook, openTexts.overlay).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"
	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/shim-store/internal/logging"
)

// ---- what one frame says about its block ----

// blockSays is what one frame of a response or a thinking block says.
type blockSays int

const (
	// saysStart is a start, with the text that had arrived when it was written.
	saysStart blockSays = iota
	// saysFragment is a fragment that says where it begins.
	saysFragment
	// saysWithheld is a withheld block's update: a token estimate, and no text.
	saysWithheld
	// saysUnplaced is a fragment that states no position (an older shim's).
	saysUnplaced
	// saysClosed is the block's closing frame, on any of its arms.
	saysClosed
)

// blockFrame is one frame of a response or a thinking block, read for its text.
type blockFrame struct {
	activity string
	says     blockSays
	// text is what a start or a fragment carries.
	text string
	// begins is the byte a fragment begins at.
	begins uint64
}

// blockFrameOf reads an activity as a frame of a block that carries text, or
// false when it is any other unit.
func blockFrameOf(activity *conversationv1.AgentActivity) (blockFrame, bool) {
	frame := blockFrame{activity: activity.GetActivityId().GetValue(), says: saysClosed}
	switch item := activity.GetItem().(type) {
	case *conversationv1.AgentActivity_Response:
		switch result := item.Response.GetResult().(type) {
		case *conversationv1.AgentResponse_Start:
			frame.says, frame.text = saysStart, result.Start.GetMarkdownSoFar()
		case *conversationv1.AgentResponse_Update:
			frame.fragment(result.Update.GetNewMarkdown(), result.Update.BeginsAtByte)
		}
		return frame, true
	case *conversationv1.AgentActivity_Thinking:
		switch result := item.Thinking.GetResult().(type) {
		case *conversationv1.AgentThinking_Start:
			frame.says, frame.text = saysStart, result.Start.GetTextSoFar()
		case *conversationv1.AgentThinking_Update:
			if delta := result.Update.GetText(); delta != nil {
				frame.fragment(delta.GetNewText(), delta.BeginsAtByte)
			} else {
				frame.says = saysWithheld
			}
		}
		return frame, true
	default:
		return blockFrame{}, false
	}
}

func (f *blockFrame) fragment(text string, begins *uint64) {
	f.says, f.text = saysUnplaced, text
	if begins != nil {
		f.says, f.begins = saysFragment, *begins
	}
}

// lineBlockFrame is blockFrameOf for the activity a page line carries.
func lineBlockFrame(line *storev1.StorePageLine) (blockFrame, bool) {
	return blockFrameOf(pageLineActivity(line))
}

// setStartText writes TEXT into the start a page line carries, in place. The
// line must hold a block's start, and it panics on any other.
func setStartText(line *storev1.StorePageLine, text string) {
	if frame, ok := lineBlockFrame(line); !ok || frame.says != saysStart {
		panic(fmt.Sprintf("shim-store db: a start's text was set on a line that holds no start: %T", pageLineActivity(line).GetItem()))
	}
	switch item := pageLineActivity(line).GetItem().(type) {
	case *conversationv1.AgentActivity_Response:
		item.Response.GetStart().MarkdownSoFar = &text
	case *conversationv1.AgentActivity_Thinking:
		item.Thinking.GetStart().TextSoFar = &text
	default:
		panic(fmt.Sprintf("shim-store db: a start's text was set on a line carrying %T", item))
	}
}

// ---- a block held in memory ----

// openBlock is one block whose row is not closed. Every field but `text`,
// `rowText`, `writeSeq` and `due` is fixed when it is made.
type openBlock struct {
	key     string
	agentID string
	// position, turn and place are the row's, and start its line, which nothing
	// changes: whoever serves it clones it first. writeSeq is the row's newest
	// write, which writing the text into the row moves (opentext.go).
	position int64
	writeSeq uint64
	turn     *conversationv1.TurnId
	place    servedPlace
	start    *storev1.StorePageLine
	// text is the block's text so far. It is only ever appended to, so
	// text[:n:n] taken under the mutex stays what it was.
	text []byte
	// unknown says the row holds a fragment that states no position, so nobody
	// here knows the text before it. The text is then empty and stays so.
	unknown bool
	// rowText is how many bytes of the text the row holds.
	rowText int
	// due is when opentext.go next looks at the block.
	due time.Time
}

// textNow is the text as it stands, which later fragments do not change.
func (b *openBlock) textNow() []byte { return b.text[:len(b.text):len(b.text)] }

// copy is the block as it stands, sharing the text it has now.
func (b *openBlock) copy() *openBlock {
	copied := *b
	copied.text = b.textNow()
	return &copied
}

// startLine is the block's start carrying the text so far, as a line that is no
// write. The line is a clone, which nothing changes afterwards.
func (b *openBlock) startLine() LineWritten {
	line := proto.Clone(b.start).(*storev1.StorePageLine)
	setStartText(line, string(b.text))
	return LineWritten{AgentID: b.agentID, Line: lineAt(b.position, line, b.turn, b.place), Position: b.position, WriteSeq: b.writeSeq, Unstored: true, key: b.key}
}

// blockOfRow is the open block a row stands for, or nil when its line is no
// block's or closes one.
func (d *DB) blockOfRow(key, agentID string, position int64, writeSeq uint64, turn *conversationv1.TurnId, place servedPlace, line *storev1.StorePageLine) *openBlock {
	frame, ok := lineBlockFrame(line)
	if !ok || frame.says == saysClosed {
		return nil
	}
	b := &openBlock{
		key: key, agentID: agentID, position: position, writeSeq: writeSeq, turn: turn, place: place, start: line,
		unknown: frame.says != saysStart, due: d.mono().Add(openTextInterval),
	}
	if !b.unknown {
		b.text, b.rowText = []byte(frame.text), len(frame.text)
	}
	return b
}

// ---- where a block stands, for a fragment of it ----

// heldBlock is where one block stands as a fragment of it is judged.
type heldBlock struct {
	// block is the open block, nil when the row is closed or there is none.
	block *openBlock
	// closed says a row stands under the key and no fragment changes it.
	closed bool
	// book is the row's book, for a fragment naming another.
	book sql.NullString
	// length is the text's length, moved by the fragments of the batch that is
	// being judged.
	length int
	// reported says this batch's answer already names the block as misplaced.
	reported bool
}

func heldOpen(b *openBlock) *heldBlock {
	return &heldBlock{block: b, book: sql.NullString{String: b.agentID, Valid: true}, length: len(b.text)}
}

// fragmentAdded is what an unstored line adds to its block: the fragment, and
// the block as it stood when the fragment was judged, for the case that the
// memory let go of it in between.
type fragmentAdded struct {
	frame blockFrame
	base  *openBlock
}

// placement is where a fragment lies against a text of a given length.
type placement int

const (
	// placedNext begins where the text ends.
	placedNext placement = iota
	// placedCovered lies wholly inside the text: it was already added.
	placedCovered
	// placedApart begins past the end, or runs over it: text is missing, or is
	// not the text the producer means.
	placedApart
)

func placeFragment(frame blockFrame, length int) placement {
	held := uint64(length)
	switch {
	case frame.begins > held:
		return placedApart
	case frame.begins+uint64(len(frame.text)) <= held:
		return placedCovered
	case frame.begins == held:
		return placedNext
	default:
		return placedApart
	}
}

// judgeFragment decides what a fragment does against HELD, the block as this
// batch has left it, and adds the outcome to RESULT: a line for the watchers,
// nothing at all (already held, or the block is closed), or a block the
// producer must state whole again.
//
// IT TOUCHES NEITHER THE ROW NOR THE HELD TEXT. The text changes when the
// batch is handed out (fold), so a batch that rolls back leaves no trace.
func judgeFragment(r routed, held *heldBlock, result *WriteResult) {
	frame := *r.fragment
	misplaced := func(detail string) {
		if held.reported {
			return
		}
		held.reported = true
		result.Misplaced = append(result.Misplaced, MisplacedFragment{ActivityID: frame.activity, Detail: detail})
	}
	switch {
	case held.block == nil && !held.closed:
		misplaced("no row stands under the block's key")
	case held.book != r.book:
		result.Skipped = append(result.Skipped, SkippedEntry{UpsertKey: r.upsertKey, FromBook: nullableBook(held.book), ToBook: nullableBook(r.book)})
	case held.closed:
		result.Absorbed++
	case frame.says == saysWithheld:
		result.deliver(r, held.block)
	case held.block.unknown:
		misplaced("the block's row holds a fragment that states no position, so the text before this one is not known")
	default:
		switch placeFragment(frame, held.length) {
		case placedCovered:
			result.Absorbed++
		case placedNext:
			held.length += len(frame.text)
			result.deliver(r, held.block)
		case placedApart:
			misplaced(fmt.Sprintf("the fragment is bytes %d to %d of the block, and the text held is %d bytes long", frame.begins, frame.begins+uint64(len(frame.text)), held.length))
		}
	}
}

// deliver adds R, an unstored fragment of BLOCK, to the lines handed out.
func (r *WriteResult) deliver(fragment routed, block *openBlock) {
	r.Lines = append(r.Lines, LineWritten{
		AgentID:  block.agentID,
		Line:     lineAt(block.position, fragment.pageLine, block.turn, block.place),
		Position: block.position,
		WriteSeq: block.writeSeq,
		Unstored: true,
		key:      fragment.upsertKey,
		adds:     &fragmentAdded{frame: *fragment.fragment, base: block},
	})
	r.Delivered++
}

// noteBlockRow tells the batch where a block stands after a row it wrote under
// KEY, so a later fragment of the same batch is judged against that. OPEN is the
// block the row stands for, nil when the row closed it.
//
// A START OVER A HELD TEXT LEAVES THE LONGER OF THE TWO, as the hand-out will
// (fold).
func (d *DB) noteBlockRow(result *WriteResult, key string, book sql.NullString, open *openBlock) {
	held := &heldBlock{closed: true, book: book}
	if open != nil {
		held = heldOpen(open)
		before := result.blocks[key]
		if before == nil {
			before = d.heldNow(key)
		}
		if before != nil && !open.unknown {
			held.length = max(held.length, before.length)
		}
	}
	if result.blocks == nil {
		result.blocks = map[string]*heldBlock{}
	}
	result.blocks[key] = held
}

// ---- the registry ----

// Delivery is what one hand-out gives the watchers: the lines and bash rows of
// one committed transaction, or the fragments of a batch that committed nothing.
type Delivery struct {
	Producer string
	Lines    []LineWritten
	BashRows []BashRowWritten
	// Committed is false for a batch of fragments alone.
	Committed bool
}

// DeliverySink hands one Delivery to the standing watchers. It is called with
// the hand-out's mutex held, so it must not block and must not call back into
// the database. The function it returns, when not nil, is called once the mutex
// is free, and is where the sink writes its records.
type DeliverySink func(ctx context.Context, delivery Delivery) (report func())

// batchMark is the highest batch of one writer that is finished with, and the
// answer it was given (nil for an empty one).
type batchMark struct {
	number uint64
	answer *storev1.WriteBatchSuccess
}

// openBlocks is the open blocks, the writers' numbers and the sink, under the
// one mutex the file's head describes.
type openBlocks struct {
	mu     sync.Mutex
	blocks map[string]*openBlock
	// writers has one small entry per shim process that wrote to this store
	// process, as the batch_writer table does, so it is not pruned.
	writers map[string]batchMark
	sink    DeliverySink
	// bytes is the length of every held text, added up.
	bytes int64
	// delivered counts the fragments handed out without being stored.
	delivered uint64
	// opened wakes opentext.go when a block arrives while none was held.
	opened chan struct{}
}

func newOpenBlocks() *openBlocks {
	return &openBlocks{
		blocks:  map[string]*openBlock{},
		writers: map[string]batchMark{},
		opened:  make(chan struct{}, 1),
	}
}

// counts is how many fragments were handed out without being stored, and how
// many bytes of text are held.
func (o *openBlocks) counts() (delivered uint64, bytes int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.delivered, o.bytes
}

// OnDelivery sets where every hand-out goes. It is set once, before the first
// write.
func (d *DB) OnDelivery(sink DeliverySink) {
	d.open.mu.Lock()
	defer d.open.mu.Unlock()
	if d.open.sink != nil {
		panic("shim-store db: a second delivery sink")
	}
	d.open.sink = sink
}

// hold keeps B as the block under its key. The mutex is held.
func (o *openBlocks) hold(b *openBlock) {
	if before := o.blocks[b.key]; before != nil {
		o.bytes -= int64(len(before.text))
	} else if len(o.blocks) == 0 {
		select {
		case o.opened <- struct{}{}:
		default:
		}
	}
	o.blocks[b.key] = b
	o.bytes += int64(len(b.text))
}

// drop lets go of the block under KEY, if one is held. The mutex is held.
func (o *openBlocks) drop(key string) {
	if before := o.blocks[key]; before != nil {
		o.bytes -= int64(len(before.text))
		delete(o.blocks, key)
	}
}

// add appends a fragment's text to a held block. The mutex is held.
func (o *openBlocks) add(b *openBlock, text string) {
	b.text = append(b.text, text...)
	o.bytes += int64(len(text))
}

// fold applies one hand-out's lines to the open blocks, in order, and answers
// the lines to give the watchers. A fragment that no longer follows its block's
// text is left out and answered in LOST. The mutex is held.
//
// A FRAGMENT OF A BLOCK THAT IS NOT HELD TAKES IT BACK, and the block's start with
// the text it was judged against goes out first (the file's head). The write slot
// is held whenever that happens, so the row it was judged against is the row now.
func (o *openBlocks) fold(lines []LineWritten) (out, lost []LineWritten) {
	for _, line := range lines {
		switch {
		case line.adds != nil:
			b := o.blocks[line.key]
			if b == nil {
				b = line.adds.base.copy()
				o.hold(b)
				// A start with no text says nothing its readers were not told.
				if len(b.text) > 0 {
					out = append(out, b.startLine())
				}
			}
			if line.adds.frame.says == saysFragment {
				switch placeFragment(line.adds.frame, len(b.text)) {
				case placedCovered:
					continue
				case placedApart:
					lost = append(lost, line)
					continue
				case placedNext:
					o.add(b, line.adds.frame.text)
				}
			}
			o.delivered++
		case line.opens != nil:
			b := line.opens.copy()
			if before := o.blocks[line.key]; before != nil {
				b.due = before.due
				if len(before.text) > len(b.text) {
					b.text = before.text
				}
			}
			o.hold(b)
		default:
			// ANY OTHER WRITE OF THE ROW ENDS WHAT IS HELD: the closing frame
			// of either plane, a retirement, or a fragment of an older shim,
			// which the row now holds.
			o.drop(line.key)
		}
		out = append(out, line)
	}
	nameEndings(out)
	return out, lost
}

// nameEndings gives every unstored line of one hand-out the write after it that
// ends its block, if there is one (LineWritten.endedBy).
//
// A PAGE CAN BE READ BETWEEN A TRANSACTION'S COMMIT AND ITS HAND-OUT, and then
// shows a block closed whose fragments, committed beside the close, are still to
// be handed out. No memory holds such a block, when the batch also opened it or
// took it back, so its fragments name the close themselves.
func nameEndings(lines []LineWritten) {
	ended := map[string]uint64{}
	for i := len(lines) - 1; i >= 0; i-- {
		line := &lines[i]
		switch {
		case line.Unstored:
			line.endedBy = ended[line.key]
		case line.opens == nil && ended[line.key] == 0:
			ended[line.key] = line.WriteSeq
		}
	}
}

// handOut folds one result into the open blocks and gives its lines to the
// watchers. NAMED moves its writer to this batch.
//
// A COMMITTED TRANSACTION CALLS IT WHILE IT STILL HOLDS THE WRITE SLOT, so the
// next transaction cannot be handed out before this one.
func (d *DB) handOut(ctx context.Context, producer string, named *storev1.WriterBatch, result *WriteResult, committed bool) {
	d.handOutLocked(ctx, producer, named, result, committed)()
}

// handOutLocked is handOutHeld under the mutex, which a panic gives back too: a
// mutex left locked would hang every write, page and watch of a store that looks
// alive.
func (d *DB) handOutLocked(ctx context.Context, producer string, named *storev1.WriterBatch, result *WriteResult, committed bool) (report func()) {
	d.open.mu.Lock()
	defer d.open.mu.Unlock()
	return d.handOutHeld(ctx, producer, named, result, committed)
}

// handOutHeld is handOut with the mutex already held. The report it answers is
// called once the mutex is free.
func (d *DB) handOutHeld(ctx context.Context, producer string, named *storev1.WriterBatch, result *WriteResult, committed bool) (report func()) {
	o := d.open
	lines, lost := o.fold(result.Lines)
	if named != nil && named.GetNumber() > o.writers[named.GetWriterId()].number {
		o.writers[named.GetWriterId()] = batchMark{number: named.GetNumber(), answer: result.Answer()}
	}
	var sinkReport func()
	if o.sink != nil {
		sinkReport = o.sink(ctx, Delivery{Producer: producer, Lines: lines, BashRows: result.BashRows, Committed: committed})
	}
	return func() {
		for _, line := range lost {
			d.log.Log(logging.Fields{Operation: "store.db.hand-out", Level: "error", Producer: producer, BookAgentID: line.AgentID, UpsertKey: line.key},
				"a fragment that followed its block's text when its batch was judged no longer does; it is not delivered begins={begins}", logging.Values{"begins": line.adds.frame.begins})
		}
		if sinkReport != nil {
			sinkReport()
		}
	}
}

// ---- reading a block's row ----

// blockRowSQL binds (upsert_key). At package scope so the suite EXPLAINs it.
const blockRowSQL = `SELECT e.position, e.write_seq, e.kind, e.book_agent_id, e.frame, p.at_ms, p.ordinal, p.recorded
	  FROM entry e LEFT JOIN entry_place p ON p.position = e.position
	  WHERE e.upsert_key = ?`

// readHeldBlock reads where a block stands from its row.
func (d *DB) readHeldBlock(ctx context.Context, read rowReader, key string) (*heldBlock, error) {
	var position int64
	var writeSeq uint64
	var kind string
	var book sql.NullString
	var frame []byte
	var atMs, ordinal, recorded sql.NullInt64
	switch err := read(ctx, []any{&position, &writeSeq, &kind, &book, &frame, &atMs, &ordinal, &recorded}, blockRowSQL, key); {
	case errors.Is(err, sql.ErrNoRows):
		return &heldBlock{}, nil
	case err != nil:
		return nil, storagef(err, "reading where the block %q stands", key)
	}
	if kind != kindPageLine {
		return &heldBlock{closed: true, book: book}, nil
	}
	place, err := scanPlace(position, atMs, ordinal, recorded)
	if err != nil {
		return nil, err
	}
	line, err := decodeLineAt(frame, position, place)
	if err != nil {
		return nil, err
	}
	block := d.blockOfRow(key, book.String, position, writeSeq, line.GetTurn(), place, line.GetLine())
	if block == nil {
		return &heldBlock{closed: true, book: book}, nil
	}
	return heldOpen(block), nil
}

// applyFragment judges one fragment of a batch that also writes rows, inside
// its transaction: against what the batch itself did to the block, else the
// held block, else the row.
//
// THE HELD BLOCK IS AS NEW AS THE ROW HERE, because this transaction holds the
// write slot and every one before it was handed out before giving the slot back.
func (d *DB) applyFragment(ctx context.Context, tx *sql.Tx, fields logging.Fields, r routed, result *WriteResult) error {
	held := result.blocks[r.upsertKey]
	if held == nil {
		held = d.heldNow(r.upsertKey)
	}
	if held == nil {
		read, err := d.readHeldBlock(ctx, rowOf(tx), r.upsertKey)
		if err != nil {
			return d.refuse(fields, err)
		}
		held = read
	}
	if result.blocks == nil {
		result.blocks = map[string]*heldBlock{}
	}
	result.blocks[r.upsertKey] = held
	judgeFragment(r, held, result)
	return nil
}

// heldNow is the block held in memory under KEY, or nil.
func (d *DB) heldNow(key string) *heldBlock {
	d.open.mu.Lock()
	defer d.open.mu.Unlock()
	if b := d.open.blocks[key]; b != nil {
		return heldOpen(b.copy())
	}
	return nil
}

// ---- a batch of fragments alone ----

// onlyFragments reports whether a batch commits nothing: every entry is a
// fragment, and nothing rides beside them.
func onlyFragments(routes []routed, batch *storev1.EntryBatch, shapes []*storev1.ShapeObservation) bool {
	if len(routes) == 0 || batch.GetCursorAdvance() != nil || len(shapes) > 0 || len(batch.GetAgentLocators()) > 0 ||
		len(batch.GetShellRunClaims()) > 0 || len(batch.GetRetirements()) > 0 {
		return false
	}
	for _, r := range routes {
		if r.fragment == nil {
			return false
		}
	}
	return true
}

// deliverFragments hands out a batch of fragments alone. It commits nothing.
//
// THE BATCH IS JUDGED AND HANDED OUT IN ONE STEP under the mutex. While its blocks
// are held and its writer is known, that step needs nothing else, and no write
// slot. Otherwise takeBackAndDeliver reads what is missing.
func (d *DB) deliverFragments(ctx context.Context, base logging.Fields, class WriteClass, named *storev1.WriterBatch, routes []routed) (WriteResult, error) {
	result, lacks := d.deliverHeld(ctx, base, named, routes, nil)
	if lacks.nothing() {
		return result, nil
	}
	return d.takeBackAndDeliver(ctx, base, class, named, routes)
}

// lacking is what must be read from the database before a batch of fragments
// alone can be judged.
type lacking struct {
	// blocks is the keys nobody holds and nobody has read.
	blocks []string
	// writer says the batch's writer has not been seen since the store came up.
	writer bool
}

func (l lacking) nothing() bool { return len(l.blocks) == 0 && !l.writer }

// deliverHeld judges and hands out a batch of fragments alone against the held
// blocks and READS, or does nothing and answers what is lacking for that.
func (d *DB) deliverHeld(ctx context.Context, base logging.Fields, named *storev1.WriterBatch, routes []routed, reads map[string]*heldBlock) (WriteResult, lacking) {
	var result WriteResult
	var resent bool
	var handedOut func()
	lacks := func() lacking {
		// Deferred for the reason handOutLocked gives.
		d.open.mu.Lock()
		defer d.open.mu.Unlock()
		lacks := lacking{blocks: d.open.missing(routes, reads), writer: !d.open.knows(named)}
		if lacks.nothing() {
			result, resent, handedOut = d.judgeAndHandOut(ctx, base, named, routes, reads)
		}
		return lacks
	}()
	if !lacks.nothing() {
		return WriteResult{}, lacks
	}
	handedOut()
	if !resent {
		d.log.LogVerbose(base, "fragments handed out, nothing committed delivered={delivered} absorbed={absorbed} skipped={skipped} misplaced={misplaced}",
			logging.Values{"delivered": result.Delivered, "absorbed": result.Absorbed, "skipped": len(result.Skipped), "misplaced": len(result.Misplaced)})
	}
	return result, lacks
}

// takeBackAndDeliver is deliverFragments for a batch with a block nobody holds,
// or of a writer nobody has seen since the store came up. It reads both from the
// database, holding the write slot from the read to the hand-out (the file's
// head says what that rules out). It opens no transaction.
//
// IT ENDS: no row changes under the slot, so a row is read once, and only a block
// that was held a moment ago and has been let go of since sends it round again.
//
// ITS WAIT FOR THE SLOT IS TIMED AS A WRITE'S IS, though it commits nothing:
// streamed text is waiting there. The budget of its statement covers the reads
// alone.
func (d *DB) takeBackAndDeliver(ctx context.Context, base logging.Fields, class WriteClass, named *storev1.WriterBatch, routes []routed) (WriteResult, error) {
	reads := map[string]*heldBlock{}
	queued, timed := d.mono(), base
	defer func() { d.traceWriteTiming(StatementOpenBlock, timed, queued, int64(len(reads)), 1) }()
	err := d.acquireSlot(ctx, class)
	granted := d.mono()
	timed.LockWait = granted.Sub(queued)
	if err != nil {
		return WriteResult{}, d.refuse(timed, err)
	}
	// Nothing is committed, so the checkpoint job has nothing to look at.
	defer d.writes.release()
	defer func() {
		d.observeQuery(StatementOpenBlock, "entry", base, granted, int64(len(reads)))
		d.traceStatement(ctx, StatementOpenBlock, "entry", base, int64(len(reads)))
	}()
	for {
		result, lacks := d.deliverHeld(ctx, base, named, routes, reads)
		if lacks.nothing() {
			return result, nil
		}
		if lacks.writer {
			if err := d.readWriterMark(ctx, named.GetWriterId()); err != nil {
				return WriteResult{}, d.refuse(base, err)
			}
		}
		for _, key := range lacks.blocks {
			held, err := d.readHeldBlock(ctx, d.read.queryRow, key)
			if err != nil {
				fields := base
				fields.UpsertKey = key
				return WriteResult{}, d.refuse(fields, err)
			}
			reads[key] = held
		}
		if d.blockRowsRead != nil {
			d.blockRowsRead()
		}
	}
}

// knows reports whether NAMED's writer has a mark in memory; a batch nobody
// numbered needs none. The mutex is held.
func (o *openBlocks) knows(named *storev1.WriterBatch) bool {
	if named == nil {
		return true
	}
	_, known := o.writers[named.GetWriterId()]
	return known
}

// missing is the keys of ROUTES that are neither held nor among READS, each
// once. The mutex is held.
func (o *openBlocks) missing(routes []routed, reads map[string]*heldBlock) []string {
	var keys []string
	seen := map[string]bool{}
	for _, r := range routes {
		if key := r.upsertKey; !seen[key] && o.blocks[key] == nil && reads[key] == nil {
			seen[key] = true
			keys = append(keys, key)
		}
	}
	return keys
}

// judgeAndHandOut judges a batch of fragments alone against the held blocks and
// READS, and hands it out. The mutex is held; the report is called once it is
// free. RESENT says the batch's number was already finished with.
func (d *DB) judgeAndHandOut(ctx context.Context, base logging.Fields, named *storev1.WriterBatch, routes []routed, reads map[string]*heldBlock) (result WriteResult, resent bool, report func()) {
	if named != nil {
		if mark := d.open.writers[named.GetWriterId()]; named.GetNumber() <= mark.number {
			answer, record := d.owedAnswer(base, named, mark)
			return answer, true, record
		}
	}
	result.blocks = map[string]*heldBlock{}
	for _, r := range routes {
		held := result.blocks[r.upsertKey]
		if held == nil {
			if b := d.open.blocks[r.upsertKey]; b != nil {
				held = heldOpen(b.copy())
			} else {
				held = reads[r.upsertKey]
			}
			result.blocks[r.upsertKey] = held
		}
		judgeFragment(r, held, &result)
	}
	handedOut := d.handOutHeld(ctx, base.Producer, named, &result, false)
	misplaced := result.Misplaced
	return result, false, func() {
		handedOut()
		d.reportMisplaced(base, misplaced)
	}
}

// reportMisplaced records the blocks a batch's answer asks its producer to state
// whole again. WARN, because text was lost between the two: the store crashed,
// or a write was dropped. The producer's start repairs it.
func (d *DB) reportMisplaced(base logging.Fields, misplaced []MisplacedFragment) {
	for _, m := range misplaced {
		fields := base
		fields.Level = "warn"
		d.log.Log(fields, "a fragment does not follow its block's text; the producer is asked for the whole text so far activity={activity}: {detail}",
			logging.Values{"activity": m.ActivityID, "detail": m.Detail})
	}
}

// ---- the handoff from page to live ----

// BookHandoff is what a watch serves before and among its live lines: the
// replay of everything written since its page, each open block's start with its
// text, and which of the live lines those two already said.
type BookHandoff struct {
	// Lines is the replay, then the starts, to be sent in order before any live
	// line.
	Lines []LineWritten
	// Replayed is how many of Lines are the replay's.
	Replayed int
	// through is the newest write the reader has once it has been sent the
	// replay: the page's pin, or the replay's newest when that is later.
	through uint64
	// closed is the pointers whose row the replay, or FollowBook's own read,
	// says no fragment goes on from.
	closed map[string]bool
}

// NewBookHandoff puts a handoff together from the replay of a page pinned at
// PINSEQ and the starts copied as the watch joined.
//
// A COPIED START IS DROPPED WHEN THE REPLAY HOLDS ITS ROW AND THE ROW IS NO
// LONGER A START. The replay is read after the copy was taken, so the row is the
// newer of the two: the block closed in between, perhaps in a commit that has
// not been handed out yet, and is never opened again.
func NewBookHandoff(pinSeq uint64, replay, starts []LineWritten) BookHandoff {
	h := BookHandoff{Lines: replay, Replayed: len(replay), through: pinSeq, closed: map[string]bool{}}
	for _, line := range replay {
		h.through = max(h.through, line.WriteSeq)
		if line.Retired || !isOpenRow(line.Line.GetLine()) {
			h.closed[line.Line.GetAt().GetValue()] = true
		}
	}
	for _, start := range starts {
		if !h.closed[start.Line.GetAt().GetValue()] {
			h.Lines = append(h.Lines, start)
		}
	}
	return h
}

// Through is the write a watch has come through once it has sent the replay.
func (h *BookHandoff) Through() uint64 { return h.through }

// isOpenRow reports whether a row's line is a block that what is delivered goes on
// from: its start, or the token estimate an older store kept as the row of a
// withheld block. A fragment without a position is a row no placed one follows.
func isOpenRow(line *storev1.StorePageLine) bool {
	frame, ok := lineBlockFrame(line)
	return ok && (frame.says == saysStart || frame.says == saysWithheld)
}

// Admits reports whether a live line is still to be sent, and is asked once for
// each, in the order they were handed out.
//
// A WRITE AT OR BELOW THE REPLAY'S NEWEST IS DROPPED: write ordinals are
// assigned in commit order, so the replay carries it or what superseded it. This
// is also what drops the lines of a commit the replay read before they were
// handed out. A FRAGMENT IS NO WRITE and carries its row's ordinal, so it is
// judged by its row instead: dropped when the replay says the block is closed, or
// when the reader has the write that closed it beside the fragment (endedBy), and
// sent otherwise, since every fragment handed out after the watch joined comes
// after the text it copied.
func (h *BookHandoff) Admits(line LineWritten) bool {
	at := line.Line.GetAt().GetValue()
	if line.Unstored {
		return !h.closed[at] && (line.endedBy == 0 || line.endedBy > h.through)
	}
	if line.WriteSeq <= h.through {
		return false
	}
	delete(h.closed, at)
	return true
}

// FollowBook joins a watch to the live lines of one book and reads what it must
// serve before them. JOIN registers the watch with the sink's fan-out; it is
// called once, with the hand-out's mutex held, in the same step that copies the
// book's open blocks. The replay is read after it, and then the row of each
// copied block.
//
// THE REPLAY REACHES BACK TO REPLAYFROM, which is before the page's own PINSEQ
// for a reader that was cut off (CatchUpSince). The pin is a floor under what
// the replay came through: it read everything the page's transaction saw.
//
// THE ROWS ARE READ BECAUSE THE REPLAY CANNOT SAY EVERY CLOSE. A page read in the
// window after a commit and before its hand-out already shows the block closed,
// and pins the closing write, so the replay after that pin is empty while the
// memory still holds the block as open. Its start would open it again, and no
// later line would close it.
func (d *DB) FollowBook(ctx context.Context, agentID string, pinSeq, replayFrom uint64, join func()) (BookHandoff, error) {
	copied := d.joinBook(agentID, join)
	replay, err := d.LinesSince(ctx, agentID, replayFrom)
	if err != nil {
		return BookHandoff{}, err
	}
	var starts []LineWritten
	var closed []string
	for _, b := range copied {
		row, err := d.readHeldBlock(ctx, d.read.queryRow, b.key)
		if err != nil {
			return BookHandoff{}, d.refuse(logging.Fields{Operation: "store.db.follow-book", Table: "entry", BookAgentID: agentID, UpsertKey: b.key}, err)
		}
		switch {
		case row.block == nil || !isOpenRow(row.block.start):
			closed = append(closed, encodePointer(b.position).GetValue())
		case len(b.text) > 0:
			starts = append(starts, b.startLine())
		}
	}
	handoff := NewBookHandoff(pinSeq, replay, starts)
	for _, at := range closed {
		handoff.closed[at] = true
	}
	return handoff, nil
}

func (d *DB) joinBook(agentID string, join func()) []*openBlock {
	d.open.mu.Lock()
	defer d.open.mu.Unlock()
	join()
	return d.open.ofBook(agentID)
}

// ofBook is a copy of every open block of one book, oldest row first. The mutex
// is held.
func (o *openBlocks) ofBook(agentID string) []*openBlock {
	var copied []*openBlock
	for _, b := range o.blocks {
		if b.agentID == agentID {
			copied = append(copied, b.copy())
		}
	}
	sort.Slice(copied, func(i, j int) bool { return copied[i].position < copied[j].position })
	return copied
}

// ---- pages ----

// openTexts is the text of one book's open blocks by row position, copied
// BEFORE the page's snapshot is taken. A block that closes after the copy is
// closed in the snapshot or is still a start there, and the copy is laid over a
// start only.
type openTexts map[int64][]byte

func (d *DB) openTextsOf(agentID string) openTexts {
	d.open.mu.Lock()
	defer d.open.mu.Unlock()
	texts := openTexts{}
	for _, b := range d.open.ofBook(agentID) {
		texts[b.position] = b.text
	}
	return texts
}

// overlay gives a page's line the text its block holds, when the row is still a
// start and says less. LINE was decoded for this page alone.
func (t openTexts) overlay(position int64, line *storev1.StoreLineAt) {
	text, ok := t[position]
	if !ok {
		return
	}
	if frame, isBlock := lineBlockFrame(line.GetLine()); isBlock && frame.says == saysStart && len(text) > len(frame.text) {
		setStartText(line.GetLine(), string(text))
	}
}
