package db

import (
	"strings"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
)

// thought is a thinking block at its conclusion.
func thought() *conversationv1.AgentThinking {
	return &conversationv1.AgentThinking{Result: &conversationv1.AgentThinking_Success{Success: &conversationv1.AgentThinkingSuccess{
		Reasoning: &conversationv1.AgentThinkingSuccess_Withheld{Withheld: &conversationv1.AgentThinkingWithheld{}},
	}}}
}

// TestTheLedgerRowsARewriteLeavesBehind puts one ledger row beside one entry
// per case and rewrites the store once. The rules are judged twice, by the copy
// and by the comparison, and a row either is in the new ledger or is not.
func TestTheLedgerRowsARewriteLeavesBehind(t *testing.T) {
	day := lateResendAge.Milliseconds()
	type ledgerRow struct {
		source    any
		appliedMs int64
	}
	old, edge, recent := ledgerRow{nil, testNow - 2*day}, ledgerRow{nil, testNow - day}, ledgerRow{nil, testNow - day/2}
	fromFile := ledgerRow{"file-1", testNow - 2*day}
	for _, tt := range []struct {
		name string
		// item is the content of the entry under the row's upsert key, nil for
		// no entry.
		item any
		file bool
		// named is true when the entry names this very write.
		named  bool
		row    ledgerRow
		retire bool
		kept   bool
	}{
		{name: "the old stream write its entry names", item: bashSuccess(), named: true, row: old, kept: false},
		{name: "the recent stream write its entry names", item: bashSuccess(), named: true, row: recent, kept: true},
		{name: "the stream write its entry names, exactly a day old", item: bashSuccess(), named: true, row: edge, kept: true},
		{name: "the file write its entry names", item: bashSuccess(), file: true, named: true, row: old, kept: true},
		{name: "a file write with a source its entry names", item: bashSuccess(), file: true, named: true, row: fromFile, kept: true},
		{name: "a stream write with a source its entry names", item: bashSuccess(), named: true, row: fromFile, kept: true},
		{name: "an old write of a concluded response", item: proseSaying("said"), row: old, kept: false},
		{name: "an old write of a concluded thinking block", item: thought(), row: old, kept: false},
		{name: "an old write with a source of a concluded response", item: proseSaying("said"), row: fromFile, kept: true},
		{name: "a recent write of a concluded response", item: proseSaying("said"), row: recent, kept: true},
		{name: "a write of a concluded response exactly a day old", item: proseSaying("said"), row: edge, kept: true},
		{name: "an old write of a response still growing", item: proseGrowing("so"), row: old, kept: true},
		{name: "an old write of a thinking block still going", item: thinkingOn(), row: old, kept: true},
		{name: "an old write of a concluded shell call", item: bashSuccess(), row: old, kept: true},
		{name: "an old write of a concluded response since retired", item: proseSaying("said"), row: old, retire: true, kept: false},
		{name: "an old write of no entry at all", row: old, kept: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d, _ := bloatedStore(t)
			if tt.item != nil {
				entry := pageEntry("w-standing", "u-case", "agent-1", frameItem(activityFrame("agent-1", "case", tt.item)))
				if tt.file {
					entry = onFilePlane(entry)
				}
				writeNumbered(t, d, "writer-case", 1, entry)
			}
			mustExec(t, d, `DELETE FROM write_ledger WHERE upsert_key = 'u-case'`)
			if tt.retire {
				mustExec(t, d, `UPDATE entry SET kind = ? WHERE upsert_key = 'u-case'`, kindRetired)
			}
			writeID := "w-earlier"
			if tt.named {
				writeID = "w-standing"
			}
			mustExec(t, d, `INSERT INTO write_ledger (write_id, upsert_key, write_seq, applied_at_ms, source_file_id) VALUES (?, 'u-case', 1, ?, ?)`, writeID, tt.row.appliedMs, tt.row.source)

			// Act
			mustRewrite(t, d, testRewritePolicy())

			// Assert
			if kept := ledgerHas(t, d, writeID); kept != tt.kept {
				t.Fatalf("kept = %t, want %t", kept, tt.kept)
			}
		})
	}
}

func TestAFrameThatCannotBeReadIsNeverLeftBehind(t *testing.T) {
	// Arrange: the frame decides whether an old ledger row goes, and it is
	// garbage.
	d, s := bloatedStore(t)
	mustExec(t, d, `UPDATE entry SET frame = x'ffffff' WHERE upsert_key = 'activity:bloat'`)

	// Act
	report, err := d.Rewrite(ctx(), testRewritePolicy())

	// Assert
	if err == nil || report.Outcome != RewriteFailed {
		t.Fatalf("Rewrite = %+v, %v; want a failure", report, err)
	}
	if !strings.Contains(err.Error(), "cannot be decoded to read whether its text concluded") {
		t.Fatalf("Rewrite = %v, want it to name the frame", err)
	}
	s.assertLogged(t, "error", "cannot be decoded to read whether its text concluded")
}

func TestTheFrameFunctionsRefuseWhatTheyCannotRead(t *testing.T) {
	const cut = "x'0005'" // a compressed frame with nothing after its length
	for _, tt := range []struct{ function, argument, want string }{
		{concludedTextFunction, "7", "not a stored frame"},
		{storedFormFunction, "7", "not a stored frame"},
		{plainFrameFunction, "7", "not a stored frame"},
		{concludedTextFunction, cut, "cannot be decoded to read whether its text concluded"},
		{plainFrameFunction, cut, "cannot be read back"},
	} {
		t.Run(tt.function+" of "+tt.argument, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			var answer any

			// Act
			err := d.sql.QueryRow(`SELECT ` + tt.function + `(` + tt.argument + `)`).Scan(&answer)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("%s(%s) = %v, %v; want a refusal saying %q", tt.function, tt.argument, answer, err, tt.want)
			}
		})
	}
}
