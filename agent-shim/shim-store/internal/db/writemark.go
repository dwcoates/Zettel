package db

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	storev1 "zettel/proto/store/v1"
	"zettel/shim-store/internal/logging"
)

// THE WRITE MARK (store.v1 StoreWriteMark): how far through one book's writes a
// watch has come, as an opaque value its caller hands back to resume by.
//
// IT IS A WRITE ORDINAL AND WHAT PROVES WHOSE ORDINAL IT IS. `write_seq` alone
// is a number, and a database that replaced another counts from one again: a
// mark at 900 of the old database would name write 900 of the new one, and
// everything the caller was owed below it would be skipped in silence. So a
// mark also carries:
//
//   - THE LIFE that minted it, this process's random id. A mark of this life is
//     of this open database by construction. A mark of an EARLIER life is of
//     this database only as far as the database reached when this life opened
//     it: every write an earlier life could have marked had committed by then,
//     so a higher ordinal is one this database never held. That is what refuses
//     a database restored to an earlier state, and it goes on refusing it after
//     later writes have passed the ordinal, which a comparison with the newest
//     write would not.
//   - THE WITNESS, a digest of the book's name and the database's first entry
//     row (its key and the instant it was inserted, neither of which any write
//     changes, on a row nothing deletes). A replaced database has another first
//     row, and another book has another name.
//
// NOTHING IS STORED FOR IT, deliberately. A table would be the plainer home for
// a database's identity, and a build that has never heard of a table takes the
// file for a foreign one and removes it, so a rollback of the build that added
// it would cost the owner the record.

// writeMarkPrefix marks a value as a write mark this store minted, for the
// reason pointerPrefix does.
const writeMarkPrefix = "swm1-"

// markDigits is the length of a mark's life and of its witness: 64 bits each,
// hex-encoded.
const markDigits = 16

// firstEntrySQL reads what no write ever changes of the database's first row.
const firstEntrySQL = `SELECT upsert_key, first_inserted_at_ms FROM entry ORDER BY position LIMIT 1`

// newestWriteSQL is the newest write ordinal the database holds, zero when it
// holds none.
const newestWriteSQL = `SELECT COALESCE(MAX(write_seq), 0) FROM entry`

// newestRowSQL is the newest row the database holds, zero when it holds none.
// Rows are numbered in first-insert order and never renumbered.
const newestRowSQL = `SELECT COALESCE(MAX(position), 0) FROM entry`

// markLife is what one open of the database knows for its marks.
type markLife struct {
	// id is this open's random id.
	id string
	// openedAt is the newest write ordinal the database held when it opened.
	openedAt uint64
	// firstEntry is the database's first entry row, once there is one. The row
	// never changes, so it is read once.
	firstEntry atomic.Pointer[string]
}

// beginMarkLife draws this open's life and reads how far the database had come.
//
// crypto/rand never fails on a supported platform (it crashes the program
// instead), so an error is an invariant broken.
func (d *DB) beginMarkLife(ctx context.Context) error {
	raw := make([]byte, markDigits/2)
	if _, err := rand.Read(raw); err != nil {
		panic(fmt.Sprintf("shim-store db: drawing the database's life id: %v", err))
	}
	var openedAt uint64
	if err := d.sql.QueryRowContext(ctx, newestWriteSQL).Scan(&openedAt); err != nil {
		return storagef(err, "reading the newest write the database opened with")
	}
	d.marks.id = hex.EncodeToString(raw)
	d.marks.openedAt = openedAt
	return nil
}

// WriteMark mints the mark of one book at a write ordinal.
//
// Minted per frame and per watcher, so it touches the database only until the
// first row is known.
func (d *DB) WriteMark(ctx context.Context, agentID string, seq uint64) (*storev1.StoreWriteMark, error) {
	base := logging.Fields{Operation: "store.db.write-mark", Table: "entry", BookAgentID: agentID, WriteSeq: seq}
	witness, err := d.markWitness(ctx, d.read.queryRow, agentID)
	if err != nil {
		return nil, d.refuse(base, err)
	}
	return &storev1.StoreWriteMark{Value: writeMarkPrefix + d.marks.id + "-" + witness + "-" + strconv.FormatUint(seq, 36)}, nil
}

// rowReader reads at most one row into dest, as readPool.queryRow does: the one
// read a helper needs that is asked of the read pool or of a transaction.
type rowReader func(ctx context.Context, dest []any, query string, args ...any) error

// rowOf is the rowReader of a transaction, which holds its lease already.
func rowOf(tx *sql.Tx) rowReader {
	return func(ctx context.Context, dest []any, query string, args ...any) error {
		return tx.QueryRowContext(ctx, query, args...).Scan(dest...)
	}
}

// markWitness is the witness of one book in this database.
//
// A DATABASE WITH NO ROW YET IS WITNESSED BY THE BOOK ALONE. Only a mark at
// ordinal zero can be minted there, and resolveWriteMark never compares its
// witness.
func (d *DB) markWitness(ctx context.Context, read rowReader, agentID string) (string, error) {
	first := d.marks.firstEntry.Load()
	if first == nil {
		var upsertKey string
		var insertedAtMs int64
		err := read(ctx, []any{&upsertKey, &insertedAtMs}, firstEntrySQL)
		switch {
		case err == nil:
			row := strconv.FormatInt(insertedAtMs, 10) + "\x00" + upsertKey
			d.marks.firstEntry.Store(&row)
			first = &row
		case isNoRows(err):
			empty := ""
			first = &empty
		default:
			return "", storagef(err, "reading the database's first entry")
		}
	}
	sum := sha256.Sum256([]byte(agentID + "\x00" + *first))
	return hex.EncodeToString(sum[:])[:markDigits], nil
}

// resolveWriteMark is the ordinal a mark resumes its book from, or the refusal
// of one this database cannot resume from. FIELD is the request field the mark
// came in, for the refusal; NEWEST is the newest write ordinal the reading
// transaction sees.
//
// ORDINAL ZERO IS BEFORE EVERY WRITE OF EVERY DATABASE, so a mark there resumes
// anywhere: the watch that held it had been sent nothing, and everything the
// book holds is owed to it.
func (d *DB) resolveWriteMark(ctx context.Context, tx *sql.Tx, agentID string, mark *storev1.StoreWriteMark, field string, newest uint64) (uint64, error) {
	life, witness, seq, err := decodeWriteMark(mark, field)
	if err != nil {
		return 0, err
	}
	if seq == 0 {
		return 0, nil
	}
	want, err := d.markWitness(ctx, rowOf(tx), agentID)
	if err != nil {
		return 0, err
	}
	if witness != want {
		return 0, staleWriteMarkf(field, "%s was minted for another book than %q, or on a database this one replaced", field, agentID)
	}
	held := newest
	if life != d.marks.id {
		held = d.marks.openedAt
	}
	if seq > held {
		return 0, staleWriteMarkf(field, "%s names write %d of book %q, and this database held no write past %d when it could have been minted", field, seq, agentID, held)
	}
	return seq, nil
}

// decodeWriteMark takes a mark apart, refusing anything this store did not mint
// as ErrInvalid: a malformed mark is a malformed REQUEST, never a stale one.
func decodeWriteMark(mark *storev1.StoreWriteMark, field string) (life, witness string, seq uint64, err error) {
	value := mark.GetValue()
	if value == "" {
		return "", "", 0, invalidFieldf(field, "%s.value is empty", field)
	}
	malformed := func() (string, string, uint64, error) {
		return "", "", 0, invalidFieldf(field, "%s.value %q is not a store-minted write mark", field, value)
	}
	rest, ok := strings.CutPrefix(value, writeMarkPrefix)
	if !ok {
		return malformed()
	}
	parts := strings.Split(rest, "-")
	if len(parts) != 3 || len(parts[0]) != markDigits || len(parts[1]) != markDigits {
		return malformed()
	}
	seq, parseErr := strconv.ParseUint(parts[2], 36, 64)
	if parseErr != nil {
		return malformed()
	}
	return parts[0], parts[1], seq, nil
}
