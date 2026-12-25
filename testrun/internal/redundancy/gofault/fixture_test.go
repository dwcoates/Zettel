package gofault

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// listed is `go list` over the fixture module, once per test binary: it
// compiles nothing but the standard packages the runtime imports.
var listed = sync.OnceValues(func() ([]Package, error) {
	dir, err := filepath.Abs("testdata/fixture")
	if err != nil {
		return nil, err
	}
	cmd := exec.Command("go", ListArgs([]string{"./..."})...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w\n%s", err, stderr.String())
	}
	return ParseList(bytes.NewReader(out))
})

func fixturePackages(t *testing.T) []Package {
	t.Helper()
	pkgs, err := listed()
	if err != nil {
		t.Fatal(err)
	}
	return pkgs
}

// rewriteOf lays out the faults of one source file standing alone as the
// fixture's package, answering them and the rewritten text.
func rewriteOf(t *testing.T, src string) (*Schema, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "p.go")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	var pkgs []Package
	for _, p := range fixturePackages(t) {
		if p.ImportPath == "fixture" {
			p.Dir, p.GoFiles = dir, []string{"p.go"}
			p.ImportPath = "fixture/p"
		}
		pkgs = append(pkgs, p)
	}
	s, err := Build("fixture", dir, pkgs)
	if err != nil {
		t.Fatal(err)
	}
	return s, string(s.overlay[path])
}

func ops(s *Schema) []string {
	var out []string
	for _, f := range s.Faults {
		out = append(out, f.Op)
	}
	return out
}

// program is the fixture's program built from its schema, once.
var program = sync.OnceValues(func() (built, error) {
	pkgs, err := listed()
	if err != nil {
		return built{}, err
	}
	dir, err := filepath.Abs("testdata/fixture")
	if err != nil {
		return built{}, err
	}
	s, err := Build("fixture", dir, pkgs)
	if err != nil {
		return built{}, err
	}
	work, err := os.MkdirTemp("", "gofault-fixture-")
	if err != nil {
		return built{}, err
	}
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return built{}, err
	}
	ov, err := s.WriteOverlay(strings.TrimSpace(string(root)), work)
	if err != nil {
		return built{}, err
	}
	b := built{schema: s, work: work, bin: filepath.Join(work, "fixture")}
	cmd := exec.Command("go", "build", "-buildvcs=false", "-overlay", ov, "-o", b.bin, ".")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		return built{}, fmt.Errorf("build the fixture: %w\n%s", err, out)
	}
	return b, nil
})

type built struct {
	schema    *Schema
	work, bin string
}

func TestMain(m *testing.M) {
	code := m.Run()
	if b, err := program(); err == nil {
		os.RemoveAll(b.work)
	}
	os.Exit(code)
}

// answers runs the fixture's program with the faults active, reading the
// answers it prints by function name.
func (b built) answers(t *testing.T, env ...string) (map[string]any, error) {
	t.Helper()
	cmd := exec.Command(b.bin)
	cmd.Env = append(os.Environ(), env...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, stderr.String())
	}
	got := map[string]any{}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("read %q: %v", out, err)
	}
	return got, nil
}
