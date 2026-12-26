package gitlayout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// repo lays out a main worktree with one linked worktree, as git writes them,
// and answers the main worktree's and the linked one's directories.
func repo(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	main := filepath.Join(root, "main")
	linked := filepath.Join(root, "linked")
	admin := filepath.Join(main, ".git", "worktrees", "linked")
	for _, dir := range []string{admin, linked} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(linked, ".git"), []byte("gitdir: "+admin+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return main, linked
}

func TestLinkedWorktreeOf(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T) (dir, repoDir string)
		want    string
	}{
		{name: "a linked worktree of the repository", arrange: func(t *testing.T) (string, string) {
			main, linked := repo(t)
			return linked, main
		}},
		{name: "a directory with no .git", arrange: func(t *testing.T) (string, string) {
			main, _ := repo(t)
			return t.TempDir(), main
		}, want: "is no linked git worktree"},
		{name: "a .git file naming no gitdir", arrange: func(t *testing.T) (string, string) {
			main, linked := repo(t)
			if err := os.WriteFile(filepath.Join(linked, ".git"), []byte("nonsense\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			return linked, main
		}, want: "names no gitdir"},
		{name: "a worktree of another repository", arrange: func(t *testing.T) (string, string) {
			_, linked := repo(t)
			other, _ := repo(t)
			return linked, other
		}, want: "is a worktree of another repository"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir, repoDir := tt.arrange(t)

			// Act
			err := LinkedWorktreeOf(dir, repoDir)

			// Assert
			if tt.want == "" {
				if err != nil {
					t.Fatalf("LinkedWorktreeOf = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("LinkedWorktreeOf = %v, want an error saying %q", err, tt.want)
			}
		})
	}
}

// write puts BODY at PATH, making its directory.
func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// gitDirAt lays out DIR as a git directory, as `git init` writes one.
func gitDirAt(t *testing.T, dir string) {
	t.Helper()
	for _, sub := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(dir, "HEAD"), "ref: refs/heads/main\n")
	write(t, filepath.Join(dir, "config"), "[core]\n\trepositoryformatversion = 0\n\tbare = false\n")
}

// wholeRepo is repo with every file git's discovery reads: the main worktree's
// git directory, and the linked worktree's administrative one.
func wholeRepo(t *testing.T) (main, linked, admin string) {
	t.Helper()
	main, linked = repo(t)
	gitDirAt(t, filepath.Join(main, ".git"))
	admin = filepath.Join(main, ".git", "worktrees", "linked")
	write(t, filepath.Join(admin, "HEAD"), "ref: refs/heads/linked\n")
	write(t, filepath.Join(admin, "commondir"), "../..\n")
	return main, linked, admin
}

// remove deletes the file or directory at PATH.
func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.RemoveAll(path); err != nil {
		t.Fatal(err)
	}
}

// symlink makes PATH a symlink to TARGET, replacing what stood there.
func symlink(t *testing.T, target, path string) {
	t.Helper()
	remove(t, path)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func TestCommonDirAnswersTheRepositorysCommonDir(t *testing.T) {
	tests := []struct {
		name string
		// arrange answers the directory asked about and the common directory
		// expected, before canonicalization.
		arrange func(t *testing.T) (dir, want string)
	}{
		{name: "a main worktree", arrange: func(t *testing.T) (string, string) {
			main, _, _ := wholeRepo(t)
			return main, main + "/.git"
		}},
		{name: "a main worktree reached through a symlink", arrange: func(t *testing.T) (string, string) {
			main, _, _ := wholeRepo(t)
			link := filepath.Join(t.TempDir(), "link")
			symlink(t, main, link)
			return link, main + "/.git"
		}},
		{name: "a main worktree whose .git is a symlink", arrange: func(t *testing.T) (string, string) {
			dir, store := t.TempDir(), filepath.Join(t.TempDir(), "store")
			gitDirAt(t, store)
			symlink(t, store, filepath.Join(dir, ".git"))
			return dir, store
		}},
		{name: "a linked worktree", arrange: func(t *testing.T) (string, string) {
			main, linked, _ := wholeRepo(t)
			return linked, main + "/.git"
		}},
		{name: "a linked worktree whose gitdir is relative", arrange: func(t *testing.T) (string, string) {
			main, linked, _ := wholeRepo(t)
			write(t, filepath.Join(linked, ".git"), "gitdir: ../main/.git/worktrees/linked\n")
			return linked, main + "/.git"
		}},
		{name: "a linked worktree whose commondir is absolute", arrange: func(t *testing.T) (string, string) {
			main, linked, admin := wholeRepo(t)
			write(t, filepath.Join(admin, "commondir"), main+"/.git\n")
			return linked, main + "/.git"
		}},
		{name: "a relative commondir climbs from where the gitdir's symlink leads", arrange: func(t *testing.T) (string, string) {
			main, linked, admin := wholeRepo(t)
			link := filepath.Join(t.TempDir(), "admin")
			symlink(t, admin, link)
			write(t, filepath.Join(linked, ".git"), "gitdir: "+link+"\n")
			return linked, main + "/.git"
		}},
		{name: "a separate git directory", arrange: func(t *testing.T) (string, string) {
			dir, store := t.TempDir(), filepath.Join(t.TempDir(), "store")
			gitDirAt(t, store)
			write(t, filepath.Join(dir, ".git"), "gitdir: "+store+"\n")
			return dir, store
		}},
		{name: "a detached HEAD", arrange: func(t *testing.T) (string, string) {
			main, _, _ := wholeRepo(t)
			write(t, main+"/.git/HEAD", strings.Repeat("a1", 20)+"\n")
			return main, main + "/.git"
		}},
		{name: "a HEAD that is a symlink to an unborn branch", arrange: func(t *testing.T) (string, string) {
			main, _, _ := wholeRepo(t)
			symlink(t, "refs/heads/unborn", main+"/.git/HEAD")
			return main, main + "/.git"
		}},
		{name: "a repository with no config", arrange: func(t *testing.T) (string, string) {
			main, _, _ := wholeRepo(t)
			remove(t, main+"/.git/config")
			return main, main + "/.git"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir, common := tt.arrange(t)
			want, err := filepath.EvalSymlinks(common)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := CommonDir(dir)

			// Assert
			if err != nil || got != want {
				t.Fatalf("CommonDir = %q, %v; want %q", got, err, want)
			}
		})
	}
}

func TestCommonDirLeavesToGitWhatTheLayoutDoesNotSettle(t *testing.T) {
	// inMain answers a main worktree after BREAK changed its git directory.
	inMain := func(breakIt func(t *testing.T, gitDir string)) func(t *testing.T) string {
		return func(t *testing.T) string {
			main, _, _ := wholeRepo(t)
			breakIt(t, main+"/.git")
			return main
		}
	}
	// inLinked answers a linked worktree after BREAK changed it.
	inLinked := func(breakIt func(t *testing.T, linked, admin string)) func(t *testing.T) string {
		return func(t *testing.T) string {
			_, linked, admin := wholeRepo(t)
			breakIt(t, linked, admin)
			return linked
		}
	}
	tests := []struct {
		name    string
		arrange func(t *testing.T) string
		want    string
	}{
		{name: "a relative path", arrange: func(*testing.T) string { return "repo" }, want: "no clean absolute path"},
		{name: "a path that climbs", arrange: func(t *testing.T) string {
			main, _, _ := wholeRepo(t)
			return main + "/sub/.."
		}, want: "no clean absolute path"},
		{name: "a directory that is gone", arrange: func(t *testing.T) string { return filepath.Join(t.TempDir(), "gone") }, want: "is no worktree's top"},
		{name: "a directory below a worktree's top", arrange: func(t *testing.T) string {
			main, _, _ := wholeRepo(t)
			write(t, main+"/sub/file", "")
			return main + "/sub"
		}, want: "is no worktree's top"},
		{name: "a bare repository", arrange: func(t *testing.T) string {
			dir := t.TempDir()
			gitDirAt(t, dir)
			return dir
		}, want: "is no worktree's top"},
		{name: "an unreadable .git file", arrange: inLinked(func(t *testing.T, linked, _ string) {
			if err := os.Chmod(linked+"/.git", 0); err != nil {
				t.Fatal(err)
			}
		}), want: "cannot be read"},
		{name: "a .git file with no gitdir line", arrange: inLinked(func(t *testing.T, linked, _ string) { write(t, linked+"/.git", "nonsense\n") }), want: "names no gitdir"},
		{name: "a .git file with an empty gitdir", arrange: inLinked(func(t *testing.T, linked, _ string) { write(t, linked+"/.git", "gitdir: \n") }), want: "names no gitdir"},
		{name: "a gitdir that is gone", arrange: inLinked(func(t *testing.T, _, admin string) { remove(t, admin) }), want: "the git dir"},
		{name: "an empty commondir", arrange: inLinked(func(t *testing.T, _, admin string) { write(t, admin+"/commondir", "\n") }), want: "names nothing"},
		{name: "an unreadable commondir", arrange: inLinked(func(t *testing.T, _, admin string) {
			remove(t, admin+"/commondir")
			write(t, admin+"/commondir/file", "")
		}), want: "the commondir of"},
		{name: "a commondir that leads nowhere", arrange: inLinked(func(t *testing.T, _, admin string) { write(t, admin+"/commondir", "../../gone\n") }), want: "the common dir"},
		{name: "a linked worktree with no HEAD of its own", arrange: inLinked(func(t *testing.T, _, admin string) { remove(t, admin+"/HEAD") }), want: "no readable HEAD"},
		{name: "a git directory with no HEAD", arrange: inMain(func(t *testing.T, gitDir string) { remove(t, gitDir+"/HEAD") }), want: "no readable HEAD"},
		{name: "a HEAD naming no ref", arrange: inMain(func(t *testing.T, gitDir string) { write(t, gitDir+"/HEAD", "ref: heads/main\n") }), want: "names no ref and no commit"},
		{name: "a HEAD too short for a commit", arrange: inMain(func(t *testing.T, gitDir string) { write(t, gitDir+"/HEAD", "abc123\n") }), want: "names no ref and no commit"},
		{name: "a HEAD that is no hexadecimal", arrange: inMain(func(t *testing.T, gitDir string) { write(t, gitDir+"/HEAD", strings.Repeat("z", 40)+"\n") }), want: "names no ref and no commit"},
		{name: "a HEAD that is a symlink out of refs", arrange: inMain(func(t *testing.T, gitDir string) {
			elsewhere := filepath.Join(t.TempDir(), "HEAD")
			write(t, elsewhere, "ref: refs/heads/main\n")
			symlink(t, elsewhere, gitDir+"/HEAD")
		}), want: "is a symlink to no ref"},
		{name: "a git directory with no objects", arrange: inMain(func(t *testing.T, gitDir string) { remove(t, gitDir+"/objects") }), want: "no searchable objects"},
		{name: "a git directory whose refs cannot be searched", arrange: inMain(func(t *testing.T, gitDir string) {
			if err := os.Chmod(gitDir+"/refs", 0o600); err != nil {
				t.Fatal(err)
			}
		}), want: "no searchable refs"},
		{name: "a newer repository format", arrange: inMain(func(t *testing.T, gitDir string) {
			write(t, gitDir+"/config", "[core]\n\tRepositoryFormatVersion = 1\n")
		}), want: "format only git judges"},
		{name: "a repository extension", arrange: inMain(func(t *testing.T, gitDir string) {
			write(t, gitDir+"/config", "[core]\n\trepositoryformatversion = 0\n[Extensions]\n\tworktreeConfig = true\n")
		}), want: "format only git judges"},
		{name: "an unreadable config", arrange: inMain(func(t *testing.T, gitDir string) {
			remove(t, gitDir+"/config")
			write(t, gitDir+"/config/file", "")
		}), want: "the config of"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := tt.arrange(t)

			// Act
			got, err := CommonDir(dir)

			// Assert
			if got != "" || err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("CommonDir = %q, %v; want an error saying %q", got, err, tt.want)
			}
		})
	}
}

func TestCommonDirLeavesToGitARepositoryOfAnotherUser(t *testing.T) {
	// Arrange: the process stands as a user who owns none of the files.
	main, _, _ := wholeRepo(t)
	own := geteuid()
	geteuid = func() int { return own + 1 }
	t.Cleanup(func() { geteuid = os.Geteuid })

	// Act
	got, err := CommonDir(main)

	// Assert
	if got != "" || err == nil || !strings.Contains(err.Error(), "not to this one") {
		t.Fatalf("CommonDir = %q, %v; want the owner's error", got, err)
	}
}

func TestCheckOwnedAnswersAPathWhoseOwnerCannotBeRead(t *testing.T) {
	// Act
	err := checkOwned(filepath.Join(t.TempDir(), "gone"))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Fatalf("checkOwned = %v, want the failed read", err)
	}
}

func TestGitDirAnswersTheWorktreesOwnGitDir(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T) (dir, want string)
	}{
		{name: "a main worktree", arrange: func(t *testing.T) (string, string) {
			main, _, _ := wholeRepo(t)
			return main, main + "/.git"
		}},
		{name: "a linked worktree", arrange: func(t *testing.T) (string, string) {
			_, linked, admin := wholeRepo(t)
			return linked, admin
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir, own := tt.arrange(t)
			want, err := filepath.EvalSymlinks(own)
			if err != nil {
				t.Fatal(err)
			}

			// Act
			got, err := GitDir(dir)

			// Assert
			if err != nil || got != want {
				t.Fatalf("GitDir = %q, %v; want %q", got, err, want)
			}
		})
	}
}

func TestGitDirLeavesToGitWhatTheLayoutDoesNotSettle(t *testing.T) {
	// Arrange
	main, _, _ := wholeRepo(t)
	write(t, main+"/sub/file", "")

	// Act
	got, err := GitDir(main + "/sub")

	// Assert
	if got != "" || err == nil || !strings.Contains(err.Error(), "is no worktree's top") {
		t.Fatalf("GitDir = %q, %v; want why only git settles it", got, err)
	}
}

func TestLinkedGitDir(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, linked, admin string) (want string)
		wantErr string
	}{
		{name: "an absolute gitdir", arrange: func(t *testing.T, linked, admin string) string {
			write(t, linked+"/.git", "gitdir: "+admin+"\n")
			return admin
		}},
		{name: "a relative gitdir", arrange: func(t *testing.T, linked, _ string) string {
			write(t, linked+"/.git", "gitdir: ../admin\n")
			return linked + "/../admin"
		}},
		{name: "an admin directory that is gone", arrange: func(t *testing.T, linked, admin string) string {
			write(t, linked+"/.git", "gitdir: "+admin+"\n")
			remove(t, admin)
			return admin
		}},
		{name: "no .git file", arrange: func(t *testing.T, linked, _ string) string {
			remove(t, linked+"/.git")
			return ""
		}, wantErr: "cannot be read"},
		{name: "a .git file with no gitdir line", arrange: func(t *testing.T, linked, _ string) string {
			write(t, linked+"/.git", "nonsense\n")
			return ""
		}, wantErr: "names no gitdir"},
		{name: "a .git file with an empty gitdir", arrange: func(t *testing.T, linked, _ string) string {
			write(t, linked+"/.git", "gitdir: \n")
			return ""
		}, wantErr: "names no gitdir"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			_, linked, admin := wholeRepo(t)
			want := tt.arrange(t, linked, admin)

			// Act
			got, err := LinkedGitDir(linked)

			// Assert
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("LinkedGitDir = %q, %v; want an error saying %q", got, err, tt.wantErr)
				}
				return
			}
			if err != nil || got != want {
				t.Fatalf("LinkedGitDir = %q, %v; want %q", got, err, want)
			}
		})
	}
}
