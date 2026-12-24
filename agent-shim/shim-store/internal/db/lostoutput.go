package db

import (
	"google.golang.org/protobuf/proto"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/shim-store/internal/logging"
)

// lostoutput.go — a shell run's true ending keeps the output its LOST terminal
// carried.
//
// THE ENDING OFTEN COMES FROM A PRODUCER THAT SAW NO OUTPUT. A run is concluded
// LOST by the reader of its spool, with what the spool had said. What ends it
// later is a task notification or a stop, and by then the spool may be gone and
// its reader with it; the shim never reads one at all. Such an ending states
// `not_observed`, and superseding the LOST terminal whole threw away the output
// that the row held. The producer cannot restate what it never saw, so the store
// does, the way a call's not-offered fact is kept (notoffered.go).
//
// ONLY OVER LOST. An ending that rests on evidence is replaced by nothing but a
// terminator read off the spool, which carries the whole output itself.

// unobservedOutput answers the output of a terminal shell frame that ran and says
// it saw none, nil for every other frame.
func unobservedOutput(bash *conversationv1.AgentBash) *conversationv1.AgentBashOutput {
	output := bash.GetSuccess().GetCompleted().GetOutput()
	if output == nil {
		output = bash.GetSuccess().GetInterrupted().GetOutput()
	}
	if output.GetNotObserved() == nil {
		return nil
	}
	return output
}

// seenBeforeLost is a copy of OUTPUT, a LOST terminal's, as another ending may
// state it. A reader calls what it read `whole` when it cut nothing, but the run
// may have said more after it was lost from sight, so the copy leaves the extent
// unset. A `partial` stays: that some was cut is true whatever came after.
func seenBeforeLost(output *conversationv1.AgentBashOutput) *conversationv1.AgentBashOutput {
	seen := proto.CloneOf(output)
	if text := seen.GetText(); text.GetWhole() != nil {
		text.Extent = nil
	}
	return seen
}

// carryLostOutput gives R, a shell run's ending that saw no output, the output of
// the LOST terminal PRIOR holds, and re-serializes R's frame when it did.
func (d *DB) carryLostOutput(fields logging.Fields, r *routed, prior *storedRow) error {
	if prior == nil || r.kind != kindBash || prior.kind != kindBash {
		return nil
	}
	output := unobservedOutput(r.bashRow.GetFrame())
	if output == nil {
		return nil
	}
	stored := &storev1.StoreEntry{}
	if err := proto.Unmarshal(prior.frame, stored); err != nil {
		return storagef(err, "the stored frame of bash row %q cannot be decoded to keep the output its LOST terminal carries", r.upsertKey)
	}
	lost := stored.GetAgentUpdate().GetBash().GetFrame()
	kept := lost.GetSuccess().GetInterrupted().GetOutput()
	if !bashIsLost(lost) || kept.GetForm() == nil || kept.GetNotObserved() != nil {
		return nil
	}
	output.Form = seenBeforeLost(kept).GetForm()
	frame, err := proto.Marshal(r.entry)
	if err != nil {
		return storagef(err, "re-serializing bash row %q with the output of the LOST terminal it replaces", r.upsertKey)
	}
	r.frame = frame
	d.log.LogVerbose(fields, "the run's ending saw no output and keeps what the LOST terminal it replaces carried entries_index={entries_index}", logging.Values{"entries_index": r.index})
	return nil
}
