package db

import (
	"context"
	"database/sql"
	"errors"

	"google.golang.org/protobuf/proto"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/shim-store/internal/logging"
)

// writerbatch.go: a batch its writer numbered (store.v1 WriterBatch), and what
// the store owes one it already committed.
//
// A RESEND IS RECOGNIZED WHOLE, BY ITS NUMBER. The shim resends a batch whose
// reply was lost, and the write ledger used to tell that resend from a new
// write one row at a time, which took a ledger row for every write the store
// ever applied. A numbered batch needs none for that: its writer sends one
// batch at a time and keeps a batch's number on every resend, so any number at
// or below the highest committed one is a batch that is finished with.
//
// A BATCH OF STREAMED FRAGMENTS COMMITS NOTHING, so its number and answer are
// kept in memory instead (openblocks.go). A store that crashed has forgotten
// them, and then where each fragment begins says what was already added.
//
// ONE ROW PER WRITER holds that highest number and the answer it was given, in
// the batch's own transaction, so a batch that rolled back never moved it. A
// writer is one shim process, so the table grows by one small row per process;
// nothing removes them.

const batchWriterTable = "batch_writer"

// batchWriterDDL creates the table. `answer` is the serialized store.v1
// WriteBatchSuccess the batch at `number` was given.
const batchWriterDDL = `CREATE TABLE IF NOT EXISTS batch_writer (
  writer_id       TEXT    PRIMARY KEY,
  number          INTEGER NOT NULL,
  answer          BLOB    NOT NULL,
  committed_at_ms INTEGER NOT NULL
)`

// The two statements over the table, at package scope so the suite EXPLAINs
// the production text itself.
const (
	batchWriterSQL       = `SELECT number, answer FROM batch_writer WHERE writer_id = ?`
	recordBatchWriterSQL = `INSERT INTO batch_writer (writer_id, number, answer, committed_at_ms)
	  VALUES (?,?,?,?)
	  ON CONFLICT(writer_id) DO UPDATE SET
	    number = excluded.number, answer = excluded.answer, committed_at_ms = excluded.committed_at_ms`
)

// validateWriterBatch refuses a batch whose name names nothing. The server
// refuses both on the envelope first; this is the storage layer's own check,
// as every other field of a batch has.
func validateWriterBatch(named *storev1.WriterBatch) error {
	if named.GetWriterId() == "" {
		return invalidSitef(SiteWriterIDEmpty, "writer_batch.writer_id",
			"writer_batch.writer_id is empty — a numbered batch names the writer that counts it")
	}
	if named.GetNumber() == 0 {
		return invalidSitef(SiteWriterBatchNumberZero, "writer_batch.number",
			"writer_batch.number is 0 (writer_id=%q) — a writer counts its batches from 1", named.GetWriterId())
	}
	return nil
}

// WriteNumberedBatch commits one batch its writer numbered, or, when that
// number is not above the highest the writer has committed, applies nothing
// and answers what is owed for it (WriteResult.Resent).
//
// A NUMBERED BATCH IS INTERACTIVE, so this takes no class: one transaction,
// durable or nothing. A bulk batch commits in several, and one number could not
// say which of them landed.
func (d *DB) WriteNumberedBatch(ctx context.Context, producer string, named *storev1.WriterBatch, batch *storev1.EntryBatch, shapes []*storev1.ShapeObservation) (WriteResult, error) {
	if err := validateWriterBatch(named); err != nil {
		return WriteResult{}, d.refuse(logging.Fields{Operation: "store.db.write-batch", Table: batchWriterTable, Producer: producer}, err)
	}
	return d.writeBatch(ctx, producer, WriteInteractive, named, batch, shapes)
}

// CommittedBatchAnswer answers what is owed for a numbered batch the store has
// already committed, or false when its number is above the writer's highest.
//
// IT IS ASKED BEFORE A NUMBERED BATCH IS REFUSED ON ITS CONTENT. A batch can
// commit under one build of the store, lose its reply to that build's
// replacement, and be resent to a build whose validation has since been
// tightened. Refusing it there would have its writer send the rows again under
// new numbers, and a replaced progress write is in no ledger to absorb it, so
// it would be applied twice. The number answers first, whatever validation now
// says of the content.
//
// IT NEEDS NO WRITE SLOT. Two builds never hold the database at once, so the
// attempt that committed ran in a process that is gone, and its commit is
// already visible to any reader. Within one build the same bytes validate the
// same way, so no attempt of a batch this build refuses can be committing now.
//
// REFUSED IS WHY THIS BUILD WOULD REFUSE THE BATCH. Answering by the number
// leaves its writer with a success, so a record here is the only place the
// disagreement between the two builds is said.
func (d *DB) CommittedBatchAnswer(ctx context.Context, named *storev1.WriterBatch, refused error) (WriteResult, bool, error) {
	base := logging.Fields{Operation: "store.db.committed-batch", Table: batchWriterTable}
	if err := validateWriterBatch(named); err != nil {
		return WriteResult{}, false, d.refuse(base, err)
	}
	started := d.mono()
	tx, release, err := d.beginRead(ctx)
	if err != nil {
		return WriteResult{}, false, d.refuse(base, storagef(err, "begin read transaction"))
	}
	defer release()
	defer d.endTx(tx, base)
	answer, committed, err := d.answeredBefore(ctx, tx, base, named)
	if err != nil {
		return WriteResult{}, false, d.refuse(base, err)
	}
	var rows int64
	if committed {
		rows = 1
		d.log.Log(base, "batch {number} of writer {writer_id} is answered by its number, though this build would refuse its content: {refusal}",
			logging.Values{"number": named.GetNumber(), "writer_id": named.GetWriterId(), "refusal": refused.Error()})
	}
	d.observeQuery(StatementCommittedBatch, batchWriterTable, base, started, rows)
	d.traceStatement(ctx, StatementCommittedBatch, batchWriterTable, base, rows)
	return answer, committed, nil
}

// answeredBefore answers what NAMED is owed when its number is not above its
// writer's highest: the answer given at that number, and an empty success below
// it. The highest is the larger of the one kept in memory, which alone knows
// the batches that committed nothing (openblocks.go), and the committed one.
func (d *DB) answeredBefore(ctx context.Context, tx *sql.Tx, fields logging.Fields, named *storev1.WriterBatch) (WriteResult, bool, error) {
	mark, _ := d.heldMark(named.GetWriterId())
	if named.GetNumber() > mark.number {
		highest, stored, err := readBatchWriter(ctx, rowOf(tx), named.GetWriterId())
		if err != nil {
			return WriteResult{}, false, err
		}
		if named.GetNumber() > highest {
			return WriteResult{}, false, nil
		}
		mark = batchMark{number: highest}
		if named.GetNumber() == highest {
			if mark.answer, err = decodeBatchAnswer(named.GetWriterId(), highest, stored); err != nil {
				return WriteResult{}, false, err
			}
		}
	}
	result, record := d.owedAnswer(fields, named, mark)
	record()
	return result, true, nil
}

// owedAnswer is what NAMED is owed, its number being at or below MARK's, and the
// record that says so.
func (d *DB) owedAnswer(fields logging.Fields, named *storev1.WriterBatch, mark batchMark) (result WriteResult, record func()) {
	result = WriteResult{Resent: true}
	if named.GetNumber() == mark.number {
		result.Skipped, result.Unplaced, result.Misplaced = entriesOfAnswer(mark.answer)
	}
	return result, func() {
		fields.Level = "info"
		d.log.Log(fields, "batch {number} of writer {writer_id} is not above its highest committed batch {highest}: it applies nothing and is given the answer owed skipped={skipped} unplaced={unplaced} misplaced={misplaced}",
			logging.Values{"number": named.GetNumber(), "writer_id": named.GetWriterId(), "highest": mark.number, "skipped": len(result.Skipped), "unplaced": len(result.Unplaced), "misplaced": len(result.Misplaced)})
	}
}

// heldMark is WRITERID's mark in memory, false when it has none.
func (d *DB) heldMark(writerID string) (batchMark, bool) {
	d.open.mu.Lock()
	defer d.open.mu.Unlock()
	mark, known := d.open.writers[writerID]
	return mark, known
}

// readWriterMark brings a writer's committed mark into memory, where a batch
// that commits nothing is judged by it. A mark that got there meanwhile stands,
// since it is the newer.
func (d *DB) readWriterMark(ctx context.Context, writerID string) error {
	highest, stored, err := readBatchWriter(ctx, d.read.queryRow, writerID)
	if err != nil {
		return err
	}
	mark := batchMark{number: highest}
	if highest > 0 {
		if mark.answer, err = decodeBatchAnswer(writerID, highest, stored); err != nil {
			return err
		}
	}
	d.open.mu.Lock()
	defer d.open.mu.Unlock()
	if _, known := d.open.writers[writerID]; !known {
		d.open.writers[writerID] = mark
	}
	return nil
}

// readBatchWriter reads a writer's highest committed batch and its serialized
// answer, or 0 for a writer with no row.
func readBatchWriter(ctx context.Context, read rowReader, writerID string) (highest uint64, stored []byte, err error) {
	switch err := read(ctx, []any{&highest, &stored}, batchWriterSQL, writerID); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, nil, nil
	case err != nil:
		return 0, nil, storagef(err, "reading the highest batch of writer %q", writerID)
	}
	return highest, stored, nil
}

func decodeBatchAnswer(writerID string, number uint64, stored []byte) (*storev1.WriteBatchSuccess, error) {
	answer := &storev1.WriteBatchSuccess{}
	if err := proto.Unmarshal(stored, answer); err != nil {
		return nil, storagef(err, "the stored answer of batch %d of writer %q cannot be decoded", number, writerID)
	}
	return answer, nil
}

// recordBatchWriter moves NAMED's writer to this batch and keeps the answer it
// is given, IN THE BATCH'S OWN TRANSACTION. Split them and a crash between the
// two would either answer a batch that never landed or apply one twice.
func (d *DB) recordBatchWriter(ctx context.Context, tx *sql.Tx, named *storev1.WriterBatch, result WriteResult, now int64) error {
	answer, err := proto.Marshal(result.Answer())
	if err != nil {
		return storagef(err, "serializing the answer of batch %d of writer %q", named.GetNumber(), named.GetWriterId())
	}
	if _, err := tx.ExecContext(ctx, recordBatchWriterSQL, named.GetWriterId(), named.GetNumber(), answer, now); err != nil {
		return storagef(err, "recording batch %d of writer %q", named.GetNumber(), named.GetWriterId())
	}
	return nil
}

// Answer is the success arm this result is answered with: the entries the
// store left unchanged, those it could not place, and the blocks whose text it
// asks for again. All ride success, since the batch was applied for every other
// entry.
func (r WriteResult) Answer() *storev1.WriteBatchSuccess {
	answer := &storev1.WriteBatchSuccess{}
	for _, s := range r.Skipped {
		answer.Skipped = append(answer.Skipped, &storev1.WriteBatchSkippedEntry{UpsertKey: s.UpsertKey, FromBook: s.FromBook, ToBook: s.ToBook})
	}
	for _, u := range r.Unplaced {
		answer.Unplaced = append(answer.Unplaced, &storev1.WriteBatchUnplacedEntry{UpsertKey: u.UpsertKey, Detail: u.Detail})
	}
	for _, m := range r.Misplaced {
		answer.Misplaced = append(answer.Misplaced, &storev1.WriteBatchMisplacedFragment{Activity: &conversationv1.AgentActivityId{Value: m.ActivityID}, Detail: m.Detail})
	}
	return answer
}

// entriesOfAnswer reads back what Answer wrote.
func entriesOfAnswer(answer *storev1.WriteBatchSuccess) (skipped []SkippedEntry, unplaced []UnplacedEntry, misplaced []MisplacedFragment) {
	for _, s := range answer.GetSkipped() {
		skipped = append(skipped, SkippedEntry{UpsertKey: s.GetUpsertKey(), FromBook: s.GetFromBook(), ToBook: s.GetToBook()})
	}
	for _, u := range answer.GetUnplaced() {
		unplaced = append(unplaced, UnplacedEntry{UpsertKey: u.GetUpsertKey(), Detail: u.GetDetail()})
	}
	for _, m := range answer.GetMisplaced() {
		misplaced = append(misplaced, MisplacedFragment{ActivityID: m.GetActivity().GetValue(), Detail: m.GetDetail()})
	}
	return skipped, unplaced, misplaced
}
