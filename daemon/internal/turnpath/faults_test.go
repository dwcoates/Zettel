package turnpath

import (
	"reflect"
	"slices"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/footer"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/state/faultstate"
)

// recordingFooter records the faults the sink drew on the footer.
type recordingFooter struct {
	footer.Resolver
	opened []string
	closed []string
}

func (f *recordingFooter) OpenFault(_ ids.WorkspaceID, fault footer.Fault) {
	f.opened = append(f.opened, fault.ID)
}

func (f *recordingFooter) CloseFault(_ ids.WorkspaceID, id string) {
	f.closed = append(f.closed, id)
}

// recordingSidebar records the network faults the sink stood on the roster
// and every close it passed on.
type recordingSidebar struct {
	sidebar.Resolver
	opened []string
	closed []string
}

func (r *recordingSidebar) NetworkFaultOpened(_ ids.WorkspaceID, id string) {
	r.opened = append(r.opened, id)
}

func (r *recordingSidebar) FaultClosed(_ ids.WorkspaceID, id string) {
	r.closed = append(r.closed, id)
}

// recordingFeed records the network fault edges the sink passed to the feed.
type recordingFeed struct {
	opened []string
	closed []string
}

func (r *recordingFeed) NetworkFaultOpened(_ ids.WorkspaceID, id string) {
	r.opened = append(r.opened, id)
}

func (r *recordingFeed) NetworkFaultClosed(_ ids.WorkspaceID, id string) {
	r.closed = append(r.closed, id)
}

// testFaultSurfaces is newFaultSurfaces with a recording feed attached, as
// the graph attaches the real one once it is built.
func testFaultSurfaces(f footer.Resolver, s sidebar.Resolver, loud *health.LoudFaults) *faultSurfaces {
	surfaces := newFaultSurfaces(f, s, loud)
	surfaces.attachFeed(&recordingFeed{})
	return surfaces
}

// networkLine is a workspace network fault's line.
func networkLine(id ids.FaultID) health.FaultLine {
	return health.FaultLine{ID: id, Kind: health.KindNetworkUnreachable, Cell: health.FaultCell{Status: health.FaultStatusNetworkFault, SubStatus: health.FaultSubStatusOffline}}
}

func TestTheFaultSinkPassesANetworkFaultsEdgesToTheFeed(t *testing.T) {
	tests := []struct {
		name       string
		act        func(sink *faultSurfaces)
		wantOpened []string
		wantClosed []string
	}{
		{name: "a workspace's network fault opening reaches the feed",
			act: func(sink *faultSurfaces) { sink.FaultOpened("ws-1", networkLine("f-1")) }, wantOpened: []string{"f-1"}},
		{name: "a workspace's network fault closing reaches the feed",
			act: func(sink *faultSurfaces) {
				sink.FaultOpened("ws-1", networkLine("f-1"))
				sink.FaultClosed("ws-1", "f-1")
			}, wantOpened: []string{"f-1"}, wantClosed: []string{"f-1"}},
		{name: "another workspace fault closing does not: the feed closes those under its own lock",
			act: func(sink *faultSurfaces) { sink.FaultClosed("ws-1", "f-4") }},
		{name: "another domain's fault opening does not",
			act: func(sink *faultSurfaces) {
				sink.FaultOpened("ws-1", health.FaultLine{ID: "f-2", Kind: health.KindShimDied, Cell: health.FaultCell{Status: health.FaultStatusZettelFault, SubStatus: health.FaultSubStatusDead}})
			}},
		{name: "a daemon-scoped fault closing does not",
			act: func(sink *faultSurfaces) { sink.FaultClosed("", "f-3") }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			feed := &recordingFeed{}
			sink := newFaultSurfaces(&recordingFooter{}, &recordingSidebar{}, health.NewLoudFaults(dlog.NewTestLogger()))
			sink.attachFeed(feed)

			// Act
			tc.act(sink)

			// Assert
			if !reflect.DeepEqual(feed.opened, tc.wantOpened) || !reflect.DeepEqual(feed.closed, tc.wantClosed) {
				t.Fatalf("feed opened = %v closed = %v, want %v and %v", feed.opened, feed.closed, tc.wantOpened, tc.wantClosed)
			}
		})
	}
}

func TestANetworkFaultBeforeTheFeedIsAttachedFailsHard(t *testing.T) {
	// Arrange
	sink := newFaultSurfaces(&recordingFooter{}, &recordingSidebar{}, health.NewLoudFaults(dlog.NewTestLogger()))
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("a network fault with no feed attached did not panic")
		}
	}()

	// Act
	sink.FaultOpened("ws-1", networkLine("f-1"))
}

func TestTheFaultSurfacesRefuseToBeAttachedToNoFeed(t *testing.T) {
	// Arrange
	sink := newFaultSurfaces(&recordingFooter{}, &recordingSidebar{}, health.NewLoudFaults(dlog.NewTestLogger()))
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("the surfaces took a feed that is nil")
		}
	}()

	// Act
	sink.attachFeed(nil)
}

func TestTheFaultSinkStandsOnlyANetworkFaultOnTheRoster(t *testing.T) {
	tests := []struct {
		name string
		ws   ids.WorkspaceID
		line health.FaultLine
		want []string
	}{
		{"a workspace's network fault stands on the roster", "ws-1",
			health.FaultLine{ID: "f-1", Kind: health.KindNetworkUnreachable, Cell: health.FaultCell{Status: health.FaultStatusNetworkFault, SubStatus: health.FaultSubStatusOffline}},
			[]string{"f-1"}},
		{"a Zettel fault does not", "ws-1",
			health.FaultLine{ID: "f-2", Kind: health.KindShimDied, Cell: health.FaultCell{Status: health.FaultStatusZettelFault, SubStatus: health.FaultSubStatusDead}},
			nil},
		{"a vendor fault does not: the vendor-start run states it", "ws-1",
			health.FaultLine{ID: "f-3", Kind: health.KindVendorStartRetrying, Cell: health.FaultCell{Status: health.FaultStatusVendorFault, SubStatus: health.FaultSubStatusVendorRetry}},
			nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			roster := &recordingSidebar{}
			sink := testFaultSurfaces(&recordingFooter{}, roster, health.NewLoudFaults(dlog.NewTestLogger()))

			// Act
			sink.FaultOpened(tc.ws, tc.line)

			// Assert
			if !reflect.DeepEqual(roster.opened, tc.want) {
				t.Fatalf("roster opened = %v, want %v", roster.opened, tc.want)
			}
		})
	}
}

func TestTheFaultSinkPassesAWorkspaceFaultsCloseToTheRoster(t *testing.T) {
	// Arrange
	roster := &recordingSidebar{}
	sink := testFaultSurfaces(&recordingFooter{}, roster, health.NewLoudFaults(dlog.NewTestLogger()))

	// Act
	sink.FaultClosed("ws-1", "f-1")

	// Assert
	if !reflect.DeepEqual(roster.closed, []string{"f-1"}) {
		t.Fatalf("roster closed = %v, want the one fault", roster.closed)
	}
}

func TestTheFaultSinkDrawsEachFaultWhereHealthSays(t *testing.T) {
	tests := []struct {
		name     string
		ws       ids.WorkspaceID
		line     health.FaultLine
		wantLoud []string
	}{
		{"a daemon-scoped fault with a loud line stands on the footer and is loud",
			"", health.FaultLine{ID: "f-1", Kind: health.KindDeployFailed, Loud: "deploy failed: build: x"}, []string{"f-1"}},
		{"a daemon-scoped fault with no loud line stands on the footer alone",
			"", health.FaultLine{ID: "f-2", Kind: health.KindPromptsDirMissing}, nil},
		{"a workspace fault is never loud",
			"ws-1", health.FaultLine{ID: "f-3", Kind: health.KindDeployFailed, Loud: "deploy failed: build: x"}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := &recordingFooter{}
			loud := health.NewLoudFaults(dlog.NewTestLogger())
			sink := testFaultSurfaces(f, &recordingSidebar{}, loud)

			// Act
			sink.FaultOpened(tc.ws, tc.line)

			// Assert
			if len(f.opened) != 1 || f.opened[0] != string(tc.line.ID) {
				t.Fatalf("footer opened = %v, want the one fault", f.opened)
			}
			if got := loudIDs(loud); !reflect.DeepEqual(got, tc.wantLoud) {
				t.Fatalf("loud faults = %v, want %v", got, tc.wantLoud)
			}
		})
	}
}

func TestTheFaultSinkRetractsFromEmacsOnlyWhatWasLoud(t *testing.T) {
	tests := []struct {
		name     string
		line     health.FaultLine
		wantLoud []string
	}{
		{"a loud fault is retracted from Emacs's set",
			health.FaultLine{ID: "f-1", Kind: health.KindDeployFailed, Loud: "deploy failed: build: x"}, []string{}},
		{"a fault that was never loud is retracted from the footer alone",
			health.FaultLine{ID: "f-2", Kind: health.KindPromptsDirMissing}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := &recordingFooter{}
			loud := health.NewLoudFaults(dlog.NewTestLogger())
			sink := testFaultSurfaces(f, &recordingSidebar{}, loud)
			sink.FaultOpened("", tc.line)

			// Act
			sink.FaultClosed("", tc.line.ID)

			// Assert
			if len(f.closed) != 1 || f.closed[0] != string(tc.line.ID) {
				t.Fatalf("footer closed = %v, want the one fault", f.closed)
			}
			if got := loudIDs(loud); !reflect.DeepEqual(got, tc.wantLoud) {
				t.Fatalf("loud faults = %v, want %v", got, tc.wantLoud)
			}
		})
	}
}

// loudIDs answers the standing loud faults' ids, nil when none was ever
// published.
func loudIDs(l *health.LoudFaults) []string {
	latest, ok := l.Topic().Latest()
	if !ok {
		return nil
	}
	out := []string{}
	for _, f := range latest.GetFaults() {
		out = append(out, f.GetFaultId())
	}
	return out
}

// failedBuildLine is a failed deploy's daemon-scoped fault line.
func failedBuildLine(id ids.FaultID) health.FaultLine {
	record := faultstate.Fault{Kind: health.KindDeployFailed, Evidence: health.DeployFailure{
		Step: health.DeployStepBuild, BuildStep: "webapp", Detail: "tsc"}.Evidence()}
	return health.FaultLine{ID: id, Kind: health.KindDeployFailed, Record: record, Loud: health.FaultLoudLine(record, true)}
}

func TestTheFaultSinkTellsEmacsExactlyTheLoudFaults(t *testing.T) {
	tests := []struct {
		name string
		ws   ids.WorkspaceID
		line health.FaultLine
		want []string
	}{
		{"a failed deploy is told", "", failedBuildLine("f-1"), []string{"f-1"}},
		{"a daemon-scoped fault with no loud line is not", "",
			health.FaultLine{ID: "f-2", Kind: health.KindPromptsDirMissing}, nil},
		{"a workspace fault is not", "ws-1", failedBuildLine("f-3"), nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			loud := health.NewLoudFaults(dlog.NewTestLogger())
			sink := testFaultSurfaces(&recordingFooter{}, &recordingSidebar{}, loud)

			// Act
			sink.FaultOpened(tc.ws, tc.line)

			// Assert
			if got := loudIDs(loud); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("loud faults = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestTheFaultSinkRetractsAClosedFaultFromEmacs(t *testing.T) {
	// Arrange
	loud := health.NewLoudFaults(dlog.NewTestLogger())
	sink := testFaultSurfaces(&recordingFooter{}, &recordingSidebar{}, loud)
	sink.FaultOpened("", failedBuildLine("f-1"))

	// Act
	sink.FaultClosed("", "f-1")

	// Assert
	if got := loudIDs(loud); got == nil || len(got) != 0 {
		t.Fatalf("loud faults = %v, want the empty set published", got)
	}
}

// recordingSink records the faults it is told of, in order.
type recordingSink struct{ events []string }

func (r *recordingSink) FaultOpened(ws ids.WorkspaceID, line health.FaultLine) {
	r.events = append(r.events, "open "+string(ws)+" "+string(line.ID))
}

func (r *recordingSink) FaultClosed(ws ids.WorkspaceID, id ids.FaultID) {
	r.events = append(r.events, "close "+string(ws)+" "+string(id))
}

func TestFaultSinksTellEverySinkOfEachFault(t *testing.T) {
	// Arrange
	a, b := &recordingSink{}, &recordingSink{}
	sinks := faultSinks{a, b}

	// Act
	sinks.FaultOpened("ws-1", health.FaultLine{ID: "f-1"})
	sinks.FaultClosed("ws-1", "f-1")

	// Assert
	want := []string{"open ws-1 f-1", "close ws-1 f-1"}
	if !slices.Equal(a.events, want) || !slices.Equal(b.events, want) {
		t.Fatalf("sinks told %v and %v, want both %v", a.events, b.events, want)
	}
}
