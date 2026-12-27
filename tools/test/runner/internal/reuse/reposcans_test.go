package reuse

import (
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/confine/confinetest"
	"zettel/testrun/roster"
)

// TestALandingRerunsOnlyTheRepoScansItCanAffect keys the roster's real
// repo-scans declarations over a tree holding every input they name: a change
// moves the key of each package that declares it, and no other's. The root
// package and checkoutscans declare the whole checkout, so each change moves
// both. It covers
// the declared trees alone: what a package links, generated code included, is
// keyed beside them, so a changed message also reruns the wire decoders
// (TestAChangedMessageRerunsAScanOfEveryRegisteredOne).
func TestALandingRerunsOnlyTheRepoScansItCanAffect(t *testing.T) {
	suite, ok := roster.Lookup("repo-scans")
	if !ok || suite.Reuse == nil {
		t.Fatal("the roster has no repo-scans suite declaring its inputs")
	}
	files := map[string]string{"docs/x.md": "prose", "src/daemon/AGENTS.md": "prose", "src/services/learn/AGENTS.md": "prose",
		"src/services/learn/probe.txt": "before", "webapp/style.css": "a {}"}
	for _, inputs := range suite.Reuse.Units {
		for _, p := range inputs {
			if p == "./" {
				continue
			}
			if strings.HasSuffix(p, "/") {
				p += "probe.txt"
			}
			files[p] = "before"
		}
	}
	for _, dirs := range suite.Reuse.Markdown {
		for _, dir := range dirs {
			files[strings.TrimPrefix(dir+"probe.md", "./")] = "before"
		}
	}
	tests := []struct {
		name, change string
		want         []string
	}{
		{name: "prose no scan names", change: "docs/x.md", want: []string{".", "checkoutscans"}},
		{name: "prose a scan holds to the code", change: "src/services/resources/AGENTS.md", want: []string{".", "agreements", "checkoutscans"}},
		{name: "prose beside code a scan reads", change: "src/daemon/AGENTS.md", want: []string{".", "checkoutscans"}},
		{name: "prose beside a Go system's code", change: "src/services/learn/AGENTS.md", want: []string{".", "checkoutscans"}},
		{name: "a brief's Markdown", change: "harness/prompts/probe.md", want: []string{".", "checkoutscans", "daemonrules"}},
		{name: "a webapp file outside its sources", change: "webapp/style.css", want: []string{".", "checkoutscans"}},
		{name: "a webapp source", change: "src/webapp/src/probe.txt", want: []string{".", "checkoutscans", "selection"}},
		{name: "a file of the daemon", change: "src/daemon/probe.txt", want: []string{".", "checkoutscans", "daemonrules", "goscans", "internal/sourcescan"}},
		{name: "a daemon integration test", change: "src/daemon/integration/probe.txt", want: []string{".", "checkoutscans", "daemonrules", "goscans", "internal/sourcescan", "selection"}},
		{name: "another Go system", change: "src/services/learn/probe.txt", want: []string{".", "checkoutscans", "daemonrules", "goscans"}},
		{name: "a Go module's go.mod", change: "src/services/learn/go.mod", want: []string{".", "checkoutscans", "daemonrules", "goscans", "selection"}},
		{name: "the contract", change: "src/proto/src/zettel/v1/endpoint_prune_storage.proto", want: []string{".", "agreements", "checkoutscans", "goscans"}},
		{name: "the elisp", change: "src/emacs/lisp/core.el", want: []string{".", "agreements", "checkoutscans", "selection", "wiredecoders"}},
		{name: "a brief", change: "harness/prompts/probe.txt", want: []string{".", "checkoutscans", "daemonrules"}},
		{name: "the metrics store's address", change: "src/metrics/store.json", want: []string{".", "agreements", "checkoutscans"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			repo := confinetest.WriteTree(t, files)
			keys := func() map[string]Key {
				out := map[string]Key{}
				for name := range suite.Reuse.Units {
					set := confine.NewInputSet()
					if err := addUnitDeclared(Deps{Repo: repo}, set, suite, name); err != nil {
						t.Fatal(err)
					}
					out[name] = mustKey(t, repo, set, Facts{})
				}
				return out
			}
			before := keys()
			write(t, repo, tt.change, "after")

			// Act
			after := keys()

			// Assert
			var moved []string
			for name := range suite.Reuse.Units {
				if before[name].Digest != after[name].Digest {
					moved = append(moved, name)
				}
			}
			slices.Sort(moved)
			if !slices.Equal(moved, tt.want) {
				t.Errorf("a change to %s moves the keys of %v, want %v", tt.change, moved, tt.want)
			}
		})
	}
}

// TestAChangedMessageRerunsAScanOfEveryRegisteredOne keys a source that finds
// messages through the registry, as the wire decoders' scan does: it names no
// message, so any change to one moves its key.
func TestAChangedMessageRerunsAScanOfEveryRegisteredOne(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{
		"gen/go/x/v1/x.pb.go": "package xv1\n",
		"src/use.go":          "package src\nvar files = protoregistry.GlobalFiles\n",
	})
	set := confine.NewInputSet()
	for _, tree := range []string{"gen", "src"} {
		if err := set.AddTree(tree); err != nil {
			t.Fatal(err)
		}
	}
	before := bindingKey(t, root, set, mustBindings(t, bindingSet("id")))

	// Act
	after := bindingKey(t, root, set, mustBindings(t, bindingSet("id", "added")))

	// Assert
	if before.Digest == after.Digest {
		t.Fatal("a field added to a registered message left the key unmoved")
	}
}
