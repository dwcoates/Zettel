package db

import (
	"database/sql/driver"
	"fmt"
	"time"

	"modernc.org/sqlite"

	conversationv1 "zettel/proto/conversation/v1"
)

// rewriterules.go: what a rewrite of the database leaves behind, and what it
// stores in another form.

// retiredIndexes are the indexes schemaDDL once made and no statement uses. A
// database made before they were retired still holds them, until its first
// rewrite.
var retiredIndexes = []string{"entry_run_write_seq", "write_ledger_upsert_key"}

// reformedIndexes are the indexes a rewrite builds by another statement than the
// live file's, which keeps its own under the same name until then. Building the
// new one in place would read the whole table while a start waits for it.
//
// EVERY STATEMENT MUST BE ANSWERED BY EITHER, in this build and in the one a
// rollback returns to: an index changes which rows are read, never the answer.
var reformedIndexes = map[string]string{"entry_run_position": entryRunPositionDDL}

// ledgerTable is the one table a rewrite does not copy whole.
const ledgerTable = "write_ledger"

// lateResendAge is how old a ledger row must be before a rewrite may leave it
// behind.
//
// A SHIM OLDER THAN THE NUMBERED BATCHES sends a batch again when it lost the
// answer, and then the write's own ledger row may be all that stops the resend
// from landing over a newer write: a conclusion the file plane has since
// overtaken, or a beat of progress, whose id nothing remembers once another
// write displaces it. A day is far past any resend.
const lateResendAge = 24 * time.Hour

// concludedTextFunction is the SQL function that answers whether a stored frame
// is a response or a thinking block at its conclusion.
const concludedTextFunction = "zettel_concluded_text"

// storedFormFunction and plainFrameFunction are storedForm and plainFrame as SQL
// functions over a stored frame.
const (
	storedFormFunction = "zettel_stored_form"
	plainFrameFunction = "zettel_plain_frame"
)

// rewriteForms are the columns every rewrite stores in another form. An entry's
// frame gets the form the store writes it in now, so the rows from before frames
// were compressed are compressed here. What is no blob is no frame in either
// form and says only itself, so the comparison finds it to differ from a frame
// and names its row.
var rewriteForms = map[string]columnForm{
	"entry.frame": {written: storedFormFunction + "(%s)", read: "CASE typeof(%[1]s) WHEN 'blob' THEN " + plainFrameFunction + "(%[1]s) ELSE %[1]s END"},
}

func init() {
	sqlite.MustRegisterDeterministicScalarFunction(concludedTextFunction, 1, concludedText)
	sqlite.MustRegisterDeterministicScalarFunction(storedFormFunction, 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		frame, err := frameArgument(storedFormFunction, args)
		if err != nil {
			return nil, err
		}
		return storedForm(frame), nil
	})
	sqlite.MustRegisterDeterministicScalarFunction(plainFrameFunction, 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		frame, err := frameArgument(plainFrameFunction, args)
		if err != nil {
			return nil, err
		}
		plain, err := plainFrame(frame)
		if err != nil {
			return nil, fmt.Errorf("a stored frame cannot be read back: %w", err)
		}
		return plain, nil
	})
}

// frameArgument is the one argument of FUNCTION, a stored frame.
func frameArgument(function string, args []driver.Value) ([]byte, error) {
	frame, ok := args[0].([]byte)
	if !ok {
		return nil, fmt.Errorf("%s was given a %T, not a stored frame", function, args[0])
	}
	return frame, nil
}

// concludedText is concludedTextFunction's body. A frame that cannot be decoded
// fails the statement: the store wrote it, and what cannot be read is never
// left behind.
func concludedText(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
	frame, err := frameArgument(concludedTextFunction, args)
	if err != nil {
		return nil, err
	}
	entry, err := readStoredFrame(frame)
	if err != nil {
		return nil, fmt.Errorf("a stored frame cannot be decoded to read whether its text concluded: %w", err)
	}
	activity := pageLineActivity(entry.GetAgentUpdate().GetServeableFrame())
	switch activity.GetItem().(type) {
	case *conversationv1.AgentActivity_Response, *conversationv1.AgentActivity_Thinking:
		if activityIsSettled(activity) {
			return int64(1), nil
		}
	}
	return int64(0), nil
}

// ledgerLeftBehind is the condition under which the ledger row aliased `l` is
// not copied, judged against the entries of SCHEMA. FRAME is how that schema's
// frame column is read, over the alias `e`.
//
// ONLY A ROW WITH NO SOURCE FILE, OLDER THAN lateResendAge. A row with a source is
// the file plane's, which absorbedSQL asks the ledger alone about, and the sweep
// removes it in time. Of the others, one of two things has to hold:
//
//   - A STREAM-PLANE ENTRY NAMES THE ID: absorbedSQL answers from the entry.
//   - THE ROW'S TEXT CONCLUDED: a late write lands and the conclusion is said
//     again after it (concludedAfter), so its id guards nothing. The frame
//     decides, not the row's kind: a row the file plane retired since keeps the
//     frame it last served, so a retirement during the copy changes no answer.
//     A conclusion that is undone during the copy ends the rewrite
//     (errConclusionUndone).
func ledgerLeftBehind(schema, frame string, cutoffMs int64) string {
	return fmt.Sprintf(`(l.source_file_id IS NULL AND l.applied_at_ms < %[3]d AND (
    EXISTS (SELECT 1 FROM %[1]s.entry e WHERE e.write_id = l.write_id AND e.plane = %[2]d)
    OR EXISTS (SELECT 1 FROM %[1]s.entry e WHERE e.upsert_key = l.upsert_key AND %[4]s(%[5]s))))`,
		schema, planeStream, cutoffMs, concludedTextFunction, frame)
}
