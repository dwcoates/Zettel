// Package gowork holds the repository's Go workspace (go.work) to deciding
// nothing a module compiles.
//
// The workspace exists so that a package several modules import is compiled
// once for all of them. A reuse key and a deploy's source id read a module's
// own go.mod and go.sum and never go.work, which is right only while building
// in the workspace compiles the source, at the versions and under the language
// version, that building the module alone would. Check is that condition for
// what the modules STATE, asked at the start of every run. That a module states
// everything it needs is the other half, asked of every listing a reuse key is
// made from: a module listed alone fails when it does not (reuse.ExecGoList,
// GOWORK=off), and one listed with the others is held to it by Stated.Check.
package gowork

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"zettel/testrun/internal/command"
)

// File is the workspace's file, at the repository's root.
const File = "go.work"

// sumFile holds the checksums the workspace needs beyond its modules' own.
const sumFile = File + ".sum"

// Selector answers the version the workspace at repo selects of every module
// it builds from, by module path; a module of the workspace itself has "".
type Selector func(repo string) (map[string]string, error)

// selectLimit bounds the workspace's `go list -m all`, a run's first listing
// and so the one that downloads after a dependency change. MEASURED 2026-12-23:
// 0.8s with an empty module cache, 10 to 50ms with a full one; a full run slows
// a wait-bound step about 7x.
var selectLimit = command.Limit{Expected: 5600 * time.Millisecond, Bound: 16 * time.Second}

// InCopy calls list with the path of a copy of the workspace at repo, for one
// go command to list in (GOWORK), and removes it.
//
// THE COPY NAMES THE MODULES WHERE THEY STAND, and holds go.work.sum. The go
// command writes each checksum go.work.sum lacks into the file beside the
// go.work it reads and says nothing, so listing the checkout's own would change
// the checkout and hide what it lacks.
func InCopy(repo string, list func(file string) error) (err error) {
	w, err := readWorkspace(repo)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "gowork-")
	if err != nil {
		return fmt.Errorf("gowork: make a place for %s's copy: %w", File, err)
	}
	defer func() {
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			err = errors.Join(err, fmt.Errorf("gowork: remove %s's copy: %w", File, rmErr))
		}
	}()
	lines := []string{"go " + w.goVersion}
	for _, d := range w.other {
		lines = append(lines, strings.Join(d, " "))
	}
	for _, d := range w.dirs {
		lines = append(lines, "use "+strconv.Quote(filepath.Join(repo, d)))
	}
	if err := os.WriteFile(filepath.Join(dir, File), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return fmt.Errorf("gowork: copy %s: %w", File, err)
	}
	sums, err := readSums(repo)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, sumFile), sums, 0o644); err != nil {
		return fmt.Errorf("gowork: copy %s: %w", sumFile, err)
	}
	return list(filepath.Join(dir, File))
}

// ExecSelect is Selector over the real `go list -m all`, in a copy of the
// workspace (InCopy): a checksum the go command adds to it is one go.work.sum
// lacks, and is the error.
func ExecSelect(repo string) (map[string]string, error) {
	var out []byte
	err := InCopy(repo, func(file string) error {
		sums, err := readSums(filepath.Dir(file))
		if err != nil {
			return err
		}
		out, err = command.Output(command.Call{
			What: "list the workspace's module versions", Limit: selectLimit, Dir: repo,
			Env:  append(os.Environ(), "GOWORK="+file, "GOFLAGS=", "GOENV=off"),
			Name: "go", Args: []string{"list", "-m", "-f", "{{.Path}} {{.Version}}", "all"},
		})
		if err != nil {
			return fmt.Errorf("gowork: %w", err)
		}
		after, err := readSums(filepath.Dir(file))
		if err != nil {
			return err
		}
		if !bytes.Equal(sums, after) {
			return fmt.Errorf("gowork: %s lacks checksums the workspace needs; run `go list -m all` at the repository's root and commit the file", sumFile)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	selected := map[string]string{}
	for line := range strings.Lines(string(out)) {
		path, version, _ := strings.Cut(strings.TrimSpace(line), " ")
		if path != "" {
			selected[path] = version
		}
	}
	return selected, nil
}

// readSums reads the go.work.sum in dir, empty when there is none: a workspace
// whose modules' own sums cover it has no such file.
func readSums(dir string) ([]byte, error) {
	sums, err := os.ReadFile(filepath.Join(dir, sumFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("gowork: %w", err)
	}
	return sums, nil
}

// directive is one directive of a go.work or go.mod file, its block's verb
// repeated on each line of the block: "require", "example.com/m", "v1.0.0".
type directive []string

// parse reads the directives of a go.work or go.mod file.
func parse(data []byte) []directive {
	var out []directive
	block := ""
	for line := range strings.Lines(string(data)) {
		line, _, _ = strings.Cut(line, "//")
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
		case block != "" && fields[0] == ")":
			block = ""
		case block != "":
			out = append(out, append(directive{block}, fields...))
		case len(fields) == 2 && fields[1] == "(":
			block = fields[0]
		default:
			out = append(out, fields)
		}
	}
	return out
}

func read(path string) ([]directive, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("gowork: %w", err)
	}
	return parse(data), nil
}

// workspace is what go.work says: its Go version, its modules' directories
// relative to the repository, and every directive that is neither.
type workspace struct {
	goVersion string
	dirs      []string
	other     []directive
}

func readWorkspace(repo string) (workspace, error) {
	said, err := read(filepath.Join(repo, File))
	if err != nil {
		return workspace{}, err
	}
	var w workspace
	for _, d := range said {
		switch {
		case d[0] == "go" && len(d) == 2:
			w.goVersion = d[1]
		case d[0] == "use" && len(d) == 2:
			w.dirs = append(w.dirs, filepath.Clean(d[1]))
		default:
			w.other = append(w.other, d)
		}
	}
	if w.goVersion == "" || len(w.dirs) == 0 {
		return workspace{}, fmt.Errorf("gowork: %s names no Go version or no module", filepath.Join(repo, File))
	}
	return w, nil
}

// Files are the files, relative to the repository and slash-separated, that
// a go command building anywhere in the workspace reads of it: go.work and
// each of its modules' go.mod, with the sums beside them.
func Files(repo string) ([]string, error) {
	w, err := readWorkspace(repo)
	if err != nil {
		return nil, err
	}
	files := []string{File}
	sums := []string{sumFile}
	for _, dir := range w.dirs {
		files = append(files, filepath.ToSlash(filepath.Join(dir, "go.mod")))
		sums = append(sums, filepath.ToSlash(filepath.Join(dir, "go.sum")))
	}
	for _, sum := range sums {
		switch _, err := os.Lstat(filepath.Join(repo, filepath.FromSlash(sum))); {
		case err == nil:
			files = append(files, sum)
		case !errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("gowork: %w", err)
		}
	}
	return files, nil
}

// Check refuses a workspace at repo that builds something a module's own
// go.mod does not state, naming every way it does:
//
//   - go.work or a module of it carrying a directive that reaches past that
//     module: a toolchain, a godebug, an exclusion, a replacement by anything
//     but another module of the workspace;
//   - a module naming another Go version than go.work, whose version settles
//     the runtime defaults of every program built in the workspace;
//   - a module requiring another version of a dependency than the one the
//     workspace selects.
func Check(repo string, selector Selector) error {
	work, err := readWorkspace(repo)
	if err != nil {
		return err
	}
	var problems []error
	problem := func(format string, args ...any) { problems = append(problems, fmt.Errorf(format, args...)) }

	for _, d := range work.other {
		problem("%s says %q; it may hold only go and use", File, strings.Join(d, " "))
	}

	selected, err := selector(repo)
	if err != nil {
		return errors.Join(append(problems, err)...)
	}
	for _, dir := range work.dirs {
		rel := filepath.Join(dir, "go.mod")
		mod, err := read(filepath.Join(repo, rel))
		if err != nil {
			problems = append(problems, err)
			continue
		}
		for _, d := range mod {
			said := strings.Join(d, " ")
			switch d[0] {
			case "module":
			case "go":
				if d[1] != work.goVersion {
					problem("%s says %q; %s says go %s, and the two must agree", rel, said, File, work.goVersion)
				}
			case "require":
				version, known := selected[d[1]]
				if !known {
					problem("%s says %q, which the workspace does not build from; run `go mod tidy` there", rel, said)
				} else if version != "" && version != d[2] {
					problem("%s says %q; the workspace selects %s, so require that version in every module that names it", rel, said, version)
				}
			case "replace":
				if at := slices.Index(d, "=>"); at < 0 || at != len(d)-2 || !slices.Contains(work.dirs, filepath.Join(dir, d[at+1])) {
					problem("%s says %q; it may replace a module only by the directory of another module of %s", rel, said, File)
				}
			default:
				problem("%s says %q, which reaches every module of the workspace", rel, said)
			}
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("gowork: building in the workspace would differ from building a module alone:\n%w", errors.Join(problems...))
	}
	return nil
}
