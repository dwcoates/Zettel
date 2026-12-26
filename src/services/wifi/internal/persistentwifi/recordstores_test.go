package persistentwifi

import "testing"

// TestEveryPersistentWifiFileStoreIsAJSONRecord holds every file store of
// the package to the one shape: a hand-rolled store fails here.
func TestEveryPersistentWifiFileStoreIsAJSONRecord(t *testing.T) {
	cases := []struct {
		name string
		file func(path string) (gotPath string)
	}{
		{name: "the energy mode", file: func(p string) string { return EnergyFileStore{Path: p}.file().Path }},
		{name: "the stored mode", file: func(p string) string { return StoredModeFileStore{Path: p}.file().Path }},
		{name: "the WARP pause", file: func(p string) string { return WarpPauseFileStore{Path: p}.file().Path }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.file("/x/r.json"); got != "/x/r.json" {
				t.Fatalf("file().Path = %q, want the store's own path", got)
			}
		})
	}
}
