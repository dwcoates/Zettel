package db

import (
	"google.golang.org/protobuf/proto"

	"zettel/shim-store/internal/logging"
)

// settledguard.go — a concluded unit is never left reopened by a late write.
//
// A UNIT MOVES ONE WAY: it starts, may report progress, concludes, and may
// carry a consequence after its conclusion (an edit's IDE diagnostics). The two
// planes write the same unit under one upsert key, each when it can, so their
// copies arrive in whatever order their writers flush. On 2026-10-16 the
// sidecar stored a skill's loaded document, and the shim's copy of the skill's
// START, queued behind a slow batch, landed 128ms later and superseded the row
// whole: the loaded card went back to loading and never loaded again
// (TestSkillInvocation).
//
// THE LATE WRITE STILL LANDS, AND THE CONCLUSION IS SAID AGAIN AFTER IT. The
// late write carries facts the conclusion may not (a push's message lives only
// on its start, and the footer raises its line from it), so it is delivered to
// every reader as written. The store then re-lands the stored conclusion, with
// the late write's turn and place (as carryStoredStamps merged them), so every
// reader sees the unit's lifecycle in order and the row ends concluded.

// settleStart fits a block's start to the row it lands on, and reports true
// when it must do nothing at all.
//
// A START THAT CARRIES TEXT IS A RESTATEMENT, never news of a block that has
// begun, so over a closed row it is dropped rather than followed by the
// conclusion again as an empty one is (concludedAfter): the reader would draw
// the block open for a moment, with the text, and close it.
//
// A START NEVER SHORTENS THE ROW'S TEXT. Both texts are beginnings of one, so
// the longer is the truer, and a start that says less takes the row's.
func (d *DB) settleStart(fields logging.Fields, r *routed, prior *storedRow) (bool, error) {
	if prior == nil || r.kind != kindPageLine || prior.kind != kindPageLine {
		return false, nil
	}
	incoming, ok := lineBlockFrame(r.pageLine)
	if !ok || incoming.says != saysStart {
		return false, nil
	}
	stored, err := readStoredFrame(prior.frame)
	if err != nil {
		return false, storagef(err, "the stored frame of row %q cannot be decoded to read where its block stands", r.upsertKey)
	}
	standing, ok := lineBlockFrame(stored.GetAgentUpdate().GetServeableFrame())
	switch {
	case !ok:
		return false, nil
	case standing.says == saysClosed:
		return incoming.text != "", nil
	case standing.says != saysStart || len(standing.text) <= len(incoming.text):
		return false, nil
	}
	setStartText(r.pageLine, standing.text)
	frame, err := proto.Marshal(r.entry)
	if err != nil {
		return false, storagef(err, "re-serializing row %q with the text it holds", r.upsertKey)
	}
	r.frame = frame
	d.log.LogVerbose(fields, "a start says less of its block than the row does; the row keeps its text start_bytes={start_bytes} row_bytes={row_bytes} entries_index={entries_index}",
		logging.Values{"start_bytes": len(incoming.text), "row_bytes": len(standing.text), "entries_index": r.index})
	return false, nil
}

// concludedAfter answers the stored conclusion to re-land after R, when R is a
// page-line activity that neither concludes its unit nor follows its
// conclusion and PRIOR, the row R supersedes, holds the unit concluded (or a
// consequence after it). It answers nil otherwise.
func (d *DB) concludedAfter(fields logging.Fields, r routed, prior *storedRow) (*routed, error) {
	if prior == nil || r.kind != kindPageLine || prior.kind != kindPageLine {
		return nil, nil
	}
	incoming := pageLineActivity(r.pageLine)
	// A CONSEQUENCE FOLLOWS THE TERMINAL BY DESIGN (an edit's IDE
	// diagnostics), so it is the unit's next word, never a reopening.
	if incoming == nil || activityIsSettled(incoming) {
		return nil, nil
	}
	stored, err := readStoredFrame(prior.frame)
	if err != nil {
		return nil, storagef(err, "the stored frame of row %q cannot be decoded to read whether its unit concluded", r.upsertKey)
	}
	line := stored.GetAgentUpdate().GetServeableFrame()
	settled := pageLineActivity(line)
	if settled == nil || !activityIsSettled(settled) {
		return nil, nil
	}
	stored.Turn = r.entry.GetTurn()
	stored.Place = r.entry.GetPlace()
	// The late write may be the one plane that knew its call was to a tool
	// the session does not offer (notoffered.go); the conclusion says it too.
	if unmodeledNotOffered(incoming) {
		markNotOffered(settled)
	}
	frame, err := proto.Marshal(stored)
	if err != nil {
		return nil, storagef(err, "re-serializing row %q with its stored conclusion", r.upsertKey)
	}
	again := r
	again.entry = stored
	again.pageLine = line
	again.frame = frame
	again.plane = prior.plane
	again.writeID = stored.GetWriteId()
	d.log.LogVerbose(fields, "a write that does not conclude its unit reached a row holding the conclusion; the write lands and the conclusion is re-landed after it entries_index={entries_index}", logging.Values{"entries_index": r.index})
	return &again, nil
}
