package checkoutscans

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/reposcans/internal/repofiles"
)

// sources is every file of the checkout at root git does not ignore, links
// included, relative to root and "/"-separated, in order. A linked worktree's
// .git and any installed node_modules are no sources, whatever git's list says
// of a tree outside the checkout (a test's own).
func sources(root string) ([]string, error) {
	var out []string
	err := repofiles.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".git" || d.Name() == "node_modules" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		out = append(out, filepath.ToSlash(rel))
		return nil
	})
	slices.Sort(out)
	return out, err
}

// realSources is the checkout's root and its sources, failing the test when
// there are none.
func realSources(t *testing.T) (string, []string) {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	files, err := sources(root)
	if err != nil {
		t.Fatalf("list the checkout's sources: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("the checkout lists no source; the scan would read nothing")
	}
	return root, files
}

// read is the text of root's file rel.
func read(root, rel string) (string, error) {
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	return string(b), err
}

// plant writes files, by relative path, under a directory of the test's own.
func plant(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// runCheck runs one of the checkout's own checks at root, handing it files as a
// list, one per line, in a file of its own: argv names the program, then its
// arguments up to the list. It answers everything the check wrote and its
// error.
func runCheck(t *testing.T, root string, files []string, bound time.Duration, argv ...string) (string, error) {
	t.Helper()
	list := filepath.Join(t.TempDir(), "sources")
	if err := os.WriteFile(list, []byte(strings.Join(files, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return bounded(root, bound, append(slices.Clone(argv), list, root)...)
}

// bounded runs argv in dir and answers all it wrote and its error. At bound its
// whole process group is killed, since a check's own grep holds the output open
// after the check itself is gone, and the error says so.
func bounded(dir string, bound time.Duration, argv ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), bound)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// A killed group's output closes at once, so this only bounds a process
	// that left the group.
	cmd.WaitDelay = bound
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return string(out), fmt.Errorf("%s did not answer within %s: %w", strings.Join(argv, " "), bound, errors.Join(ctx.Err(), err))
	}
	return string(out), err
}

// inDir reports whether one of rel's directories is named name.
func inDir(rel, name string) bool {
	return slices.Contains(strings.Split(path.Dir(rel), "/"), name)
}

func TestBounded(t *testing.T) {
	tests := []struct {
		name, script string
		bound        time.Duration
		wantOut      string
		wantErr      string
	}{
		{name: "a check that passes answers what it wrote", script: "echo clean", bound: 5 * time.Second, wantOut: "clean\n"},
		{name: "a check that fails answers both streams and its status", script: "echo out; echo why >&2; exit 3", bound: 5 * time.Second,
			wantOut: "out\nwhy\n", wantErr: "exit status 3"},
		// Only the child holds the output open, so killing the shell alone
		// would wait out the child.
		{name: "a check whose child hangs is cut off at its bound", script: "echo begun; /bin/sleep 300; true", bound: 200 * time.Millisecond,
			wantOut: "begun\n", wantErr: "did not answer within 200ms"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			out, err := bounded(t.TempDir(), tt.bound, "/bin/sh", "-c", tt.script)

			// Assert
			if out != tt.wantOut {
				t.Errorf("output = %q, want %q", out, tt.wantOut)
			}
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("err = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if errors.Is(err, exec.ErrWaitDelay) {
				t.Fatalf("err = %v: a process of the check outlived its kill", err)
			}
		})
	}
}

func TestSources(t *testing.T) {
	// Arrange
	root := plant(t, map[string]string{
		"b.go": "", "a/c.sh": "", ".githooks/pre-commit": "",
		"node_modules/x/i.js": "", "a/node_modules/y/i.js": "", ".git": "gitdir: elsewhere",
	})

	// Act
	got, err := sources(root)

	// Assert
	want := []string{".githooks/pre-commit", "a/c.sh", "b.go"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("sources = %v, %v; want %v", got, err, want)
	}
}

func TestSourcesNamesAnUnreadableTree(t *testing.T) {
	// Act
	_, err := sources(filepath.Join(t.TempDir(), "gone"))

	// Assert
	if err == nil {
		t.Fatal("sources of a missing root answered no error, want the walk's failure")
	}
}
