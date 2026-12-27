package footer

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"zettel/daemon/internal/sessionapi"
	"zettel/logging/logsite"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/shared/dlog"
	"zettel/shared/ids"
	"zettel/shared/inflight"
)

// THE OPEN TURN'S ACCOUNTING OUTLIVES THE DAEMON. A handover or a restart
// while a turn runs hands the turn to a daemon that watched none of it, and
// the accounting it would build from there on is a part of the turn's (a
// 33-minute turn's cell drew 246.2k of its 1,010,642 after a handover,
// 2026-12-26). Two durable records make it whole:
//
//   - THE CONVERSATION'S RECORD states every usage stamp of the turn, on the
//     book of the agent that made it, so the successor reads the turn back
//     from the store (backfillTurnUsage). Nothing of it is copied anywhere
//     else.
//   - THE TURN RECORD, kept in the daemon's state (TurnRecords), states what
//     the conversation's record does not: the context baseline, the
//     expensive-turn alarm, the first-token latency, the agents whose books
//     the turn spends on, and the spend a detached agent brought into the
//     turn from before it.
//
// NOTHING IS COUNTED TWICE: usage is keyed by unit and replaced, never added,
// so a unit restored, read back and then watched live counts once.

// TurnRecords keeps each workspace's turn record durable. The daemon's state
// client satisfies it.
type TurnRecords interface {
	// FooterTurnRecord answers ws's record, empty when none was kept.
	FooterTurnRecord(ctx context.Context, ws ids.WorkspaceID) (string, error)
	// SetFooterTurnRecord keeps record as ws's.
	SetFooterTurnRecord(ctx context.Context, ws ids.WorkspaceID, record string) error
}

// TurnHistory reads one page of one agent's history out of the conversation's
// record (a nil target is the main agent): the newest page when after is nil,
// otherwise the page before it.
type TurnHistory interface {
	ReadHistory(ctx context.Context, ws ids.WorkspaceID, target *conversationv1.AgentId, after *conversationv1.HistoryPointer) (*conversationv1.HistoryPage, error)
}

// WithTurnRecords sets where the open turn's record is kept; nil keeps none.
func WithTurnRecords(records TurnRecords) Option {
	return func(o *options) { o.turnRecords = records }
}

// WithTurnHistory sets what the turn's usage is read back from at attach; nil
// reads nothing back.
func WithTurnHistory(history TurnHistory) Option {
	return func(o *options) { o.turnHistory = history }
}

// turnStoreBound bounds one read or write of the turn record and one page of
// history read at attach. Each is one local call (a row of the state database,
// or a page the shim answers off the store in milliseconds), sized like the
// feed's historyKickBound and boot.DefaultAdoptBound; an overrun is ERROR.
const turnStoreBound = 10 * time.Second

// turnRecord is one workspace's open turn as the state database keeps it.
type turnRecord struct {
	Turn    string        `json:"turn"`
	Context turnContext   `json:"context"`
	Agents  []turnAgent   `json:"agents,omitempty"`
	Carried []carriedUnit `json:"carried,omitempty"`
	// FirstTokenNs is the turn's first-token latency, absent until measured.
	FirstTokenNs *int64 `json:"first_token_ns,omitempty"`
	// AlarmLine is the tripped alarm's sentence, empty while it has not.
	AlarmLine string `json:"alarm_line,omitempty"`
}

// turnContext is the context growth's readings.
type turnContext struct {
	Held     *int64 `json:"held,omitempty"`
	Baseline *int64 `json:"baseline,omitempty"`
	SinceCut bool   `json:"since_cut,omitempty"`
}

// turnAgent is one agent other than the main one that the turn spends on, in
// the panel's order.
type turnAgent struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// carriedUnit is one unit a detached agent brought into the turn from before it.
type carriedUnit struct {
	Unit  string          `json:"unit"`
	Agent string          `json:"agent"`
	Usage json.RawMessage `json:"usage"`
}

// turnAgents lists the agents other than the main one that the accounting
// spends on or that run detached now, in the panel's order.
func (s *wsState) turnAgents() []turnAgent {
	labels := map[string]string{}
	order := map[string]int{}
	for key, g := range s.tok.groups {
		if key != mainGroup {
			labels[key], order[key] = g.label, g.order
		}
	}
	for id := range liveDetachedAgents(s) {
		if _, listed := labels[id]; listed {
			continue
		}
		label := subagentLabel(nil)
		if row := s.subagentRow(id); row != nil {
			label = subagentUsageLabel(row)
		}
		labels[id], order[id] = label, s.tok.nextGroup
	}
	ids := make([]string, 0, len(labels))
	for id := range labels {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if order[ids[i]] != order[ids[j]] {
			return order[ids[i]] < order[ids[j]]
		}
		return ids[i] < ids[j]
	})
	out := make([]turnAgent, 0, len(ids))
	for _, id := range ids {
		out = append(out, turnAgent{ID: id, Label: labels[id]})
	}
	return out
}

// turnRecordKey states everything the record holds, cheaply, so a change that
// moved none of it writes nothing.
func (s *wsState) turnRecordKey() string {
	t := &s.tok
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%d|%t|%d|%t|%t|%t|%q|%d|%d",
		s.turn.ID, t.ctx.held, t.ctx.heldKnown, t.ctx.baseline, t.ctx.baselineKnown, t.ctx.sinceCut,
		t.firstToken != nil, t.alarmLine, len(t.carried), t.carriedRevision)
	for _, agent := range s.turnAgents() {
		fmt.Fprintf(&b, "|%q %q", agent.ID, agent.Label)
	}
	return b.String()
}

// noteTurnRecord marks the open turn's record owed a write when this change
// moved it. Called under the resolver's lock.
func (r *resolver) noteTurnRecord(s *wsState) bool {
	if r.opts.turnRecords == nil || s.turn == nil {
		return false
	}
	key := s.turnRecordKey()
	if key == s.recordKey {
		return false
	}
	s.recordKey = key
	return true
}

// encodeTurnRecord renders the open turn's record.
func (s *wsState) encodeTurnRecord() (string, error) {
	t := &s.tok
	record := turnRecord{
		Turn:      string(s.turn.ID),
		Context:   turnContext{SinceCut: t.ctx.sinceCut},
		Agents:    s.turnAgents(),
		AlarmLine: t.alarmLine,
	}
	if t.ctx.heldKnown {
		held := t.ctx.held
		record.Context.Held = &held
	}
	if t.ctx.baselineKnown {
		baseline := t.ctx.baseline
		record.Context.Baseline = &baseline
	}
	if t.firstToken != nil {
		ns := int64(*t.firstToken)
		record.FirstTokenNs = &ns
	}
	units := make([]string, 0, len(t.carried))
	for unit := range t.carried {
		units = append(units, unit)
	}
	sort.Strings(units)
	for _, unit := range units {
		usage, err := protojson.Marshal(t.usage[unit])
		if err != nil {
			return "", fmt.Errorf("encode unit %s's usage: %w", unit, err)
		}
		record.Carried = append(record.Carried, carriedUnit{Unit: unit, Agent: t.unitAgent[unit], Usage: usage})
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// persistTurnRecord writes ws's open turn record as it now stands. Writes are
// serialized and each takes the state at its own turn, so a later write never
// carries an earlier state.
func (r *resolver) persistTurnRecord(ws ids.WorkspaceID) {
	r.recordMu.Lock()
	defer r.recordMu.Unlock()
	record, turn, ok, err := r.snapshotTurnRecord(ws)
	if !ok {
		return
	}
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), turnStoreBound)
		defer cancel()
		err = r.opts.turnRecords.SetFooterTurnRecord(ctx, ws, record)
	}
	if err != nil {
		r.log.Global().Error("daemon.footer.turn_record_persist",
			"could not keep the open turn's record durable; a daemon that takes the turn over draws it from what was last kept",
			dlog.Context{dlog.KeyWorkspaceID: string(ws), "turn_id": turn, "bound": turnStoreBound.String(), "cause": err.Error()})
	}
}

// snapshotTurnRecord encodes ws's record under the lock; ok is false once no
// turn is open, whose record nothing restores.
func (r *resolver) snapshotTurnRecord(ws ids.WorkspaceID) (record, turn string, ok bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, held := r.states[ws]
	if !held || s.turn == nil {
		return "", "", false, nil
	}
	record, err = s.encodeTurnRecord()
	return record, string(s.turn.ID), true, err
}

// loadTurnRecord answers the record kept for TURN, nil when the state holds
// none for it or cannot be read. Called off the resolver's lock.
func (r *resolver) loadTurnRecord(ws ids.WorkspaceID, turn ids.TurnID) *turnRecord {
	if r.opts.turnRecords == nil {
		return nil
	}
	log := r.log.Global()
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "turn_id": string(turn)}
	ctx, cancel := context.WithTimeout(context.Background(), turnStoreBound)
	defer cancel()
	raw, err := r.opts.turnRecords.FooterTurnRecord(ctx, ws)
	if err == nil && raw == "" {
		log.Info("daemon.footer.turn_record_absent", "no record was kept for the turn found running; it is read back from its conversation alone", fields)
		return nil
	}
	var record turnRecord
	if err == nil {
		err = json.Unmarshal([]byte(raw), &record)
	}
	if err != nil {
		log.Error("daemon.footer.turn_record_load",
			"could not read the running turn's record; its context baseline and alarm start over",
			dlog.Merge(fields, dlog.Context{"bound": turnStoreBound.String(), "cause": err.Error()}))
		return nil
	}
	if record.Turn != string(turn) {
		log.Info("daemon.footer.turn_record_of_another_turn", "the kept record is an earlier turn's; the running turn is read back from its conversation alone",
			dlog.Merge(fields, dlog.Context{"recorded_turn_id": record.Turn}))
		return nil
	}
	return &record
}

// restoreTurnRecord stands what the record states on the turn just installed.
func (r *resolver) restoreTurnRecord(ws ids.WorkspaceID, s *wsState, record *turnRecord) {
	t := &s.tok
	for _, agent := range record.Agents {
		if _, listed := t.groups[agent.ID]; !listed {
			t.groups[agent.ID] = &tokenGroup{label: agent.Label, order: t.nextGroup}
			t.nextGroup++
		}
	}
	for _, unit := range record.Carried {
		usage := &conversationv1.TokenUsage{}
		if err := protojson.Unmarshal(unit.Usage, usage); err != nil {
			r.logOf(ws, s).Error("daemon.footer.turn_record_load", "a carried unit's usage in the turn record cannot be read; it is left out",
				dlog.Context{"turn_id": record.Turn, "unit": unit.Unit, "cause": err.Error()})
			continue
		}
		t.usage[unit.Unit] = usage
		t.unitAgent[unit.Unit] = unit.Agent
		t.unitGroup[unit.Unit] = unit.Agent
		t.carried[unit.Unit] = struct{}{}
	}
	c := &t.ctx
	c.sinceCut = record.Context.SinceCut
	if record.Context.Baseline != nil {
		c.baseline, c.baselineKnown = *record.Context.Baseline, true
	}
	if record.Context.Held != nil && !c.heldKnown {
		c.held, c.heldKnown = *record.Context.Held, true
	}
	// A READING TAKEN HERE BELOW THE RECORDED BASELINE IS A CUT MADE WHILE NO
	// DAEMON WATCHED (observeContext's own rule).
	if c.heldKnown && c.baselineKnown && c.held < c.baseline {
		c.baseline, c.sinceCut = c.held, true
	}
	if record.FirstTokenNs != nil {
		latency := time.Duration(*record.FirstTokenNs)
		t.firstToken = &latency
	}
	if record.AlarmLine != "" {
		t.alarmTripped, t.alarmLine = true, record.AlarmLine
	}
	r.logOf(ws, s).Info("daemon.footer.turn_record_restored", "the running turn's record was restored", dlog.Context{
		"turn_id": record.Turn, "carried_units": len(record.Carried), "agents": len(record.Agents),
		"baseline": c.baseline, "baseline_known": c.baselineKnown, "alarm": t.alarmTripped,
	})
}

// bookEntry is one activity of the turn read back from an agent's book.
type bookEntry struct {
	// agent is the agent that made it; empty on the main agent's book.
	agent string
	act   *conversationv1.AgentActivity
}

// backfillTurnUsage reads TURN's usage back out of the conversation's record:
// the main agent's book, and the book of every agent the record names or the
// turn spawned. It runs off the watcher's goroutine, beside the live frames.
func (r *resolver) backfillTurnUsage(ws ids.WorkspaceID, turn ids.TurnID, startedAt time.Time, agents []turnAgent) {
	labels := map[string]string{}
	queue := []string{""}
	enqueue := func(id, label string) {
		if id == "" {
			return
		}
		if _, known := labels[id]; known {
			return
		}
		labels[id] = label
		queue = append(queue, id)
	}
	for _, agent := range agents {
		enqueue(agent.ID, agent.Label)
	}
	var entries []bookEntry
	pages := 0
	for i := 0; i < len(queue); i++ {
		book := queue[i]
		read, readPages, err := r.readTurnBook(ws, turn, startedAt, book)
		pages += readPages
		if err != nil {
			r.log.Global().Error("daemon.footer.turn_backfill",
				"could not read an agent's book back; the turn's usage on it is missing from the figures",
				dlog.Context{dlog.KeyWorkspaceID: string(ws), "turn_id": string(turn), "agent_id": book,
					"pages_read": readPages, "bound": turnStoreBound.String(), "cause": err.Error()})
		}
		for _, entry := range read {
			if sub := entry.act.GetSubagent(); sub != nil {
				label := sub.GetStart().GetPrompt().GetDescription()
				if label == "" {
					label = subagentLabel(nil)
				}
				enqueue(sessionapi.SpawnCreatedAgent(sub).GetValue(), label)
			}
		}
		entries = append(entries, read...)
	}
	r.mutateFrame(ws, "daemon.footer.turn_backfill", logsite.Msg("the footer read the running turn's usage back from its conversation"),
		dlog.Context{"turn_id": string(turn), "books": len(queue), "pages": pages, "activities": len(entries)}, func(s *wsState) {
			r.applyTurnBooks(ws, s, turn, entries, labels)
		})
}

// readTurnBook pages one agent's book (empty: the main agent's) from the
// newest back to the turn's start, answering the turn's activities OLDEST
// FIRST, which is the order the response ledger files them in. The entries of
// the main agent's book are the turn's by their stamp; another agent's are
// those placed since the turn started, which is what a live turn counts of a
// detached agent too.
func (r *resolver) readTurnBook(ws ids.WorkspaceID, turn ids.TurnID, startedAt time.Time, book string) ([]bookEntry, int, error) {
	var target *conversationv1.AgentId
	if book != "" {
		target = &conversationv1.AgentId{Value: book}
	}
	since := startedAt.UnixMilli()
	var newestFirst []bookEntry
	var after *conversationv1.HistoryPointer
	pages := 0
	reversed := func() []bookEntry {
		for i, j := 0, len(newestFirst)-1; i < j; i, j = i+1, j-1 {
			newestFirst[i], newestFirst[j] = newestFirst[j], newestFirst[i]
		}
		return newestFirst
	}
	for {
		ctx, cancel := context.WithTimeout(context.Background(), turnStoreBound)
		page, err := r.opts.turnHistory.ReadHistory(ctx, ws, target, after)
		cancel()
		if err != nil {
			return reversed(), pages, err
		}
		pages++
		reachedStart := false
		for _, entry := range page.GetEntries() {
			stamped := entry.GetTurn().GetValue() == string(turn)
			at := sessionapi.PlaceOf(entry)
			before := at != nil && at.GetAtMs() < since
			if before && !stamped {
				reachedStart = true
				continue
			}
			if book == "" && !stamped {
				continue
			}
			if book == "" && entry.GetEntry().GetUserPrompt().GetId().GetValue() == string(turn) {
				reachedStart = true
				continue
			}
			frame := entry.GetEntry().GetAgentFrame()
			act := frame.GetUpdate().GetActivity()
			if act == nil {
				continue
			}
			agent := book
			if book != "" && frame.GetAgentId().GetValue() != "" {
				agent = frame.GetAgentId().GetValue()
			}
			newestFirst = append(newestFirst, bookEntry{agent: agent, act: act})
		}
		entries := page.GetEntries()
		if reachedStart || page.GetMore() == nil || len(entries) == 0 {
			return reversed(), pages, nil
		}
		next := entries[len(entries)-1].GetAt()
		if next.GetValue() == "" || next.GetValue() == after.GetValue() {
			return reversed(), pages, fmt.Errorf("the page says older entries remain but names no older one to read after (pointer %q)", next.GetValue())
		}
		after = next
	}
}

// applyTurnBooks folds what the books stated into the turn's accounting, when
// it is still that turn's.
func (r *resolver) applyTurnBooks(ws ids.WorkspaceID, s *wsState, turn ids.TurnID, entries []bookEntry, labels map[string]string) {
	if s.tok.turn != turn {
		r.logOf(ws, s).Info("daemon.footer.turn_backfill_stale", "the turn read back is no longer the one accounted for; what was read is dropped",
			dlog.Context{"turn_id": string(turn), "accounted_turn_id": string(s.tok.turn)})
		return
	}
	for _, entry := range entries {
		unit := entry.act.GetActivityId().GetValue()
		s.tok.responses.Observe(unit, entry.act.GetUsage() != nil)
		agent := usageAgent{id: s.mainAgent, group: mainGroup, label: mainAgentLabel}
		if entry.agent != "" && entry.agent != s.mainAgent {
			agent = usageAgent{id: entry.agent, group: entry.agent, label: labels[entry.agent]}
			if row := s.subagentRow(entry.agent); row != nil {
				agent.label = subagentUsageLabel(row)
			} else if g, ok := s.tok.groups[entry.agent]; ok {
				agent.label = g.label
			}
		}
		s.tok.observeUsage(unit, agent, entry.act.GetUsage())
		switch entry.act.GetResponse().GetResult().(type) {
		case *conversationv1.AgentResponse_Success, *conversationv1.AgentResponse_Failure:
			s.tok.responses.Settle(unit)
		}
	}
	s.tok.evaluateAlarm(r.opts.alarmTokens)
	fresh, _ := s.tok.mainFresh()
	r.logOf(ws, s).Info("daemon.footer.turn_backfilled", "the running turn's figures include what its conversation states", dlog.Context{
		"turn_id": string(turn), "main_fresh_input": fresh, "fresh_input": s.tok.sum().misses,
	})
}

// recoverRunningTurn reads the turn found running at attach back off its
// conversation, off the watcher's goroutine.
func (r *resolver) recoverRunningTurn(ws ids.WorkspaceID, turn ids.TurnID, startedAt time.Time, record *turnRecord) {
	if r.opts.turnHistory == nil {
		return
	}
	var agents []turnAgent
	if record != nil {
		agents = record.Agents
	}
	inflight.ForWorkspace(string(ws)).Go(func() { r.backfillTurnUsage(ws, turn, startedAt, agents) })
}
