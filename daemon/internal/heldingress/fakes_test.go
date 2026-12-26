package heldingress

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/heldsubmit"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/prompthandler"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/resolve/holds"
)

// submission is one recorded SubmitHeld call.
type submission struct {
	WS       ids.WorkspaceID
	Key      string
	Text     string
	Origin   conversationv1.PromptOrigin
	Delivery promptstate.Delivery
	// Reference is the row the prompt replies to, "" for none.
	Reference string
}

// fakeHandler is the submission the server gives the ingress. Its accepted set stands for the durable
// idempotency claim: a key it already accepted answers ErrDuplicateSubmission,
// exactly as the real handler does, and the set may be shared by two
// "processes" to stand for the state that outlives a restart.
type fakeHandler struct {
	calls      []submission
	accepted   map[string]bool
	deliveries map[string]int
	// refuse answers a submission of the key with the error, without accepting it.
	refuse map[string]error
	// hang makes a submission of the key answer only when its context ends.
	hang map[string]bool
}

func newFakeHandler() *fakeHandler {
	return &fakeHandler{accepted: map[string]bool{}, deliveries: map[string]int{}, refuse: map[string]error{}, hang: map[string]bool{}}
}

func (h *fakeHandler) SubmitHeld(ctx context.Context, p heldsubmit.Prompt) (heldsubmit.Answer, error) {
	key := p.Key
	call := submission{WS: p.Workspace.ID, Key: key, Text: p.Said.GetContent().GetBlocks()[0].GetText().GetText(), Origin: p.Origin, Delivery: p.Delivery}
	if p.Reference != nil {
		call.Reference = p.Reference.GetReply().GetRow().GetValue()
	}
	h.calls = append(h.calls, call)
	if h.hang[key] {
		<-ctx.Done()
		return heldsubmit.Answer{}, ctx.Err()
	}
	if err, ok := h.refuse[key]; ok {
		return heldsubmit.Answer{}, err
	}
	if h.accepted[key] {
		return heldsubmit.Answer{}, prompthandler.ErrDuplicateSubmission
	}
	h.accepted[key] = true
	h.deliveries[key]++
	held := promptstate.HoldReconnect
	return heldsubmit.Answer{Outcome: prompthandler.Outcome{Turn: ids.TurnID("turn-" + key), Disposition: promptqueue.Disposition{Held: &held}}}, nil
}

// delivered counts the submissions of key the handler accepted, which is how
// many times that prompt would reach the shim.
func (h *fakeHandler) delivered(key string) int { return h.deliveries[key] }

// pendingCall is one call the ingress made on the held section.
type pendingCall struct {
	// Op is "set" or "drop".
	Op      string
	WS      ids.WorkspaceID
	Entries []holds.IngressEntry
	Key     string
}

// fakePending is the held section: it records every call in order.
type fakePending struct {
	calls []pendingCall
}

func (f *fakePending) SetIngressPending(ws ids.WorkspaceID, entries []holds.IngressEntry) {
	f.calls = append(f.calls, pendingCall{Op: "set", WS: ws, Entries: entries})
}

func (f *fakePending) ClaimIngress(ids.WorkspaceID, string, ids.TurnID) {
	panic("the ingress never claims: the prompt handler does")
}

func (f *fakePending) DropIngress(ws ids.WorkspaceID, key string) {
	f.calls = append(f.calls, pendingCall{Op: "drop", WS: ws, Key: key})
}

// lastSet is the last list stated for WS, and whether one was stated.
func (f *fakePending) lastSet(ws ids.WorkspaceID) ([]holds.IngressEntry, bool) {
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].Op == "set" && f.calls[i].WS == ws {
			return f.calls[i].Entries, true
		}
	}
	return nil, false
}

// world is one test's ingress directory, workspace registry and collaborators.
type world struct {
	t       *testing.T
	dir     string
	handler *fakeHandler
	pending *fakePending
	log     *dlog.TestSurfaces
	byDir   map[string]workspacestate.Workspace
	// submitBound is the ingress's SubmitBound; zero takes the default.
	submitBound time.Duration
	published   []ids.WorkspaceID
	// publishedSaw records, at each publish, whether the entry files it
	// followed were already gone.
	publishedSaw []int
	remove       func(string) error
	// serves is what the ingress's serving answer says.
	serves bool
	// unserved names the workspaces this daemon does not serve yet.
	unserved map[ids.WorkspaceID]bool
	// now is the ingress's clock.
	now time.Time
}

func newWorld(t *testing.T) *world {
	t.Helper()
	return &world{
		t:       t,
		dir:     t.TempDir(),
		handler: newFakeHandler(),
		pending: &fakePending{},
		log:     dlog.NewTestSurfaces(),
		byDir: map[string]workspacestate.Workspace{
			"/work/one": {ID: "ws-one", Dir: "/work/one"},
			"/work/two": {ID: "ws-two", Dir: "/work/two"},
		},
		serves: true,
		now:    time.Date(2026, 9, 28, 12, 5, 0, 0, time.UTC),
	}
}

// ingress builds a fresh ingress over the world, as a (re)started daemon
// would.
func (w *world) ingress() Ingress {
	w.t.Helper()
	in, err := New(Deps{
		Dir:            w.dir,
		WorkspaceByDir: w.ingressLookup(),
		Prompts:        w.handler,
		Pending:        w.pending,
		PublishHost: func(ws ids.WorkspaceID) {
			w.published = append(w.published, ws)
			w.publishedSaw = append(w.publishedSaw, len(w.entries()))
		},
		Serves: func() bool { return w.serves },
		ServesWorkspace: func(ws ids.WorkspaceID) bool {
			return !w.unserved[ws]
		},
		Log:            w.log,
		Remove:         w.remove,
		IntakeChanged:  func() <-chan struct{} { return nil },
		ServingChanged: func() <-chan struct{} { return nil },
		FleetChanges:   func(context.Context) (<-chan struct{}, func()) { return nil, func() {} },
		SubmitBound:    w.submitBound,
		Now:            func() time.Time { return w.now },
	})
	if err != nil {
		w.t.Fatalf("New = %v", err)
	}
	return in
}

// ingressLookup resolves a directory against the world's registry.
func (w *world) ingressLookup() WorkspaceByDirFunc {
	return func(_ context.Context, dir string) (workspacestate.Workspace, error) {
		ws, ok := w.byDir[dir]
		if !ok {
			return workspacestate.Workspace{}, state.ErrNotFound
		}
		return ws, nil
	}
}

// write drops one entry file under its contracted name, through a temp name
// and a rename as every producer does.
func (w *world) write(name, dir, key, text string) string {
	w.t.Helper()
	return w.writeDelivered(name, dir, key, text, "")
}

// writeDelivered is write with the entry's delivery named ("" for none).
func (w *world) writeDelivered(name, dir, key, text, delivery string) string {
	w.t.Helper()
	return w.writeEntry(name, text, Entry{ProjectDir: dir, IdempotencyKey: key, Delivery: delivery})
}

// writeReply is write of a prompt that replies to ROW.
func (w *world) writeReply(name, dir, key, text, row string) string {
	w.t.Helper()
	return w.writeEntry(name, text, Entry{
		ProjectDir: dir, IdempotencyKey: key, Reference: json.RawMessage(`{"reply":{"row":{"value":"` + row + `"}}}`),
	})
}

// writeEntry writes ENTRY saying TEXT, with the fields it leaves empty that
// every entry has filled in.
func (w *world) writeEntry(name, text string, entry Entry) string {
	w.t.Helper()
	said, err := json.Marshal(map[string]any{
		"content": map[string]any{"blocks": []any{map[string]any{"text": map[string]any{"text": text}}}},
	})
	if err != nil {
		w.t.Fatal(err)
	}
	entry.Version, entry.Said = FormatVersion, said
	if entry.Origin == "" {
		entry.Origin = "PROMPT_ORIGIN_USER_SENT"
	}
	if entry.QueuedAt == "" {
		entry.QueuedAt = "2026-09-28T11:59:00Z"
	}
	body, err := json.Marshal(entry)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.writeRaw(name, string(body))
}

// writeRaw drops a file with exactly these bytes.
func (w *world) writeRaw(name, body string) string {
	w.t.Helper()
	path := filepath.Join(w.dir, name)
	tmp := filepath.Join(w.dir, "."+name+".tmp")
	if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
		w.t.Fatal(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		w.t.Fatal(err)
	}
	return path
}

// entries lists the entry files still in the ingress.
func (w *world) entries() []string {
	w.t.Helper()
	var out []string
	for _, glob := range []string{Glob, ReferenceGlob} {
		matches, err := filepath.Glob(filepath.Join(w.dir, glob))
		if err != nil {
			w.t.Fatal(err)
		}
		out = append(out, matches...)
	}
	return out
}

// sweep runs one sweep and fails the test on an error.
func (w *world) sweep(in Ingress) {
	w.t.Helper()
	if err := in.Sweep(context.Background()); err != nil {
		w.t.Fatalf("Sweep = %v", err)
	}
}

// keys lists the keys the handler was asked to submit, in order.
func (w *world) keys() []string {
	out := make([]string, 0, len(w.handler.calls))
	for _, c := range w.handler.calls {
		out = append(out, c.Key)
	}
	return out
}

// records lists the captured records of one operation at one level.
func (w *world) records(level, operation string) []dlog.Record {
	return dlog.FilterRecords(w.log.Records(), dlog.RecordQuery{Level: level, Operation: operation})
}
