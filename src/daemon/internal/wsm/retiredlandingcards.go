package wsm

import (
	"context"
	"database/sql"
	"fmt"

	frontendv1 "zettel/proto/frontend/v1"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/mergerecord"
	"zettel/daemon/internal/vocab"
)

// THE STORED LANDINGS ARE READ AS MERGE BUBBLES. A merge queue lead's gate
// attempts and its deploy's hot reload were each a bubble of their own,
// `fix_gate` (13) and `hot_reload` (14), then the tabs of one `landing` (15)
// (owner ruling, 2026-12-25), and a landing is a merge bubble now:
// FeedTurnActivity reserves all three.
//
// A STORED LANDING IS CARRIED AS IT IS READ, NEVER REWRITTEN: the store keeps
// each gate's output and each reload, which the bubble's steps say were not
// recorded. The two older cards are carried into the landing's stored form in the
// background once no build from before layout 274 can read the file (alone.go,
// rowmove.go).

// landingLayout is the first layout whose builds draw a landing.
const landingLayout = 274

// The retired activity units this step carries.
const (
	retiredFixGateTag   protowire.Number = 13 // FeedTurnActivity.fix_gate
	retiredHotReloadTag protowire.Number = 14 // FeedTurnActivity.hot_reload
	retiredLandingTag   protowire.Number = 15 // FeedTurnActivity.landing
)

// MoveRetiredLandingCards carries every stored gate and hot-reload card into a
// landing. Every other row is left byte for byte. It is asked for once this
// handle's daemon is alone on the file (Alone), and does nothing when an
// earlier start finished it.
func (s *store) MoveRetiredLandingCards(ctx context.Context) error {
	return s.moveDurableRows(ctx, "daemon.wsm.move_retired_landing_cards", landingLayout, moveLandingCardRow)
}

// moveLandingCardRow is what the move does to one stored row: carries a
// retired card, which writes nothing beside the row, and leaves every other.
func moveLandingCardRow(_ durableRowKey, raw []byte) (rowMove, error) {
	row, changed, err := CarryRetiredLandingCard(raw)
	if err != nil || !changed {
		return rowMove{}, err
	}
	return rowMove{changed: true, row: row, size: len(row), beside: func(context.Context, *sql.Tx) error { return nil }}, nil
}

// CarryRetiredLandingCard re-encodes one stored frontend.v1.FeedRow carrying a
// retired gate or hot-reload card as a stored landing of that one tab, and
// reports whether it did. Every other row is answered as it is. A card beside another
// unit, or one that does not decode, is an error: no build wrote either.
func CarryRetiredLandingCard(raw []byte) ([]byte, bool, error) {
	return editFeedRow(raw, func(row *frontendv1.FeedRow) (bool, error) {
		act := row.GetActivity()
		if act == nil {
			return false, nil
		}
		carry := func(num protowire.Number, card proto.Message, of func() *frontendv1.FeedLanding) (bool, error) {
			return carryUnknown(act.ProtoReflect(), num, act.GetUnit() != nil, func(v []byte) error {
				if err := proto.Unmarshal(v, card); err != nil {
					return fmt.Errorf("a retired %s does not decode: %w", card.ProtoReflect().Descriptor().FullName(), err)
				}
				landing, err := proto.Marshal(of())
				if err != nil {
					return fmt.Errorf("a landing does not encode: %w", err)
				}
				msg := act.ProtoReflect()
				msg.SetUnknown(protowire.AppendBytes(protowire.AppendTag(msg.GetUnknown(), retiredLandingTag, protowire.BytesType), landing))
				return nil
			})
		}
		gate, reload := &frontendv1.FeedFixGate{}, &frontendv1.FeedHotReload{}
		if changed, err := carry(retiredFixGateTag, gate, func() *frontendv1.FeedLanding { return ofRetiredGate(gate) }); err != nil || changed {
			return changed, err
		}
		return carry(retiredHotReloadTag, reload, func() *frontendv1.FeedLanding { return ofRetiredReload(reload) })
	})
}

// ofRetiredGate is a stored gate attempt as a landing of that one tab.
func ofRetiredGate(gate *frontendv1.FeedFixGate) *frontendv1.FeedLanding {
	l := &frontendv1.FeedLanding{Tabs: []*frontendv1.FeedLandingTab{{
		Id:    &frontendv1.FeedLandingTabId{Value: fmt.Sprintf("testing-%d", gate.GetHead().GetAttempt())},
		Phase: &frontendv1.FeedLandingTab_Testing{Testing: gate}}}}
	if settled := gate.GetSettled(); settled != nil {
		l.State = &frontendv1.FeedLanding_Settled{Settled: settled}
	} else {
		l.State = &frontendv1.FeedLanding_Live{Live: gate.GetLive()}
	}
	return l
}

// ofRetiredReload is a stored hot reload as a landing of that one tab.
func ofRetiredReload(reload *frontendv1.FeedHotReload) *frontendv1.FeedLanding {
	l := &frontendv1.FeedLanding{}
	started := reload.GetLive().GetStartedAtMs()
	if settled := reload.GetSettled(); settled != nil {
		started = settled.GetStartedAtMs()
		l.State = &frontendv1.FeedLanding_Settled{Settled: settled}
	} else {
		l.State = &frontendv1.FeedLanding_Live{Live: reload.GetLive()}
	}
	l.Tabs = []*frontendv1.FeedLandingTab{{
		Id:    &frontendv1.FeedLandingTabId{Value: fmt.Sprintf("reloading-%d", started)},
		Phase: &frontendv1.FeedLandingTab_Reloading{Reloading: reload}}}
	return l
}

// summaryLandingMoved ends a stored landing that was live: what draws it now
// draws a merge bubble of its own.
const summaryLandingMoved = "this landing went on in another bubble"

// CarryRetiredLanding re-encodes one stored frontend.v1.FeedRow carrying a
// retired landing as the merge bubble of its steps, and reports whether it did.
// Every other row is answered as it is. A landing beside another unit, or one that
// does not decode, is an error: no build wrote either.
func CarryRetiredLanding(raw []byte) ([]byte, bool, error) {
	return editFeedRow(raw, func(row *frontendv1.FeedRow) (bool, error) {
		act := row.GetActivity()
		if act == nil {
			return false, nil
		}
		return carryUnknown(act.ProtoReflect(), retiredLandingTag, act.GetUnit() != nil, func(v []byte) error {
			landing := &frontendv1.FeedLanding{}
			if err := proto.Unmarshal(v, landing); err != nil {
				return fmt.Errorf("a retired landing does not decode: %w", err)
			}
			ref, err := feedid.Decode(row.GetId())
			if err != nil {
				return fmt.Errorf("a retired landing's row names no address: %w", err)
			}
			act.Unit = &frontendv1.FeedTurnActivity_Merge{Merge: landingBubble(ref, landing)}
			return nil
		})
	})
}

// landingBubble is stored landing L, at row REF, as a merge bubble: its record is
// read off the phases it stored, and nothing it did not store is added.
func landingBubble(ref feedid.Ref, l *frontendv1.FeedLanding) *frontendv1.FeedMerge {
	started := l.GetLive().GetStartedAtMs()
	if settled := l.GetSettled(); settled != nil {
		started = settled.GetStartedAtMs()
	}
	h := mergerecord.History{}
	h = h.With(h.Join(mergerecord.Member{Workspace: string(ref.WS), Name: "merge queue lead", QueuedMS: started}, started))
	last := started
	enter := func(step mergerecord.Step, at int64) { h, last = h.With(h.Enter(step, "", at)), at }
	for _, tab := range l.GetTabs() {
		if reload := tab.GetReloading(); reload != nil {
			enter(mergerecord.StepDeploying, max(last, reload.GetLive().GetStartedAtMs(), reload.GetSettled().GetStartedAtMs()))
			continue
		}
		gate := tab.GetTesting()
		settled := gate.GetSettled()
		if settled == nil {
			enter(mergerecord.StepTestRun, max(last, gate.GetLive().GetStartedAtMs()))
			continue
		}
		enter(mergerecord.StepTestRun, max(last, settled.GetStartedAtMs()))
		outcome, next := mergerecord.OutcomePassed, mergerecord.StepCommitting
		if settled.GetFailed() != nil {
			outcome, next = mergerecord.OutcomeFailed, mergerecord.StepFixing
		}
		h = h.With(h.Came(outcome, settled.GetEndedAtMs()))
		if tab != l.GetTabs()[len(l.GetTabs())-1] || l.GetSettled() == nil {
			enter(next, settled.GetEndedAtMs())
		}
	}
	merge := &frontendv1.FeedMerge{Head: &frontendv1.FeedMergeHead{
		Glyph:      &frontendv1.FeedMergeGlyph{Icon: vocab.MergeHeadGlyph},
		BranchLine: &frontendv1.FeedMergeBranchLine{Source: &frontendv1.FeedMergeBranchLineSource{Text: "merge queue lead"}},
		Runtime:    &frontendv1.FeedMergeRuntime{StartedAtMs: started},
	}}
	ended := l.GetSettled().GetEndedAtMs()
	switch {
	case l.GetSettled() == nil:
		ended = last
		h = h.With(h.End(mergerecord.ResultAbandoned, ended))
		merge.Result = &frontendv1.FeedMerge_Error{Error: &frontendv1.FeedMergeError{EndedAtMs: ended,
			Reason: &frontendv1.FeedMergeError_Abandoned{Abandoned: &frontendv1.FeedMergeAbandoned{Summary: summaryLandingMoved}}}}
	case l.GetSettled().GetFailed() != nil:
		h = h.With(h.End(mergerecord.ResultFailed, ended))
		merge.Result = &frontendv1.FeedMerge_Error{Error: &frontendv1.FeedMergeError{EndedAtMs: ended,
			Reason: &frontendv1.FeedMergeError_Failed{Failed: &frontendv1.FeedMergeFailed{Summary: l.GetSettled().GetFailed().GetSummary()}}}}
	default:
		h = h.With(h.End(mergerecord.ResultMerged, ended))
		merge.Result = &frontendv1.FeedMerge_Success{Success: &frontendv1.FeedMergeSuccess{EndedAtMs: ended}}
	}
	merge.Head.Record = mergerecord.Project("stored-"+ref.Row.ID, h)
	return merge
}
