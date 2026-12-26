package server

import (
	"context"
	"errors"
	"fmt"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/restarttiming"
	"zettel/daemon/internal/runtimemetrics"
	"zettel/daemon/internal/workspace"
	"zettel/daemon/internal/wsm"

	"connectrpc.com/connect"

	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// LatencyRecorder is where ReportLatencies records what it accepts: the
// daemon's metrics surface (runtimemetrics.Surface), whose off value records
// nothing and says so.
type LatencyRecorder interface {
	// Enabled reports whether anything is recorded.
	Enabled() bool
	// ObserveLatency records one validated latency for ws.
	ObserveLatency(ws ids.WorkspaceID, kind runtimemetrics.LatencyKind, seconds float64)
	// ObserveEditorLatency records one validated editor-wide latency.
	ObserveEditorLatency(kind runtimemetrics.LatencyKind, seconds float64)
	// ObserveEditorStall records one validated editor stall by its culprit.
	ObserveEditorStall(kind runtimemetrics.LatencyKind, culprit runtimemetrics.StallCulprit, seconds float64)
	// ObservePageStall records one validated stall of ws's page by its culprit.
	ObservePageStall(ws ids.WorkspaceID, kind runtimemetrics.LatencyKind, culprit runtimemetrics.StallCulprit, seconds float64)
	// ObserveEditorMemory records one validated window of the editor's
	// collections and allocation.
	ObserveEditorMemory(m runtimemetrics.EditorMemory)
	// The editor's startup milestones are recorded as restarts.
	restarttiming.Recorder
}

// HostSleep answers how much of a span of the wall clock the host slept
// (hoststall.Monitor). An editor's one clock runs on through a sleep, so what
// it measured across one is mostly the sleep's.
type HostSleep interface {
	Slept(from, to time.Time) time.Duration
}

// longestMeasured is the longest span a sleep is looked for in, well past
// what the monitor remembers: a longer one is measured over its last year, so
// no reported duration overflows a time.Duration.
const longestMeasured = 365 * 24 * time.Hour

// sleptWithin answers how many of the SECONDS an editor measurement that
// ended at ENDEDATMS covers were the host's sleep, and 0 for one that does
// not say when it ended.
func (s *server) sleptWithin(seconds float64, endedAtMS *int64) float64 {
	if endedAtMS == nil {
		return 0
	}
	span := time.Duration(min(seconds, longestMeasured.Seconds()) * float64(time.Second))
	to := time.UnixMilli(*endedAtMS)
	return min(seconds, s.deps.HostSleep.Slept(to.Add(-span), to).Seconds())
}

// ReportLatencies records a client's finished interaction latencies, a page's
// attributed stalls, and the editor's startup milestones, editor-wide
// latencies, attributed stalls and memory windows, in the always-on metrics
// (endpoint_report_latencies.proto).
//
// THE BATCH IS ALL OR NOTHING ON A DEFECT, PER WORKSPACE ON A SCHEDULE. A
// malformed latency is InvalidArgument and a ref whose dir disagrees with the
// registry refuses the whole batch, because either is a client defect and a
// half-recorded batch would hide it. A workspace the registry no longer holds
// is an ordinary schedule (it closed while the report was in flight): its
// latencies and page stalls are dropped and counted, the rest recorded.
//
// THE HOST'S SLEEP IS NO LATENCY OF THE EDITOR'S. What an editor latency or a
// stall slept is taken out of it before it is recorded, and what is left
// under its kind's detection floor is not recorded at all. Each stall that
// slept is named in the answer, whatever else the answer says.
func (s *server) ReportLatencies(
	ctx context.Context,
	req *connect.Request[zettelv1.ReportLatenciesRequest],
) (*connect.Response[zettelv1.ReportLatenciesResponse], error) {
	const rpc = "ReportLatencies"
	kinds := make([]runtimemetrics.LatencyKind, len(req.Msg.GetLatencies()))
	for i, l := range req.Msg.GetLatencies() {
		field := fmt.Sprintf("latencies[%d]", i)
		if err := validateWorkspaceRef(field+".workspace", l.GetWorkspace()); err != nil {
			return nil, err
		}
		kind, err := runtimemetrics.ValidateReportedLatency(l)
		if err != nil {
			return nil, invalid(field, err.Error())
		}
		kinds[i] = kind
	}
	startups := make([]restarttiming.Observation, len(req.Msg.GetEditorStartup()))
	for i, m := range req.Msg.GetEditorStartup() {
		o, err := runtimemetrics.ValidateEditorStartup(m)
		if err != nil {
			return nil, invalid(fmt.Sprintf("editor_startup[%d]", i), err.Error())
		}
		startups[i] = o
	}
	editorKinds := make([]runtimemetrics.LatencyKind, len(req.Msg.GetEditorLatencies()))
	for i, l := range req.Msg.GetEditorLatencies() {
		kind, err := runtimemetrics.ValidateEditorLatency(l)
		if err != nil {
			return nil, invalid(fmt.Sprintf("editor_latencies[%d]", i), err.Error())
		}
		editorKinds[i] = kind
	}
	stallKinds := make([]runtimemetrics.LatencyKind, len(req.Msg.GetEditorStalls()))
	stallCulprits := make([]runtimemetrics.StallCulprit, len(req.Msg.GetEditorStalls()))
	for i, st := range req.Msg.GetEditorStalls() {
		kind, culprit, err := runtimemetrics.ValidateEditorStall(st)
		if err != nil {
			return nil, invalid(fmt.Sprintf("editor_stalls[%d]", i), err.Error())
		}
		stallKinds[i], stallCulprits[i] = kind, culprit
	}
	pageStallKinds := make([]runtimemetrics.LatencyKind, len(req.Msg.GetPageStalls()))
	pageStallCulprits := make([]runtimemetrics.StallCulprit, len(req.Msg.GetPageStalls()))
	for i, st := range req.Msg.GetPageStalls() {
		field := fmt.Sprintf("page_stalls[%d]", i)
		if err := validateWorkspaceRef(field+".workspace", st.GetWorkspace()); err != nil {
			return nil, err
		}
		kind, culprit, err := runtimemetrics.ValidatePageStall(st)
		if err != nil {
			return nil, invalid(field, err.Error())
		}
		pageStallKinds[i], pageStallCulprits[i] = kind, culprit
	}
	memory := make([]runtimemetrics.EditorMemory, len(req.Msg.GetEditorMemory()))
	for i, m := range req.Msg.GetEditorMemory() {
		window, err := runtimemetrics.ValidateEditorMemory(m)
		if err != nil {
			return nil, invalid(fmt.Sprintf("editor_memory[%d]", i), err.Error())
		}
		memory[i] = window
	}
	stallSlept := make([]float64, len(req.Msg.GetEditorStalls()))
	var sleptStalls []*zettelv1.ReportLatenciesSleptStall
	for i, st := range req.Msg.GetEditorStalls() {
		if stallSlept[i] = s.sleptWithin(st.GetSeconds(), st.EndedAtMs); stallSlept[i] > 0 {
			sleptStalls = append(sleptStalls, &zettelv1.ReportLatenciesSleptStall{EndedAtMs: st.GetEndedAtMs(), SleptSeconds: stallSlept[i]})
			s.log.Info(rpc, "the host slept through part of an editor stall; only the rest is recorded", dlog.Context{
				"ended_at_ms": st.GetEndedAtMs(), "seconds": st.GetSeconds(), "slept_seconds": stallSlept[i], "source": stallCulprits[i].Source,
			})
		}
	}
	resp := &zettelv1.ReportLatenciesResponse{}
	if !s.deps.Latencies.Enabled() {
		resp.Result = &zettelv1.ReportLatenciesResponse_Success{Success: &zettelv1.ReportLatenciesSuccess{
			Outcome:     &zettelv1.ReportLatenciesSuccess_MetricsOff{MetricsOff: &zettelv1.ReportLatenciesMetricsOff{}},
			SleptStalls: sleptStalls,
		}}
		return connect.NewResponse(resp), nil
	}

	refs := make([]*workspacev1.WorkspaceRef, 0, len(req.Msg.GetLatencies())+len(req.Msg.GetPageStalls()))
	for _, l := range req.Msg.GetLatencies() {
		refs = append(refs, l.GetWorkspace())
	}
	for _, st := range req.Msg.GetPageStalls() {
		refs = append(refs, st.GetWorkspace())
	}
	known := map[ids.WorkspaceID]bool{}
	for _, ref := range refs {
		id := ids.WorkspaceID(ref.GetId())
		if _, decided := known[id]; decided {
			continue
		}
		record, ended, err := s.registryHead(ctx, id)
		switch {
		case ended:
			s.log.Info(rpc, "refused a request that arrived while the daemon was shutting down", dlog.Context{dlog.KeyWorkspaceID: string(id)})
			return nil, connect.NewError(connect.CodeUnavailable, fmt.Errorf("%s: workspace %q: %w", rpc, id, errServingEnded))
		case errors.Is(err, wsm.ErrNotFound):
			known[id] = false
			continue
		case err != nil:
			return nil, fail(s.log, rpc, fmt.Errorf("read workspace %q: %w", id, err))
		}
		if dir := ref.GetDir(); dir != "" && dir != record.Dir {
			if cerr := s.refuse(s.log, rpc, resp, s.fill(refusal{
				Arm:    workspace.ArmWorkspaceRefMismatch,
				Reason: fmt.Sprintf("the ref for workspace %q names dir %q; the registry holds %q", id, dir, record.Dir),
				Fields: map[string]any{"workspace_id": string(id), "reported_dir": dir, "registry_dir": record.Dir},
			})); cerr != nil {
				return nil, cerr
			}
			return connect.NewResponse(resp), nil
		}
		known[id] = true
	}

	var recorded, dropped uint32
	for i, l := range req.Msg.GetLatencies() {
		id := ids.WorkspaceID(l.GetWorkspace().GetId())
		if !known[id] {
			dropped++
			continue
		}
		s.deps.Latencies.ObserveLatency(id, kinds[i], l.GetSeconds())
		recorded++
	}
	for i, st := range req.Msg.GetPageStalls() {
		id := ids.WorkspaceID(st.GetWorkspace().GetId())
		if !known[id] {
			dropped++
			continue
		}
		s.deps.Latencies.ObservePageStall(id, pageStallKinds[i], pageStallCulprits[i], st.GetSeconds())
		recorded++
	}
	// A MILESTONE NAMES NO WORKSPACE, so none is ever dropped.
	for _, o := range startups {
		s.deps.Latencies.ObserveRestart(o)
	}
	if len(startups) > 0 {
		s.log.Info(rpc, "recorded the editor's startup milestones", dlog.Context{"milestones": len(startups)})
	}
	// AN EDITOR LATENCY NAMES NO WORKSPACE either, so none is ever dropped.
	for i, l := range req.Msg.GetEditorLatencies() {
		slept := s.sleptWithin(l.GetSeconds(), l.EndedAtMs)
		if awake := l.GetSeconds() - slept; slept == 0 || editorKinds[i].RecordsAwake(awake) {
			s.deps.Latencies.ObserveEditorLatency(editorKinds[i], awake)
		}
	}
	for i, st := range req.Msg.GetEditorStalls() {
		if awake := st.GetSeconds() - stallSlept[i]; stallSlept[i] == 0 || stallKinds[i].RecordsAwake(awake) {
			s.deps.Latencies.ObserveEditorStall(stallKinds[i], stallCulprits[i], awake)
		}
	}
	for _, window := range memory {
		s.deps.Latencies.ObserveEditorMemory(window)
	}
	success := &zettelv1.ReportLatenciesSuccess{SleptStalls: sleptStalls}
	if dropped == 0 {
		success.Outcome = &zettelv1.ReportLatenciesSuccess_Recorded{Recorded: &zettelv1.ReportLatenciesRecorded{Recorded: recorded}}
	} else {
		s.log.Debug(rpc, "dropped latencies of workspaces the registry no longer holds", dlog.Context{"recorded": recorded, "dropped": dropped})
		success.Outcome = &zettelv1.ReportLatenciesSuccess_PartlyRecorded{PartlyRecorded: &zettelv1.ReportLatenciesPartlyRecorded{
			Recorded: recorded, DroppedUnknownWorkspace: dropped,
		}}
	}
	resp.Result = &zettelv1.ReportLatenciesResponse_Success{Success: success}
	return connect.NewResponse(resp), nil
}
