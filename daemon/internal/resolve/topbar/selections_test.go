package topbar

import (
	"context"
	"errors"
	"sync"
	"testing"
	frontendv1 "zettel/proto/frontend/v1"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/state/sessionstate"
	"zettel/logging/logsite"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/shared/dlog"
	"zettel/shared/ids"
)

// fakeSelections is a SelectionStore in memory.
type fakeSelections struct {
	mu         sync.Mutex
	selections map[ids.WorkspaceID]sessionstate.Selections
	catalogs   map[string]*conversationv1.ModelCatalog
	contexts   map[ids.WorkspaceID]sessionstate.ContextUsageRecord
	readErr    error
	writeErr   error
}

func newFakeSelections() *fakeSelections {
	return &fakeSelections{
		selections: map[ids.WorkspaceID]sessionstate.Selections{},
		catalogs:   map[string]*conversationv1.ModelCatalog{},
		contexts:   map[ids.WorkspaceID]sessionstate.ContextUsageRecord{},
	}
}

func (f *fakeSelections) WorkspaceSelections(_ context.Context, id ids.WorkspaceID) (sessionstate.Selections, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	sel, ok := f.selections[id]
	return sel, ok, f.readErr
}

func (f *fakeSelections) put(id ids.WorkspaceID, edit func(*sessionstate.Selections)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return f.writeErr
	}
	sel := f.selections[id]
	edit(&sel)
	f.selections[id] = sel
	return nil
}

func (f *fakeSelections) PutWorkspaceModel(_ context.Context, id ids.WorkspaceID, model string) error {
	return f.put(id, func(s *sessionstate.Selections) { s.Model = model })
}

func (f *fakeSelections) PutWorkspacePermissionMode(_ context.Context, id ids.WorkspaceID, mode string) error {
	return f.put(id, func(s *sessionstate.Selections) { s.PermissionMode = mode })
}

func (f *fakeSelections) PutWorkspaceEffort(_ context.Context, id ids.WorkspaceID, level conversationv1.AgentEffortLevel) error {
	return f.put(id, func(s *sessionstate.Selections) { s.Effort = level })
}

func (f *fakeSelections) RetractWorkspaceEffort(_ context.Context, id ids.WorkspaceID, refused, previous conversationv1.AgentEffortLevel) error {
	return f.put(id, func(s *sessionstate.Selections) {
		if s.Effort == refused {
			s.Effort = previous
		}
	})
}

func (f *fakeSelections) AccountModelCatalog(_ context.Context, configDir string) (*conversationv1.ModelCatalog, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.catalogs[configDir]
	return c, ok, f.readErr
}

func (f *fakeSelections) PutAccountModelCatalog(_ context.Context, configDir string, catalog *conversationv1.ModelCatalog) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return f.writeErr
	}
	f.catalogs[configDir] = catalog
	return nil
}

func (f *fakeSelections) WorkspaceContextUsage(_ context.Context, id ids.WorkspaceID) (sessionstate.ContextUsageRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec, ok := f.contexts[id]
	return rec, ok, f.readErr
}

func (f *fakeSelections) putContext(id ids.WorkspaceID, rec sessionstate.ContextUsageRecord) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.writeErr != nil {
		return f.writeErr
	}
	f.contexts[id] = rec
	return nil
}

func (f *fakeSelections) PutWorkspaceContextUsage(_ context.Context, id ids.WorkspaceID, usage *conversationv1.SessionContextUsage) error {
	f.mu.Lock()
	banked := f.contexts[id].BankedTokens
	f.mu.Unlock()
	return f.putContext(id, sessionstate.ContextUsageRecord{Usage: usage, BankedTokens: banked})
}

func (f *fakeSelections) PutWorkspaceContextCut(_ context.Context, id ids.WorkspaceID, banked int64) error {
	return f.putContext(id, sessionstate.ContextUsageRecord{Cut: true, BankedTokens: banked})
}

func keptOption(name string) *conversationv1.ModelOption {
	return &conversationv1.ModelOption{Model: &conversationv1.AgentModel{Name: name}, DisplayName: name}
}

// sessionless brings the workspace to everything readiness needs, with no
// session started: naming, then the account (which seeds).
func sessionless(t *testing.T, h *harness) {
	t.Helper()
	h.r.SetNaming(testWS, Naming{Name: "fix-flaky-reconnect", ConfigDir: "/Users/dev/.claude"})
	h.r.SetAccount(testWS, testAccount("dev@example.com"))
}

func errorRecorded(h *harness, op string) bool {
	for _, record := range h.log.Records() {
		if record.Level == dlog.LevelError && record.Operation == op {
			return true
		}
	}
	return false
}

func TestTheRememberedControlsAreDrawnWithNoSession(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	store.selections[testWS] = sessionstate.Selections{Model: "opus", PermissionMode: "plan"}
	store.catalogs["/Users/dev/.claude"] = &conversationv1.ModelCatalog{Options: []*conversationv1.ModelOption{keptOption("opus"), keptOption("sonnet")}}
	h := newHarness(t, WithSelectionStore(store))

	// Act
	sessionless(t, h)

	// Assert
	view := h.view(t)
	if view.GetModelSelector().GetSelected().GetModel().GetName() != "opus" || len(view.GetModelSelector().GetOptions()) != 2 ||
		view.GetPermissionModePicker().GetCurrent().GetMode() != "plan" {
		t.Fatalf("selector %v, picker %v: want the remembered opus of two options, and plan", view.GetModelSelector(), view.GetPermissionModePicker())
	}
}

func TestTheRememberedPickIsTheEffortInForce(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	store.selections[testWS] = sessionstate.Selections{Model: "opus", Effort: effortLow}
	h := newHarness(t, WithSelectionStore(store))

	// Act
	sessionless(t, h)

	// Assert
	if level := pickedOn(h); level != effortLow {
		t.Fatalf("picked = %v, want the remembered pick", level)
	}
}

// pickedOn is the pick the test workspace's strip holds.
func pickedOn(h *harness) conversationv1.AgentEffortLevel {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	return h.r.stateLocked(testWS).pickedEffort
}

// A DAEMON STARTED BESIDE AN OLDER ONE seeds at its boot, and what is picked on
// the older one since reaches it through the store alone.
func TestAReseedTakesWhatWasPickedOnAnotherDaemonSince(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	store.selections[testWS] = sessionstate.Selections{Model: "opus", PermissionMode: "plan", Effort: effortLow}
	h := newHarness(t, WithSelectionStore(store))
	sessionless(t, h)
	store.selections[testWS] = sessionstate.Selections{Model: "sonnet", PermissionMode: "acceptEdits", Effort: effortHigh}

	// Act
	h.r.SetAccount(testWS, testAccount("dev@example.com"))

	// Assert
	view := h.view(t)
	model, mode := view.GetModelSelector().GetSelected().GetModel().GetName(), view.GetPermissionModePicker().GetCurrent().GetMode()
	if model != "sonnet" || mode != "acceptEdits" || pickedOn(h) != effortHigh {
		t.Fatalf("strip holds %q, %q, %v; want the store's sonnet, acceptEdits and high", model, mode, pickedOn(h))
	}
}

func TestNothingRememberedDrawsNoControls(t *testing.T) {
	// Arrange
	h := newHarness(t, WithSelectionStore(newFakeSelections()))

	// Act
	sessionless(t, h)

	// Assert
	if view := h.view(t); view.GetModelSelector() != nil || view.GetPermissionModePicker() != nil {
		t.Fatalf("selector %v, picker %v: want none with nothing remembered", view.GetModelSelector(), view.GetPermissionModePicker())
	}
}

func TestALiveSessionsFactsBeatTheRememberedOnes(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	store.selections[testWS] = sessionstate.Selections{Model: "sonnet"}
	h := newHarness(t, WithSelectionStore(store))
	h.r.SetNaming(testWS, Naming{Name: "w", ConfigDir: "/Users/dev/.claude"})
	h.r.OnSessionStarted(testWS, sessionStarted("vend-1", "claude-opus-5"))

	// Act
	h.r.SetAccount(testWS, testAccount("dev@example.com"))

	// Assert
	if got := h.view(t).GetModelSelector().GetSelected().GetModel().GetName(); got != "claude-opus-5" {
		t.Fatalf("selected = %q, want the live session's model", got)
	}
}

func TestASessionStartKeepsItsModelAndMode(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	h := newHarness(t, WithSelectionStore(store))

	// Act
	h.ready(t)

	// Assert
	if got := store.selections[testWS]; got.Model != "claude-opus-5" || got.PermissionMode == "" {
		t.Fatalf("kept = %+v, want the started model and its mode", got)
	}
}

func TestASessionsCatalogIsKeptUnderItsLogin(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	h := newHarness(t, WithSelectionStore(store))
	started := sessionStarted("vend-1", "opus")
	started.ModelCatalog = []*conversationv1.ModelOption{keptOption("opus")}
	h.r.SetNaming(testWS, Naming{Name: "w", ConfigDir: "/Users/dev/.claude"})
	h.r.OnSessionStarted(testWS, started)

	// Act
	h.r.SetAccount(testWS, testAccount("dev@example.com"))

	// Assert
	if got := store.catalogs["/Users/dev/.claude"]; !proto.Equal(got, &conversationv1.ModelCatalog{Options: started.ModelCatalog}) {
		t.Fatalf("kept catalog = %v, want the session's", got)
	}
}

func TestAModelChangeIsKept(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	h := newHarness(t, WithSelectionStore(store))
	h.ready(t)

	// Act
	h.r.OnSessionUpdate(testWS, &conversationv1.SessionUpdate{Update: &conversationv1.SessionUpdate_ModelChanged{
		ModelChanged: &conversationv1.SessionModelChanged{EffectiveModel: &conversationv1.AgentModel{Name: "sonnet"}},
	}})

	// Assert
	if got := store.selections[testWS].Model; got != "sonnet" {
		t.Fatalf("kept model = %q, want sonnet", got)
	}
}

func TestAPickedEffortIsKept(t *testing.T) {
	tests := []struct {
		name string
		pick func(r *resolver) error
	}{
		{name: "a pick", pick: func(r *resolver) error { return r.SetPickedEffort(testWS, effortLow) }},
		{name: "a level staged for the next session", pick: func(r *resolver) error { return r.StageEffort(testWS, effortLow) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := newFakeSelections()
			h := newHarness(t, WithSelectionStore(store))
			h.ready(t)

			// Act
			if err := tt.pick(h.r); err != nil {
				t.Fatalf("record the pick: %v", err)
			}

			// Assert
			if got := store.selections[testWS].Effort; got != effortLow {
				t.Fatalf("kept effort = %v, want the pick", got)
			}
		})
	}
}

func TestARetractedPickGoesBackToTheOneBefore(t *testing.T) {
	tests := []struct {
		name     string
		standing conversationv1.AgentEffortLevel
		want     conversationv1.AgentEffortLevel
	}{
		{name: "the refused pick still stands", standing: effortHigh, want: effortLow},
		{name: "a later pick replaced it", standing: effortMedium, want: effortMedium},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := newFakeSelections()
			h := newHarness(t, WithSelectionStore(store))
			h.ready(t)
			if err := h.r.SetPickedEffort(testWS, tt.standing); err != nil {
				t.Fatalf("SetPickedEffort: %v", err)
			}

			// Act
			err := h.r.RetractPickedEffort(testWS, effortHigh, effortLow)

			// Assert
			if kept := store.selections[testWS].Effort; err != nil || kept != tt.want || pickedOn(h) != tt.want {
				t.Fatalf("retract = %v; kept %v, strip holds %v; want %v in both", err, kept, pickedOn(h), tt.want)
			}
		})
	}
}

func TestAPickTheStoreDidNotTakeIsAnErrorAndLeavesTheStrip(t *testing.T) {
	tests := []struct {
		name string
		act  func(r *resolver) error
	}{
		{name: "a pick", act: func(r *resolver) error { return r.SetPickedEffort(testWS, effortHigh) }},
		{name: "a staged level", act: func(r *resolver) error { return r.StageEffort(testWS, effortHigh) }},
		{name: "a retraction", act: func(r *resolver) error { return r.RetractPickedEffort(testWS, effortLow, effortHigh) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := newFakeSelections()
			h := newHarness(t, WithSelectionStore(store))
			if err := h.r.SetPickedEffort(testWS, effortLow); err != nil {
				t.Fatalf("SetPickedEffort: %v", err)
			}
			store.writeErr = errors.New("disk full")

			// Act
			err := tt.act(h.r)

			// Assert
			if !errors.Is(err, store.writeErr) || pickedOn(h) != effortLow || !errorRecorded(h, opSelections) {
				t.Fatalf("err = %v, strip holds %v; want the store's failure, recorded, and low kept", err, pickedOn(h))
			}
		})
	}
}

func TestAFailedKeepIsAnError(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	store.writeErr = errors.New("disk full")
	h := newHarness(t, WithSelectionStore(store))

	// Act
	h.ready(t)

	// Assert
	if !errorRecorded(h, opSelections) {
		t.Fatalf("no ERROR %s record for a failed keep", opSelections)
	}
}

func TestAFailedReadIsAnErrorAndSeedsNothing(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	store.selections[testWS] = sessionstate.Selections{Model: "opus"}
	store.readErr = errors.New("locked")
	h := newHarness(t, WithSelectionStore(store))

	// Act
	sessionless(t, h)

	// Assert
	if !errorRecorded(h, opSelections) || h.view(t).GetModelSelector() != nil {
		t.Fatalf("want an ERROR %s record and no seeded selector", opSelections)
	}
}

func keptReading(total, window int64) *conversationv1.SessionContextUsage {
	return &conversationv1.SessionContextUsage{TotalTokens: total, MaxTokens: window}
}

func TestTheRememberedContextReadingIsDrawn(t *testing.T) {
	tests := []struct {
		name     string
		started  bool
		wantText string
		wantBand frontendv1.TokenHeatBand
	}{
		{name: "with no session", wantText: "50k", wantBand: frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_GREEN},
		{name: "on a revived session with no reading yet", started: true, wantText: "50k", wantBand: frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_GREEN},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := newFakeSelections()
			store.contexts[testWS] = sessionstate.ContextUsageRecord{Usage: keptReading(50_000, 200_000)}
			h := newHarness(t, WithSelectionStore(store))
			h.r.SetNaming(testWS, Naming{Name: "w", ConfigDir: "/Users/dev/.claude"})
			if tt.started {
				h.r.OnSessionStarted(testWS, sessionStarted("vend-1", "claude-opus-5"))
			}

			// Act
			h.r.SetAccount(testWS, testAccount("dev@example.com"))

			// Assert
			chip := h.view(t).GetContext()
			if chip.GetText() != tt.wantText || chip.GetHeat().GetBand() != tt.wantBand {
				t.Fatalf("chip = %q at %v, want %q at %v", chip.GetText(), chip.GetHeat().GetBand(), tt.wantText, tt.wantBand)
			}
		})
	}
}

func TestARememberedCutIsDrawnUnknown(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	store.contexts[testWS] = sessionstate.ContextUsageRecord{Cut: true}
	h := newHarness(t, WithSelectionStore(store))

	// Act
	sessionless(t, h)

	// Assert
	if got := h.view(t).GetContext().GetText(); got != contextUnknownText {
		t.Fatalf("chip = %q, want the unknown dash", got)
	}
}

func TestALiveContextFactBeatsTheRememberedOne(t *testing.T) {
	tests := []struct {
		name     string
		live     func(h *harness)
		wantText string
	}{
		{name: "a live reading", live: func(h *harness) {
			h.r.OnSessionUpdate(testWS, contextUsage(12_000, 200_000, 6, "claude-opus-5"))
		}, wantText: "12k"},
		{name: "a live cut", live: func(h *harness) {
			h.r.OnContextCut(testWS, cutAgent, clearedCut())
		}, wantText: contextUnknownText},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := newFakeSelections()
			h := newHarness(t, WithSelectionStore(store))
			h.r.SetNaming(testWS, Naming{Name: "w", ConfigDir: "/Users/dev/.claude"})
			tt.live(h)
			store.contexts[testWS] = sessionstate.ContextUsageRecord{Usage: keptReading(50_000, 200_000)}

			// Act
			h.r.SetAccount(testWS, testAccount("dev@example.com"))

			// Assert
			if got := h.view(t).GetContext().GetText(); got != tt.wantText {
				t.Fatalf("chip = %q, want the live %q", got, tt.wantText)
			}
		})
	}
}

func TestEveryContextFactIsKept(t *testing.T) {
	tests := []struct {
		name string
		act  func(h *harness)
		want sessionstate.ContextUsageRecord
	}{
		{name: "a reading", act: func(h *harness) {
			h.r.OnSessionUpdate(testWS, contextUsage(12_000, 200_000, 6, "claude-opus-5"))
		}, want: sessionstate.ContextUsageRecord{Usage: &conversationv1.SessionContextUsage{TotalTokens: 12_000, MaxTokens: 200_000, Percentage: 6, Model: "claude-opus-5"}}},
		{name: "a clear", act: func(h *harness) { h.r.OnContextCut(testWS, cutAgent, clearedCut()) }, want: sessionstate.ContextUsageRecord{Cut: true}},
		{name: "a completed compaction", act: func(h *harness) { h.r.OnContextCut(testWS, cutAgent, compactedCut()) }, want: sessionstate.ContextUsageRecord{Cut: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			store := newFakeSelections()
			h := newHarness(t, WithSelectionStore(store))
			h.ready(t)
			delete(store.contexts, testWS)

			// Act
			tt.act(h)

			// Assert
			got, ok := store.contexts[testWS]
			if !ok || got.Cut != tt.want.Cut || !proto.Equal(got.Usage, tt.want.Usage) {
				t.Fatalf("kept = %+v (%v), want %+v", got, ok, tt.want)
			}
		})
	}
}

func TestAFailedCompactionKeepsTheReading(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	h := newHarness(t, WithSelectionStore(store))
	h.ready(t)
	h.r.OnSessionUpdate(testWS, contextUsage(12_000, 200_000, 6, "claude-opus-5"))

	// Act
	h.r.OnContextCut(testWS, cutAgent, compactionFailedCut())

	// Assert
	if got := store.contexts[testWS]; got.Cut || got.Usage.GetTotalTokens() != 12_000 {
		t.Fatalf("kept = %+v, want the reading still standing", got)
	}
}

func TestAFailedContextKeepIsAnError(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	h := newHarness(t, WithSelectionStore(store))
	h.ready(t)
	store.writeErr = errors.New("disk full")

	// Act
	h.r.OnSessionUpdate(testWS, contextUsage(12_000, 200_000, 6, "claude-opus-5"))

	// Assert
	records := dlog.FilterRecords(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opSelections})
	if len(records) != 1 || records[0].Context["control"] != "context_usage" || records[0].Context["cause"] != "disk full" {
		t.Fatalf("records = %+v, want one ERROR naming the context reading and its cause", h.log.Records())
	}
}

func TestAFailedContextReadIsAnErrorAndSeedsNothing(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	store.contexts[testWS] = sessionstate.ContextUsageRecord{Usage: keptReading(50_000, 200_000)}
	store.readErr = errors.New("locked")
	h := newHarness(t, WithSelectionStore(store))

	// Act
	sessionless(t, h)

	// Assert
	records := dlog.FilterRecords(h.log.Records(), dlog.RecordQuery{
		Level: dlog.LevelError, Operation: opSelections,
		Message: "could not read the remembered context reading; the chip is drawn from the next one",
	})
	if len(records) != 1 || records[0].Context["cause"] != "locked" || h.view(t).GetContext().GetText() != "0" {
		t.Fatalf("records %+v, chip %q: want an ERROR and nothing seeded", h.log.Records(), h.view(t).GetContext().GetText())
	}
}

func TestSelectionsErrorIsOneErrorOnTheWorkspacesLog(t *testing.T) {
	// Arrange
	h := newHarness(t)
	h.r.SetNaming(testWS, Naming{Name: "w", ConfigDir: "/Users/dev/.claude"})

	// Act
	h.r.selectionsError(testWS, logsite.Msg("a failed keep"), dlog.Context{"cause": "disk full"})

	// Assert
	records := dlog.FilterRecords(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opSelections, Message: "a failed keep"})
	if len(records) != 1 || records[0].Context["cause"] != "disk full" {
		t.Fatalf("records = %+v, want one ERROR carrying its cause", h.log.Records())
	}
}

func TestACutKeepsTheBankedContextInTheStore(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	h := newHarness(t, WithSelectionStore(store))
	h.ready(t)

	// Act
	h.r.OnContextCut(testWS, cutAgent, clearedCut())
	h.r.OnSessionUpdate(testWS, contextUsage(40_000, 200_000, 20, "claude-opus-5"))
	h.r.OnContextCut(testWS, cutAgent, compactedCut())

	// Assert
	if got := store.contexts[testWS]; !got.Cut || got.BankedTokens != 182_300 {
		t.Fatalf("stored = %+v, want a cut with 142,300 + 40,000 banked", got)
	}
}

func TestTheRememberedBankIsDrawnInTheTotalSessionContext(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	store.contexts[testWS] = sessionstate.ContextUsageRecord{Usage: keptReading(500_000, 1_000_000), BankedTokens: 800_000}
	h := newHarness(t, WithSelectionStore(store))
	h.r.SetNaming(testWS, Naming{Name: "w", ConfigDir: "/Users/dev/.claude"})

	// Act
	h.r.SetAccount(testWS, testAccount("dev@example.com"))

	// Assert
	chip := h.view(t).GetContext()
	if chip.GetText() != "500k" || chip.GetSessionTotalText() != "1.3M" {
		t.Fatalf("chip %q total %q, want 500k and 1.3M", chip.GetText(), chip.GetSessionTotalText())
	}
}

func TestAFailedBankKeepIsAnError(t *testing.T) {
	// Arrange
	store := newFakeSelections()
	h := newHarness(t, WithSelectionStore(store))
	h.ready(t)
	store.writeErr = errors.New("disk full")

	// Act
	h.r.OnContextCut(testWS, cutAgent, clearedCut())

	// Assert
	records := dlog.FilterRecords(h.log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opSelections})
	if len(records) != 1 || records[0].Context["control"] != "context_cut" || records[0].Context["cause"] != "disk full" {
		t.Fatalf("records = %+v, want one ERROR naming the cut and its cause", h.log.Records())
	}
}
