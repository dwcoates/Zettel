package feed

import (
	"context"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/pullrefs"
)

func TestPrimingReadsAWorkspacesFactsOnce(t *testing.T) {
	// Arrange.
	store := newFakePullReferences()
	h := newDurableHarness(t, durableStores{pullReferences: store})
	before := store.loads

	// Act: the other workspace is primed three times.
	for range 3 {
		h.resolver.prime(otherWorkspace)
	}

	// Assert.
	if got := store.loads - before; got != 1 {
		t.Fatalf("pull reference reads = %d, want one for the workspace's life", got)
	}
}

func TestAWorkspaceNeededUnprimedPanics(t *testing.T) {
	tests := []struct {
		name string
		use  func(r *resolver)
	}{
		{name: "its state", use: func(r *resolver) { r.state("never-primed") }},
		{name: "its logger", use: func(r *resolver) { r.logger("never-primed") }},
		{name: "its known pull requests", use: func(r *resolver) { r.knownPulls("never-primed") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newDurableHarness(t, durableStores{pullReferences: newFakePullReferences()})
			h.resolver.mu.Lock()
			defer h.resolver.mu.Unlock()
			defer func() {
				// Assert.
				got, _ := recover().(string)
				if !strings.Contains(got, "never-primed") || !strings.Contains(got, "without being primed") {
					t.Fatalf("panic = %q, want the unprimed workspace named", got)
				}
			}()

			// Act.
			tt.use(h.resolver)
		})
	}
}

// primedEntryOf answers the entry R holds for WS, failing when it holds none.
func primedEntryOf(t *testing.T, r *resolver, ws ids.WorkspaceID) *primedWorkspace {
	t.Helper()
	entry, ok := r.primes.Load(ws)
	if !ok {
		t.Fatalf("no primed entry for %s", ws)
	}
	return entry.(*primedWorkspace)
}

func TestTheFactsAStateIsBornFromAreNotKeptOnceItIsDrawn(t *testing.T) {
	// Arrange: an earlier daemon recorded a row, and a new one has primed the
	// workspace and drawn nothing yet.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	first.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
	want := feedRows(first, rootFeed())
	second, _ := daemonOver(t, store)
	second.prime(testWorkspace)
	entry := primedEntryOf(t, second, testWorkspace)
	if entry.birth == nil || len(entry.birth.durable) != 1 {
		t.Fatalf("birth = %+v, want the one recorded row waiting to be drawn", entry.birth)
	}

	// Act.
	got := feedRows(second, rootFeed())

	// Assert.
	if entry.birth != nil {
		t.Fatalf("birth = %+v, want the facts dropped once the state is born", entry.birth)
	}
	if len(got) != 1 || !proto.Equal(got[0], want[0]) {
		t.Fatalf("rows = %+v, want %+v", got, want)
	}
}

func TestAWorkspacesPrimedPullRequestsAreNotKeptOnceTheyAreKnown(t *testing.T) {
	// Arrange.
	h := newDurableHarness(t, durableStores{pullReferences: newFakePullReferences()})
	h.resolver.prime(otherWorkspace)
	entry := primedEntryOf(t, h.resolver, otherWorkspace)
	ref := pullrefs.Ref{Number: "7"}
	entry.pulls.refs = []pullrefs.Ref{ref}

	// Act: asked for twice, the second answered by what the first kept.
	h.resolver.mu.Lock()
	first, second := h.resolver.knownPulls(otherWorkspace), h.resolver.knownPulls(otherWorkspace)
	h.resolver.mu.Unlock()

	// Assert.
	if entry.pulls != nil {
		t.Fatalf("pulls = %+v, want them dropped once known", entry.pulls)
	}
	if first != second || first.Learn(ref) {
		t.Fatal("the known pull requests lost what prime read")
	}
}

func TestAWorkspacesFactsTakenTwicePanic(t *testing.T) {
	tests := []struct {
		name string
		take func(*primedWorkspace)
	}{
		{name: "what its state is born from", take: func(p *primedWorkspace) { p.takeBirth(testWorkspace) }},
		{name: "its pull requests", take: func(p *primedWorkspace) { p.takePulls(testWorkspace) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			entry := &primedWorkspace{birth: &primedBirth{}, pulls: &primedPulls{}}
			tt.take(entry)
			defer func() {
				// Assert.
				if got, _ := recover().(string); !strings.Contains(got, string(testWorkspace)) || !strings.Contains(got, "asked again") {
					t.Fatalf("panic = %q, want the workspace named as asked again", got)
				}
			}()

			// Act.
			tt.take(entry)
		})
	}
}

func TestAWorkspaceLoggerACancelledLookupLeftGlobalIsResolvedAgainByTheNextPrime(t *testing.T) {
	// Arrange: the registry's first read is cut by the daemon's context.
	h := newHarness(t)
	reads := 0
	h.resolver.deps.WorkspaceDir = func(ids.WorkspaceID) (string, error) {
		reads++
		if reads == 1 {
			return "", context.Canceled
		}
		return "/tmp/ws", nil
	}
	h.resolver.prime(otherWorkspace)

	// Act.
	h.resolver.prime(otherWorkspace)
	h.resolver.mu.Lock()
	h.resolver.logger(otherWorkspace)
	_, cached := h.resolver.loggers[otherWorkspace]
	h.resolver.mu.Unlock()

	// Assert.
	if reads != 2 || !cached {
		t.Fatalf("registry reads = %d, cached = %v; want the second prime to resolve and keep the sink", reads, cached)
	}
}
