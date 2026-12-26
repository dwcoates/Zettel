package server

import (
	"context"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/procmetrics"
)

// HostMemory answers the host's memory pressure level (procmetrics.Kernel).
type HostMemory interface {
	MemoryPressure() (int, error)
}

// AdmitSparePage answers whether the host has the memory for a spare page, read
// now. Anything above the kernel's normal level refuses one: a spare is worth
// its memory only while nothing else wants it.
func (s *server) AdmitSparePage(
	_ context.Context,
	_ *connect.Request[zettelv1.AdmitSparePageRequest],
) (*connect.Response[zettelv1.AdmitSparePageResponse], error) {
	const rpc = "AdmitSparePage"
	level, err := s.deps.HostMemory.MemoryPressure()
	if err != nil {
		return nil, fail(s.log, rpc, err)
	}
	if level > procmetrics.MemoryPressureNormal {
		s.log.Info(rpc, "the host is short of memory, so Emacs makes no spare page now", dlog.Context{"pressure_level": level})
		return connect.NewResponse(&zettelv1.AdmitSparePageResponse{Answer: &zettelv1.AdmitSparePageResponse_MemoryShort{
			MemoryShort: &zettelv1.AdmitSparePageMemoryShort{PressureLevel: int32(level)},
		}}), nil
	}
	return connect.NewResponse(&zettelv1.AdmitSparePageResponse{Answer: &zettelv1.AdmitSparePageResponse_Admitted{
		Admitted: &zettelv1.AdmitSparePageAdmitted{},
	}}), nil
}
