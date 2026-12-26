package db

// opentext.go — THE TEXT OF A BLOCK THAT STAYS OPEN IS WRITTEN INTO ITS ROW.
//
// Most blocks close within seconds and never need it. One that has been open for
// openTextInterval has its text written into its row, as the row's start, and
// again every interval while more arrives; so does every open block before a
// planned exit. A crash of the store therefore loses at most the text since the
// last of these writes, and the next fragment's position says so.
//
// IT TAKES A WRITE ORDINAL, AND NO STANDING WATCH IS TOLD OF IT. Every watch that
// stands has had the fragments, so no line is handed out, and the row keeps its
// write id. The ordinal is for a reader whose watch was cut: resumed by its write
// mark (writemark.go), it is served the row by its replay, and so has the text
// that arrived while no watch stood, though the block is quiet and nobody holds
// it any more. A planned restart of the store cuts every watch that way.
//
// THIS IS ALSO WHERE MEMORY IS LET GO. A block whose text is in its row, and that
// got nothing more for an interval, is dropped: its shim may never come back. A
// later fragment reads the row again.

import (
	"context"
	"database/sql"
	"sort"
	"time"

	"google.golang.org/protobuf/proto"
	"zettel/shim-store/internal/logging"
)

// openTextInterval is how long a block is open before its text is first written
// into its row, and how long between writes after. Half of 403 blocks were open
// under 2.7 s and nine in ten under 7.1 s (measured 2026-12-22), so at 10 s most
// blocks never reach it.
const openTextInterval = 10 * time.Second

// OpenTextOperation is the operation of every record of these writes.
const OpenTextOperation = "store.db.open-text"

// The two statements, at package scope so the suite EXPLAINs them.
const (
	// openTextRowSQL binds (position).
	openTextRowSQL = `SELECT kind, frame FROM entry WHERE position = ?`
	// writeOpenTextSQL binds (frame, the new write_seq, position).
	writeOpenTextSQL = `UPDATE entry SET frame = ?, write_seq = ? WHERE position = ?`
)

// RunOpenTextWrites is the resident store's job. It runs until ctx ends; main.go
// stops it, and then calls FlushOpenText, BEFORE closing the database.
//
// A BLOCK THAT ARRIVES IS NEVER DUE BEFORE ONE ALREADY HELD, since each is due
// one interval after it arrived or was last written, so the job is woken only
// when it was holding nothing.
func (d *DB) RunOpenTextWrites(ctx context.Context) {
	waits := d.jobWaits()
	for {
		due, held := d.open.nextDue()
		if !held {
			select {
			case <-ctx.Done():
				return
			case <-d.open.opened:
			}
			continue
		}
		timer := waits.NewTimer(max(due.Sub(d.mono()), 0))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		// A failure is recorded where it happened and tried again at the next
		// interval; the text stays in memory until it is in the row.
		_ = d.writeDueText(ctx)
		if d.openTextPassed != nil {
			d.openTextPassed()
		}
	}
}

// nextDue is when the first held block is due, or false when none is held.
func (o *openBlocks) nextDue() (time.Time, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var first time.Time
	for _, b := range o.blocks {
		if first.IsZero() || b.due.Before(first) {
			first = b.due
		}
	}
	return first, len(o.blocks) > 0
}

// writeDueText writes the text of every block that is due, in one commit, and
// lets go of the due ones whose text the row already has.
func (d *DB) writeDueText(ctx context.Context) error {
	return d.writeOpenText(ctx, d.open.takeDue(d.mono()))
}

// takeDue is a copy of every block due at NOW whose row is behind its text. Each
// is next due an interval from now. A due block whose row is not behind is let
// go.
func (o *openBlocks) takeDue(now time.Time) []*openBlock {
	o.mu.Lock()
	defer o.mu.Unlock()
	var behind []*openBlock
	for key, b := range o.blocks {
		switch {
		case b.due.After(now):
		case len(b.text) == b.rowText:
			o.drop(key)
		default:
			b.due = now.Add(openTextInterval)
			behind = append(behind, b.copy())
		}
	}
	return behind
}

// FlushOpenText writes the text of every open block into its row, however long
// it has been open: a planned exit, after which nothing holds the text.
func (d *DB) FlushOpenText(ctx context.Context) error {
	return d.writeOpenText(ctx, d.open.behind())
}

// behind is a copy of every block whose row is behind its text.
func (o *openBlocks) behind() []*openBlock {
	o.mu.Lock()
	defer o.mu.Unlock()
	var behind []*openBlock
	for _, b := range o.blocks {
		if len(b.text) > b.rowText {
			behind = append(behind, b.copy())
		}
	}
	return behind
}

// writeOpenText writes the texts of BLOCKS into their rows in one transaction.
//
// EACH ROW IS READ AGAIN INSIDE IT, and written only while it is still a start
// that says less: a block may have closed since the copy was taken, and a closed
// block stays closed.
func (d *DB) writeOpenText(ctx context.Context, blocks []*openBlock) error {
	if len(blocks) == 0 {
		return nil
	}
	sort.Slice(blocks, func(i, j int) bool { return blocks[i].position < blocks[j].position })
	base := logging.Fields{Operation: OpenTextOperation, Table: "entry", WriteClass: WriteBulk.String()}
	started := d.mono()
	fields := base
	defer func() {
		d.observeWriteTransaction(StatementOpenText, "entry", fields, started, int64(len(blocks)), 1)
	}()
	tx, release, err := d.beginWrite(ctx, WriteBulk)
	fields.LockWait = d.mono().Sub(started)
	if err != nil {
		if !IsContextError(err) {
			err = storagef(err, "begin the write of the open blocks' texts")
		}
		return d.refuse(base, err)
	}
	defer release()
	defer d.endTx(tx, base)

	seq, err := d.currentWriteSeq(ctx, tx)
	if err != nil {
		return d.refuse(base, err)
	}
	written := make([]*openBlock, 0, len(blocks))
	bytes := 0
	for _, b := range blocks {
		row := base
		row.UpsertKey, row.BookAgentID = b.key, b.agentID
		frame, err := frameWithText(ctx, tx, b)
		if err != nil {
			return d.refuse(row, err)
		}
		if frame == nil {
			continue
		}
		seq++
		if _, err := tx.ExecContext(ctx, writeOpenTextSQL, frame, seq, b.position); err != nil {
			return d.refuse(row, storagef(err, "writing the open text of row %q", b.key))
		}
		b.writeSeq = seq
		written = append(written, b)
		bytes += len(b.text)
	}
	if err := tx.Commit(); err != nil {
		return d.refuse(base, storagef(err, "commit the open blocks' texts"))
	}
	d.open.wrote(written)
	d.log.LogVerbose(base, "open texts written into their rows blocks={blocks} bytes={bytes} closed_meanwhile={closed}",
		logging.Values{"blocks": len(written), "bytes": bytes, "closed": len(blocks) - len(written)})
	return nil
}

// frameWithText is a block's row with the block's text in it, or nil when the
// row is no longer a start or says as much already.
func frameWithText(ctx context.Context, tx *sql.Tx, b *openBlock) ([]byte, error) {
	var kind string
	var frame []byte
	if err := tx.QueryRowContext(ctx, openTextRowSQL, b.position).Scan(&kind, &frame); err != nil {
		return nil, storagef(err, "reading row %q to write its open text", b.key)
	}
	if kind != kindPageLine {
		return nil, nil
	}
	entry, err := readStoredFrame(frame)
	if err != nil {
		return nil, storagef(err, "the stored frame of row %q cannot be decoded to write its open text", b.key)
	}
	line := entry.GetAgentUpdate().GetServeableFrame()
	standing, ok := lineBlockFrame(line)
	if !ok || standing.says != saysStart || len(standing.text) >= len(b.text) {
		return nil, nil
	}
	setStartText(line, string(b.text))
	written, err := proto.Marshal(entry)
	if err != nil {
		return nil, storagef(err, "re-serializing row %q with its open text", b.key)
	}
	return written, nil
}

// wrote records that the rows of BLOCKS now hold their texts. The write slot is
// still held, so a block that was closed meanwhile is held no longer. BLOCKS are
// copies, which carry the ordinals their rows were written at.
func (o *openBlocks) wrote(blocks []*openBlock) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, written := range blocks {
		if b := o.blocks[written.key]; b != nil {
			b.rowText, b.writeSeq = len(written.text), written.writeSeq
		}
	}
}
