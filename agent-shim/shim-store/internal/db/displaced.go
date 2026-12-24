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
	if _, err := tx.ExecContext(ctx, rememberDisplacedSQL, stored.writeID, upsertKey, stored.writeSeq, stored.lastWrittenAtMs); err != nil {
		return storagef(err, "keeping write_id %q, displaced from row %q, in the write ledger", stored.writeID, upsertKey)
	}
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
