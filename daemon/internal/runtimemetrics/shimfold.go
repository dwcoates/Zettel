package runtimemetrics

import (
	"errors"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"

	shimv1 "zettel/proto/shim/v1"
)

// FoldShimMeasurements folds one shim measurements frame for ws: the latency
// and traffic figures and the vendor spend are each judged on their own, and
// what of the admitted ones nothing has counted yet is added to the series
// (countledger.go). The off surface folds nothing.
func (s *Surface) FoldShimMeasurements(ws ids.WorkspaceID, m *shimv1.ShimMeasurements) {
	if s == nil {
		return
	}
	s.countMu.Lock()
	defer s.countMu.Unlock()
	if s.countClosed {
		s.log.Debug(Operation, "a shim's measurements arrived after the surface closed; they are left uncounted for the next daemon", dlog.Context{"workspace_id": string(ws)})
		return
	}
	latencies, spend := s.latencies.admit(ws, m), s.spend.admit(ws, m)
	if !latencies && !spend {
		return
	}
	admitted := &shimv1.ShimMeasurements{CountedSinceUnixMs: m.GetCountedSinceUnixMs(), ConfigDir: m.GetConfigDir()}
	if latencies {
		admitted.VendorTraffic, admitted.Latencies = m.GetVendorTraffic(), m.GetLatencies()
	}
	if spend {
		admitted.VendorSpend = m.GetVendorSpend()
	}
	growth, unreleased, err := s.counted.claim(ws, admitted)
	if unreleased != nil {
		s.log.Error(Operation, "a workspace's count lock could not be released", dlog.Context{"workspace_id": string(ws), "error": unreleased.Error()})
	}
	step := "count:" + string(ws)
	switch {
	case errors.Is(err, errLedgerHeld):
		s.log.Info(Operation, "another daemon is counting this workspace's figures; this frame is left to a later one", dlog.Context{"workspace_id": string(ws)})
		return
	case err != nil:
		if s.countCauses.Failed(step, err.Error()) {
			s.log.Error(Operation, "a shim's measurements could not be claimed; its figures are not folded until the count ledger works", dlog.Context{
				"workspace_id": string(ws), "counted_since_unix_ms": m.GetCountedSinceUnixMs(), "error": err.Error(),
			})
		}
		return
	}
	if s.countCauses.Succeeded(step) {
		s.log.Info(Operation, "a shim's measurements are claimed again", dlog.Context{"workspace_id": string(ws)})
	}
	s.latencies.add(ws, growth)
	s.spend.addGrowth(ws, growth)
}
