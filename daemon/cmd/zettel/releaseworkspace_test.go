package main

import (
	"slices"
	"testing"

	"zettel/daemon/internal/ids"
)

func TestReleaseInOrder(t *testing.T) {
	cases := []struct {
		name    string
		holders []string
		want    []string
	}{
		{name: "each holder is told once, in the order given", holders: []string{"fleet", "server", "footer"}, want: []string{"fleet ws-1", "server ws-1", "footer ws-1"}},
		{name: "no holder", holders: nil, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			var told []string
			var releases []func(ids.WorkspaceID)
			for _, holder := range tc.holders {
				releases = append(releases, func(ws ids.WorkspaceID) { told = append(told, holder+" "+string(ws)) })
			}

			// Act.
			releaseInOrder(releases...)("ws-1")

			// Assert.
			if !slices.Equal(told, tc.want) {
				t.Fatalf("told = %q, want %q", told, tc.want)
			}
		})
	}
}

// releasingServer is a push target that records what it is told to release.
type releasingServer struct {
	serverPushTarget
	released []ids.WorkspaceID
}

func (r *releasingServer) ReleaseWorkspace(ws ids.WorkspaceID) { r.released = append(r.released, ws) }

func TestServerForwarderCarriesAReleaseToTheBoundServer(t *testing.T) {
	// Arrange.
	target := &releasingServer{}
	f := &serverForwarder{}
	f.Bind(target)

	// Act.
	f.ReleaseWorkspace("ws-1")

	// Assert.
	if want := []ids.WorkspaceID{"ws-1"}; !slices.Equal(target.released, want) {
		t.Fatalf("released = %q, want %q", target.released, want)
	}
}
