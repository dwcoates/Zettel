// Package settlementtest answers GetRunSettlements for the suites' fake stores
// the way the store does.
package settlementtest

import (
	storev1 "zettel/proto/store/v1"
)

// EndedAtMs is the instant every settlement EndedBy answers carries.
const EndedAtMs = 1

// OnEvidence is a run the record holds as ended at ms on evidence.
func OnEvidence(run string, ms int64) *storev1.RunSettlement {
	return &storev1.RunSettlement{RunId: run, EndedAtMs: ms, Ending: &storev1.RunSettlement_OnEvidence{OnEvidence: &storev1.RunSettlementOnEvidence{}}}
}

// Ended is the settlement of every run the entries end, as a store that took
// them in this order holds it: the last terminal stands, and an entry whose write
// id landed before is absorbed.
func Ended(entries []*storev1.StoreEntry) map[string]*storev1.RunSettlement {
	landed := map[string]bool{}
	settlements := map[string]*storev1.RunSettlement{}
	for _, entry := range entries {
		if id := entry.GetWriteId(); id != "" {
			if landed[id] {
				continue
			}
			landed[id] = true
		}
		if settlement, ends := EndedBy(entry); ends {
			settlements[settlement.GetRunId()] = settlement
		}
	}
	return settlements
}

// EndedBy is the settlement of the run an entry ENDS, the way the store's
// detached_work row is ended: a detached shell's terminal bash frame, or a spawn
// activity that settled (a backgrounded subagent's settle, whose activity id is
// the run). It answers false for an entry that ends none.
func EndedBy(entry *storev1.StoreEntry) (*storev1.RunSettlement, bool) {
	if bash := entry.GetAgentUpdate().GetBash(); bash != nil {
		if bash.GetFrame().GetSuccess() == nil && bash.GetFrame().GetFailure() == nil {
			return nil, false
		}
		return ended(bash.GetRun().GetValue(), bash.GetFrame().GetSuccess().GetInterrupted().GetLost() != nil), true
	}
	activity := entry.GetAgentUpdate().GetServeableFrame().GetAgentItem().GetAgentFrame().GetUpdate().GetActivity()
	subagent := activity.GetSubagent()
	if subagent.GetSuccess() == nil && subagent.GetFailure() == nil {
		return nil, false
	}
	return ended(activity.GetActivityId().GetValue(), subagent.GetFailure().GetLost() != nil), true
}

func ended(run string, lost bool) *storev1.RunSettlement {
	settlement := OnEvidence(run, EndedAtMs)
	if lost {
		settlement.Ending = &storev1.RunSettlement_Lost{Lost: &storev1.RunSettlementLost{}}
	}
	return settlement
}
