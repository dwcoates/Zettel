package convert

// A FORK'S INHERITED RECORDS ARE NEVER STORED IN THE FORK'S BOOK.
//
// The vendor's session fork copies the parent's records into the fork's
// transcript with their content unchanged and stamps each copy with
// `forkedFrom: {sessionId, messageUuid}`, naming the parent record it came from
// (shim.v1 ForkSession, src/proto/src/shim/v1/endpoint_fork_session.proto). Those
// records are already filed in the PARENT's book, and the fork's feed reads its
// inherited past from there. Storing them again would file the same facts under
// two books: the store keys rows by what the record says (a tool_use id, a
// message id), so the second write is refused as a row moving between books.
//
// THE STAMP IS THE WHOLE TEST. It is the vendor's own mark, present on exactly
// the records it copied and on nothing the fork goes on to say, so the skip is
// exact without counting lines or reading the parent. Like a keep-alive's
// records, an inherited record is still converted — every join it opens or
// settles stays as warm as any other's — and only its entries are withheld.
//
// NOR DOES THE FORK'S OWN RECORD EVER WRITE A UNIT THE FORK COPIED. The joins
// stay warm across the boundary, so a record the fork wrote itself can name a
// call its copied context opened. The commonest is the vendor's own: a fork
// taken while the parent's calls are running starts by answering each of them
// with a "[Tool call interrupted: ...]" result, which carries no `forkedFrom`.
// A skill's document, a task notification and a TaskStop can cross the same
// way. The unit's row is the parent's, settled there with the call's real
// outcome, and the fork's feed reads it from the parent's book. The rule is
// held where a record's entries leave the converter (withholdInheritedUnits),
// so it covers every join there is and every one added later.

import (
	"strings"

	storev1 "zettel/proto/store/v1"
	"zettel/shim-claude-sidecar/internal/logging"
)

// inheritedByFork reports whether `record` is one the vendor's fork copied
// from the parent conversation.
func inheritedByFork(record map[string]any) bool {
	return obj(record["forkedFrom"]) != nil
}

// noteInheritedUnit remembers UNIT as the parent's when the record converting
// now is one the fork copied.
func (c *Converter) noteInheritedUnit(unit string) {
	if c.recordInherited {
		c.inheritedUnits[unit] = true
	}
}

// ownRecordOfInheritedUnit reports whether the record converting now is the
// fork's own while UNIT is one its copied context opened, so UNIT's row is in
// the parent's book and not this record's to write.
func (c *Converter) ownRecordOfInheritedUnit(unit string) bool {
	return !c.recordInherited && c.inheritedUnits[unit]
}

// withholdInheritedUnits answers ENTRIES without those that would write a unit
// the fork copied from its parent, and with RECORD kept whole as one residue in
// their place. An entry on any other row passes untouched.
func (c *Converter) withholdInheritedUnits(entries []*storev1.StoreEntry, record map[string]any, at Attribution) []*storev1.StoreEntry {
	if c.recordInherited || len(c.inheritedUnits) == 0 {
		return entries
	}
	kept := make([]*storev1.StoreEntry, 0, len(entries))
	withheld := 0
	for _, entry := range entries {
		unit, isUnit := strings.CutPrefix(entry.GetUpsertKey(), ActivityKey(""))
		if !isUnit || !c.ownRecordOfInheritedUnit(unit) {
			kept = append(kept, entry)
			continue
		}
		withheld++
		// IT ANNOUNCES NO ROW, so it carries no upsert_key: nothing was stored.
		c.log.With(at.ctxFor("fork-inherited-unit")).With(logging.Context{ActivityID: unit}).LogVerbose(
			"the fork's own {record_type} record names a unit the fork copied from its parent, whose row is in the parent's book; kept as residue, not re-booked", logging.Values{"record_type": str(record["type"])})
	}
	if withheld == 0 {
		return entries
	}
	return append(kept, VendorSpecificEntry(at, "fork/inherited_unit", record))
}
