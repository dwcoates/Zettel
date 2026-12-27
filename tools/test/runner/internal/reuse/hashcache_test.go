package reuse

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"

	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/confine/confinetest"
)

// cacheTree is a checkout with every kind of thing a key reads: nested
// trees, flat directories, links to a file and a directory and to nothing,
// an executable, generated and ignored paths, a config's transient bundle and
// generated protobuf code.
func cacheTree(t *testing.T) string {
	t.Helper()
	root := confinetest.WriteTree(t, map[string]string{
		"go.mod":                                 "module m",
		"pkg/a.go":                               "package pkg // uses Thing",
		"pkg/b.go":                               "package pkg",
		"pkg/run.sh":                             "#!/bin/sh",
		"pkg/sub/deep.go":                        "package sub",
		"pkg/gen/out.js":                         "built",
		"web/src/main.ts":                        "main",
		"web/src/deep/er/x.ts":                   "x",
		"web/node_modules/p/index.js":            "installed",
		"web/vitest.config.ts":                   "config",
		"web/dist/bundle.js":                     "ignored",
		"web/vitest.config.ts.timestamp-1-a.mjs": "bundled",
		"src/proto/gen/go/m/v1/thing.pb.go":      "// \tprotoc-gen-go v1.36.11\npackage mv1",
		"src/proto/gen/go/m/v1/other.pb.go":      "// \tprotoc-gen-go v1.36.11\npackage mv1",
	})
	chmod(t, root, "pkg/run.sh", 0o755)
	for link, target := range map[string]string{"pkg/link.go": "a.go", "web/src/dir": "deep", "web/src/dangling": "gone"} {
		if err := os.Symlink(target, filepath.Join(root, filepath.FromSlash(link))); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// setOf builds a set from its placements.
func setOf(t *testing.T, files, dirs, flats, trees, generated []string) *confine.InputSet {
	t.Helper()
	s := confine.NewInputSet()
	for _, k := range []struct {
		add   func(string) error
		paths []string
	}{{s.AddFile, files}, {s.AddDir, dirs}, {s.AddFlatDir, flats}, {s.AddTree, trees}, {s.AddGenerated, generated}} {
		for _, p := range k.paths {
			if err := k.add(p); err != nil {
				t.Fatal(err)
			}
		}
	}
	return s
}

// cacheEnv is what cacheTree is keyed with: an ignored list and bindings of
// one message, Thing.
func cacheEnv(t *testing.T, cache *HashCache) KeyEnv {
	t.Helper()
	set := &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{{
		Name: proto.String("m/v1/thing.proto"), Package: proto.String("m.v1"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Thing")}},
	}}}
	b, err := NewBindings([]string{"src/proto/gen/"}, map[string]*descriptorpb.FileDescriptorSet{"go": set, "ts": set})
	if err != nil {
		t.Fatal(err)
	}
	return KeyEnv{Cache: cache, Ignored: Ignored{".git/", "web/dist/"}, Bindings: b}
}

// cacheSets are sets that share paths, and place one path in different ways
// and beside different generated subtrees, so a part cached for one that did
// not answer for another would show.
func cacheSets(t *testing.T) map[string]*confine.InputSet {
	t.Helper()
	return map[string]*confine.InputSet{
		"a tree":                               setOf(t, nil, nil, nil, []string{"web"}, nil),
		"the tree less a generated subtree":    setOf(t, nil, nil, nil, []string{"web"}, []string{"web/node_modules"}),
		"the tree less a deep generated one":   setOf(t, nil, nil, nil, []string{"web"}, []string{"web/src/deep/er"}),
		"the tree beside another's generated":  setOf(t, nil, nil, nil, []string{"web"}, []string{"pkg/gen"}),
		"a tree inside it":                     setOf(t, nil, nil, nil, []string{"web/src"}, []string{"web/node_modules"}),
		"the whole checkout":                   setOf(t, nil, nil, nil, []string{"."}, []string{"pkg/gen", "web/node_modules"}),
		"a flat directory":                     setOf(t, nil, nil, []string{"pkg"}, nil, nil),
		"the flat directory less a generated":  setOf(t, nil, nil, []string{"pkg"}, nil, []string{"pkg/gen"}),
		"a listing":                            setOf(t, nil, []string{"pkg", "web", "."}, nil, nil, nil),
		"the listing less a generated subtree": setOf(t, nil, []string{"pkg", "web", "."}, nil, nil, []string{"pkg/gen", "web/node_modules"}),
		"files, links and an executable":       setOf(t, []string{"go.mod", "pkg/run.sh", "pkg/link.go", "web/src/dir", "web/src/dangling"}, nil, nil, nil, nil),
		"generated code and what names it":     setOf(t, []string{"src/proto/gen/go/m/v1/thing.pb.go"}, nil, []string{"pkg"}, nil, nil),
		"generated code nothing names":         setOf(t, []string{"go.mod"}, nil, nil, []string{"src/proto"}, nil),
		"every kind at once":                   setOf(t, []string{"go.mod"}, []string{"web"}, []string{"pkg"}, []string{"web/src", "src/proto"}, []string{"pkg/gen", "web/src/deep"}),
	}
}

// TestACachedKeyIsTheUncachedKey computes every set's key through one shared
// cache, twice and side by side, against the key that reads everything
// itself.
func TestACachedKeyIsTheUncachedKey(t *testing.T) {
	// Arrange
	root := cacheTree(t)
	sets := cacheSets(t)
	env := cacheEnv(t, NewHashCache())
	plain := env
	plain.Cache = nil
	want := map[string]Key{}
	for name, set := range sets {
		k, err := ComputeKeyCached(root, set, Facts{Suite: "s"}, plain)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		want[name] = k
	}

	// Act
	const rounds = 4
	got := make([]map[string]Key, rounds)
	errs := make([]error, rounds)
	var wg sync.WaitGroup
	for i := range rounds {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i] = map[string]Key{}
			for name, set := range sets {
				k, err := ComputeKeyCached(root, set, Facts{Suite: "s"}, env)
				if err != nil {
					errs[i] = err
					return
				}
				got[i][name] = k
			}
		}()
	}
	wg.Wait()

	// Assert
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	for _, keys := range got {
		for name, k := range keys {
			if k.Digest != want[name].Digest || !maps.Equal(k.Manifest, want[name].Manifest) {
				t.Errorf("%s: the cached key differs from the uncached one at %v", name, k.Manifest.Changed(want[name].Manifest))
			}
		}
	}
	seen := map[string]string{}
	for name, k := range want {
		if other, dup := seen[k.Digest]; dup && !(strings.HasPrefix(name, "the tree beside") || strings.HasPrefix(other, "the tree beside")) {
			t.Errorf("%q and %q key alike, so the sets prove less than they name", name, other)
		}
		seen[k.Digest] = name
	}
}

// TestAWalkHashesWhatItsDeclarationNames pins the manifest itself of a tree
// with a link, a generated subtree and an ignored one, so the cached and the
// uncached walk cannot drift from it together.
func TestAWalkHashesWhatItsDeclarationNames(t *testing.T) {
	// Arrange
	root := cacheTree(t)
	set := setOf(t, nil, nil, nil, []string{"web"}, []string{"web/node_modules"})
	env := cacheEnv(t, NewHashCache())

	// Act
	m, err := fullManifest(root, set, Facts{}, env)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"@suite", "web/", "web/src/", "web/src/dangling", "web/src/deep/", "web/src/deep/er/", "web/src/deep/er/x.ts",
		"web/src/dir", "web/src/main.ts", "web/vitest.config.ts", "web/vitest.config.ts.timestamp-1-a.mjs"}
	got := sortedKeys(m)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("entries = %q, want %q", got, want)
	}
	for name, v := range map[string]string{"web/": "dir d:src f:vitest.config.ts", "web/src/": "dir d:deep f:main.ts l:dangling l:dir", "web/src/dir": "link deep"} {
		if m[name] != v {
			t.Errorf("%s = %q, want %q", name, m[name], v)
		}
	}
}

func TestAppearedIsWhatTheEarlierListingsDidNotHold(t *testing.T) {
	// Arrange: the earlier cache read web/ alone.
	root := confinetest.WriteTree(t, map[string]string{"web/a.ts": "a", "web/src/b.ts": "b"})
	web := setOf(t, nil, nil, nil, []string{"web"}, nil)
	read := func() *HashCache {
		c := NewHashCache()
		if _, err := ComputeKeyCached(root, web, Facts{}, KeyEnv{Cache: c}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	before := read()
	for p, body := range map[string]string{"web/x.log": "x", "web/dist/out.js": "o", "web/dist/more/n.js": "n"} {
		write(t, root, p, body)
	}
	after := read()
	tests := []struct {
		name       string
		before     *HashCache
		top, below []string
	}{
		{name: "since a read", before: before, top: []string{"web/dist/", "web/x.log"}, below: []string{"web/dist/more/", "web/dist/more/n.js", "web/dist/out.js"}},
		{name: "since the same state", before: after},
		{name: "since nothing was read", below: []string{"web/a.ts", "web/dist/", "web/dist/more/", "web/dist/more/n.js", "web/dist/out.js", "web/src/", "web/src/b.ts", "web/x.log"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			top, below := after.appeared(tt.before)

			// Assert
			if !slices.Equal(top, tt.top) || !slices.Equal(below, tt.below) {
				t.Fatalf("appeared = %q and %q, want %q and %q", top, below, tt.top, tt.below)
			}
		})
	}
}

func TestACacheOfAnotherIgnoredListAnswersFromTheSameReads(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{"web/a.ts": "a"})
	web := setOf(t, nil, nil, nil, []string{"web"}, nil)
	want, err := ComputeKeyCached(root, web, Facts{}, KeyEnv{})
	if err != nil {
		t.Fatal(err)
	}
	write(t, root, "web/x.log", "x")
	c := NewHashCache()
	if _, err := ComputeKeyCached(root, web, Facts{}, KeyEnv{Cache: c}); err != nil {
		t.Fatal(err)
	}
	write(t, root, "web/a.ts", "edited after the first read")
	write(t, root, "web/late.ts", "listed by no read of the cache")

	// Act
	got, err := ComputeKeyCached(root, web, Facts{}, KeyEnv{Cache: c.ignoring(), Ignored: Ignored{"web/x.log"}})

	// Assert
	if err != nil || got.Digest != want.Digest {
		t.Fatalf("key = %s, %v, want %s: what the cache read, less what is now ignored", got.Digest, err, want.Digest)
	}
}

// TestAFailedReadIsNotCached fails a key's read, repairs the checkout, and
// asks the same cache again.
func TestAFailedReadIsNotCached(t *testing.T) {
	tests := []struct {
		name string
		set  func(t *testing.T) *confine.InputSet
	}{
		{name: "a file", set: func(t *testing.T) *confine.InputSet { return setOf(t, []string{"late/x"}, nil, nil, nil, nil) }},
		{name: "a listing", set: func(t *testing.T) *confine.InputSet { return setOf(t, nil, []string{"late"}, nil, nil, nil) }},
		{name: "a flat directory", set: func(t *testing.T) *confine.InputSet { return setOf(t, nil, nil, []string{"late"}, nil, nil) }},
		{name: "a tree", set: func(t *testing.T) *confine.InputSet { return setOf(t, nil, nil, nil, []string{"late"}, nil) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			root := confinetest.WriteTree(t, map[string]string{"go.mod": "module m"})
			env := KeyEnv{Cache: NewHashCache()}
			_, err := ComputeKeyCached(root, tt.set(t), Facts{}, env)
			var missing *MissingInputError
			if !errors.As(err, &missing) || !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("err = %v, want a MissingInputError", err)
			}
			write(t, root, "late/x", "here now")

			// Act
			got, err := ComputeKeyCached(root, tt.set(t), Facts{}, env)

			// Assert
			if err != nil {
				t.Fatalf("the same cache still fails: %v", err)
			}
			if want := mustKey(t, root, tt.set(t), Facts{}); got.Digest != want.Digest {
				t.Fatalf("key = %s, want %s", got.Short(), want.Short())
			}
		})
	}
}

// TestAnUnreadableFileInATreeFailsTheKeyAndIsNotCached is the read that fails
// after its lstat and its directory's listing succeeded and were kept.
func TestAnUnreadableFileInATreeFailsTheKeyAndIsNotCached(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{"prompts/p.txt": "brief"})
	set := setOf(t, nil, nil, nil, []string{"prompts"}, nil)
	env := KeyEnv{Cache: NewHashCache()}
	chmod(t, root, "prompts/p.txt", 0o000)
	_, err := ComputeKeyCached(root, set, Facts{}, env)
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "prompts/p.txt") {
		t.Fatalf("err = %v, want the refused read of prompts/p.txt", err)
	}
	chmod(t, root, "prompts/p.txt", 0o644)

	// Act
	_, err = ComputeKeyCached(root, set, Facts{}, env)

	// Assert
	if err != nil {
		t.Fatalf("the same cache still fails: %v", err)
	}
}

// TestACacheAnswersFromItsPhasesFirstRead pins what makes a cache one
// phase's: an edit after its first read is not seen through it, and is seen
// by the next phase's.
func TestACacheAnswersFromItsPhasesFirstRead(t *testing.T) {
	// Arrange
	root := confinetest.WriteTree(t, map[string]string{"prompts/p.txt": "brief"})
	set := setOf(t, nil, nil, nil, []string{"prompts"}, nil)
	phase := KeyEnv{Cache: NewHashCache()}
	before, err := ComputeKeyCached(root, set, Facts{}, phase)
	if err != nil {
		t.Fatal(err)
	}
	write(t, root, "prompts/p.txt", "edited")

	// Act
	same, err := ComputeKeyCached(root, set, Facts{}, phase)
	next, err2 := ComputeKeyCached(root, set, Facts{}, KeyEnv{Cache: NewHashCache()})

	// Assert
	if err := errors.Join(err, err2); err != nil {
		t.Fatal(err)
	}
	if same.Digest != before.Digest || next.Digest == before.Digest {
		t.Fatalf("keys = %s, %s in its phase and %s in the next; want the first two alike and the last moved", before.Short(), same.Short(), next.Short())
	}
}

func TestACacheUsedForASecondPhaseIsABug(t *testing.T) {
	tests := []struct {
		name string
		repo string
		env  KeyEnv
	}{
		{name: "another checkout", repo: "/other"},
		{name: "another ignored list", repo: "/repo", env: KeyEnv{Ignored: Ignored{"dist/"}}},
		{name: "other bindings", repo: "/repo", env: KeyEnv{Bindings: &Bindings{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c := NewHashCache()
			c.bind("/repo", KeyEnv{})
			c.bind("/repo", KeyEnv{})
			defer func() {
				if r := recover(); r == nil || !strings.Contains(r.(string), "one cache lives for one phase") {
					t.Fatalf("recovered %v, want the shared cache refused", r)
				}
			}()

			// Act
			c.bind(tt.repo, tt.env)
		})
	}
}

func TestOnePhaseKeysGeneratedCodeByItsBytesAndByItsSymbols(t *testing.T) {
	// Arrange: two units of one phase read the same trees, one of them keyed
	// on the generated code's bytes.
	root, set := bindingTree(t, "package src\n")
	b := mustBindings(t, bindingSet("id"))
	alone := map[bool]Key{}
	for _, byBytes := range []bool{false, true} {
		k, err := ComputeKeyCached(root, set, Facts{BindingBytes: byBytes}, KeyEnv{Bindings: b})
		if err != nil {
			t.Fatal(err)
		}
		alone[byBytes] = k
	}
	if alone[false].Digest == alone[true].Digest {
		t.Fatal("the bytes and the symbols key alike, so this tree tells nothing apart")
	}
	for _, order := range [][]bool{{false, true}, {true, false}} {
		t.Run(fmt.Sprintf("bytes first %v", order[0]), func(t *testing.T) {
			env := KeyEnv{Cache: NewHashCache(), Bindings: b}
			for _, byBytes := range order {
				// Act
				k, err := ComputeKeyCached(root, set, Facts{BindingBytes: byBytes}, env)

				// Assert
				if err != nil {
					t.Fatal(err)
				}
				if k.Digest != alone[byBytes].Digest {
					t.Errorf("by bytes %v: key = %s, want %s, its key without a cache", byBytes, k.Short(), alone[byBytes].Short())
				}
			}
		})
	}
}
