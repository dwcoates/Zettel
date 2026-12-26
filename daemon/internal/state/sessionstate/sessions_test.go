package sessionstate

import (
	"reflect"
	"testing"

	"zettel/daemon/internal/ids"
)

func TestByWorkspace(t *testing.T) {
	tests := []struct {
		name     string
		sessions []Session
		want     map[ids.WorkspaceID]Session
	}{
		{name: "no sessions", sessions: nil, want: map[ids.WorkspaceID]Session{}},
		{
			name:     "each session under its own workspace",
			sessions: []Session{{Workspace: "a", VendorSessionID: "va"}, {Workspace: "b", VendorSessionID: "vb"}},
			want:     map[ids.WorkspaceID]Session{"a": {Workspace: "a", VendorSessionID: "va"}, "b": {Workspace: "b", VendorSessionID: "vb"}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := ByWorkspace(tc.sessions)

			// Assert
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ByWorkspace = %+v, want %+v", got, tc.want)
			}
		})
	}
}
