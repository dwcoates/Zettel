package db

import (
	"context"
	"database/sql"

	"google.golang.org/protobuf/proto"

	storev1 "zettel/proto/store/v1"
)

// displaced.go: the write a row stops naming when another write takes the row.
//
// THE LEDGER HOLDS ONLY WHAT THE ENTRY ROW CANNOT ANSWER. A stream-plane write
// of a numbered batch leaves no ledger row when it lands: `entry.write_id`
// names it, under a unique index, for as long as it is the row's write. The
// moment another write takes the row that answer is gone, so the displaced id
// goes in the ledger in the transaction that displaces it.
//
// WHY IT MUST. A restarted shim is a new writer counting from 1, and it can
// mint the id of a write its predecessor made: `lost:<run>`, the boot sweep's
// closings, a permission gate, a question, a prompt, a shell's start and claim.
// Forgotten, that write would be applied again over the newer one.
//
// PROGRESS IS THE EXCEPTION, and nearly all of the traffic (activityIsProgress).
// Every progress write's id comes from the uuid of the one vendor message it
// was read from, so only a resend can carry it again, and a resend is absorbed
// by its batch's number.
//
// ONE RESEND IS NOT, and rememberOvertaken is for it. The store build before
// this one does not know batch numbers, and a failed deploy hands it this
// database. A batch resent to it is judged write by write, so progress that
// the same batch then replaced would land again over the newer write.

// rememberDisplacedSQL records a displaced write. The id may be there already,
// from a batch nobody numbered, and that row stands.
const rememberDisplacedSQL = `INSERT INTO write_ledger (write_id, upsert_key, write_seq, applied_at_ms, source_file_id, source_offset)
	  VALUES (?,?,?,?,NULL,NULL)
	  ON CONFLICT(write_id) DO NOTHING`

// rememberDisplaced keeps the id of STORED, the write that is about to lose the
// row under UPSERTKEY, unless nothing can ever send it again.
//
// A FILE-PLANE WRITE IS NEVER ADDED HERE. It was recorded with its own file and
// offset when it landed, whatever batch carried it (applyEntry), so either it
// is still in the ledger or the sweep removed it because no sidecar can read
// those bytes again. Adding it back would hold it for good, since a row with no
// source is never swept and the entry does not say which file it came from.
func (d *DB) rememberDisplaced(ctx context.Context, tx *sql.Tx, upsertKey string, stored *storedRow) error {
	if stored == nil || stored.plane != planeStream {
		return nil
	}
	progress, err := storedProgress(upsertKey, stored)
	if err != nil {
		return err
	}
	if progress {
		return nil
	}
	return d.keepDisplaced(ctx, tx, upsertKey, stored.writeID, stored.writeSeq, stored.lastWrittenAtMs)
}

// keepDisplaced puts one displaced stream-plane write in the ledger.
func (d *DB) keepDisplaced(ctx context.Context, tx *sql.Tx, upsertKey, writeID string, writeSeq uint64, writtenAtMs int64) error {
	if _, err := tx.ExecContext(ctx, rememberDisplacedSQL, writeID, upsertKey, writeSeq, writtenAtMs); err != nil {
		return storagef(err, "keeping write_id %q, displaced from row %q, in the write ledger", writeID, upsertKey)
	}
	return nil
}

// landedProgress is the progress one numbered batch has landed so far, by the
// row it landed in and in the order it landed.
type landedProgress map[string][]progressWritten

type progressWritten struct {
	writeID  string
	writeSeq uint64
}

// note adds R, which has just landed at WRITESEQ, when it is progress of the
// stream plane. The file plane's is in the ledger already.
func (p landedProgress) note(r routed, writeSeq uint64) {
	if r.plane == planeStream && r.kind == kindPageLine && activityIsProgress(pageLineActivity(r.pageLine)) {
		p[r.upsertKey] = append(p[r.upsertKey], progressWritten{writeID: r.writeID, writeSeq: writeSeq})
	}
}

// rememberOvertaken keeps the ids of the progress this batch landed in R's row,
// when R is about to take that row and is neither stream-plane progress nor
// settled.
//
// EVERY ONE OF THEM, not only the last: with two pieces of progress before R,
// the first landing again would take the row from R just as the second would.
//
// THE OTHER TWO CASES NEED NOTHING. Progress landing again is followed by the
// same batch's newer progress landing again, which holds only while neither is in
// the ledger, so progress of the file plane is not exempt. Progress landing over a
// settled unit has the conclusion said again after it (concludedAfter).
func (d *DB) rememberOvertaken(ctx context.Context, tx *sql.Tx, landed landedProgress, r routed, now int64) error {
	overtaken := landed[r.upsertKey]
	if len(overtaken) == 0 {
		return nil
	}
	if r.kind == kindPageLine {
		if activity := pageLineActivity(r.pageLine); activityIsSettled(activity) || (r.plane == planeStream && activityIsProgress(activity)) {
			return nil
		}
	}
	for _, write := range overtaken {
		if err := d.keepDisplaced(ctx, tx, r.upsertKey, write.writeID, write.writeSeq, now); err != nil {
			return err
		}
	}
	delete(landed, r.upsertKey)
	return nil
}

// storedProgress reports whether a stored row holds a progress write. Only a
// page line carries an activity, so no other row's frame is opened.
func storedProgress(upsertKey string, stored *storedRow) (bool, error) {
	if stored.kind != kindPageLine {
		return false, nil
	}
	entry := &storev1.StoreEntry{}
	if err := proto.Unmarshal(stored.frame, entry); err != nil {
		return false, storagef(err, "the stored frame of row %q cannot be decoded to read whether it is progress", upsertKey)
	}
	return activityIsProgress(pageLineActivity(entry.GetAgentUpdate().GetServeableFrame())), nil
}
