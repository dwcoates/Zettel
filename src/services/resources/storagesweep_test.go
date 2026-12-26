package main

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/recordlock"
	"zettel/daemon/internal/stateroot"
	"zettel/daemon/internal/storagesweep"
)

func TestOpenProfileSession(t *testing.T) {
	tests := []struct {
		name   string
		active *string
		want   map[string]bool
	}{
		{"no open session keeps the root's own files", nil, map[string]bool{"active": true, "armed": true}},
		{"an open session is kept too", ptr("20261012T192845Z\n"), map[string]bool{"active": true, "armed": true, "20261012T192845Z": true}},
		{"an empty active file names no session", ptr("\n"), map[string]bool{"active": true, "armed": true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			root := t.TempDir()
			if tt.active != nil {
				if err := os.WriteFile(filepath.Join(root, "active"), []byte(*tt.active), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act.
			got, err := openProfileSession(root)

			// Assert.
			if err != nil || !maps.Equal(got, tt.want) {
				t.Fatalf("openProfileSession = (%v, %v), want %v", got, err, tt.want)
			}
		})
	}
}

func TestOpenProfileSessionRefusesAnUnreadableActiveFile(t *testing.T) {
	// Arrange: the active file is a directory.
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "active"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act.
	_, err := openProfileSession(root)

	// Assert.
	if err == nil {
		t.Fatal("openProfileSession = nil error, want the read failure")
	}
}

// stateLayout is the layout of the state root DIR.
func stateLayout(t *testing.T, dir string) stateroot.Layout {
	t.Helper()
	layout, err := stateroot.Root(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	return layout
}

func TestTheStagingInUse(t *testing.T) {
	tests := []struct {
		name string
		// make makes the entry "one" of the staging at PATH.
		make       func(t *testing.T, path string)
		wantKept   bool
		wantErrors int
	}{
		{name: "one a deploy still runs in is kept", wantKept: true, make: func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
			release, err := recordlock.TryHoldDirectory(path)
			if err != nil || release == nil {
				t.Fatalf("TryHoldDirectory = %v, %v; want a hold", release != nil, err)
			}
			t.Cleanup(release)
		}},
		{name: "one its deploy died in is not", make: func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "one that cannot be judged is kept, at error", wantKept: true, wantErrors: 1, make: func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "one no deploy made is kept", wantKept: true, make: func(t *testing.T, path string) {
			if err := os.WriteFile(path, nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			root, log := t.TempDir(), dlog.NewTestLogger()
			tt.make(t, filepath.Join(root, "one"))

			// Act.
			keep, err := stagingInUse(root, log)

			// Assert.
			failed := len(dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opStaging}))
			if err != nil || keep["one"] != tt.wantKept || failed != tt.wantErrors {
				t.Fatalf("stagingInUse = %v, %v with %d errors; want kept %v and %d", keep, err, failed, tt.wantKept, tt.wantErrors)
			}
		})
	}
}

func TestAStagingThatCannotBeListedIsNotSwept(t *testing.T) {
	// Act.
	keep, err := stagingInUse(filepath.Join(t.TempDir(), "absent"), dlog.NewTestLogger())

	// Assert.
	if keep != nil || !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stagingInUse = %v, %v; want the listing's failure", keep, err)
	}
}

func TestStorageAgedDirsHonorTheirWritersOverrides(t *testing.T) {
	// Arrange.
	env := map[string]string{envProfileRoot: "/p", envTestPasses: "/t"}

	// Act.
	dirs, err := storageAgedDirs(func(k string) string { return env[k] }, stateLayout(t, "/state"), dlog.NewTestLogger())

	// Assert.
	if err != nil || len(dirs) != 3 || dirs[0].Dir != "/p" || dirs[1].Dir != "/t" || dirs[2].Dir != "/state/deploy/staging" {
		t.Fatalf("storageAgedDirs = (%+v, %v), want the overrides, and the deploys' staging", dirs, err)
	}
}

func TestStorageAgedDirsDefaultUnderZettelsHome(t *testing.T) {
	// Arrange.
	env := map[string]string{"ZETTEL_HOME": "/z"}

	// Act.
	dirs, err := storageAgedDirs(func(k string) string { return env[k] }, stateLayout(t, "/state"), dlog.NewTestLogger())

	// Assert.
	if err != nil || dirs[0].Dir != "/z/profiles" || dirs[1].Dir != "/z/test-passes" {
		t.Fatalf("storageAgedDirs = (%+v, %v), want both under /z", dirs, err)
	}
}

// goEnv is the scripted host goBuildCacheDir resolves the build cache on: the
// process environment, and the files that can be read.
type goEnv struct {
	env       map[string]string
	files     map[string]string
	readErr   error
	configErr error
	cacheErr  error
}

func (g goEnv) resolve() (string, error) {
	return goBuildCacheDir(
		func(k string) string { return g.env[k] },
		func(path string) ([]byte, error) {
			if g.readErr != nil {
				return nil, g.readErr
			}
			body, found := g.files[path]
			if !found {
				return nil, fs.ErrNotExist
			}
			return []byte(body), nil
		},
		func() (string, error) { return "/config", g.configErr },
		func() (string, error) { return "/caches", g.cacheErr },
	)
}

func TestGoBuildCacheDirResolvesAsTheGoCommandDoes(t *testing.T) {
	tests := []struct {
		name string
		host goEnv
		want string
	}{
		{"the variable wins", goEnv{
			env:   map[string]string{"GOCACHE": "/from-env"},
			files: map[string]string{"/config/go/env": "GOCACHE=/from-file\n"},
		}, "/from-env"},
		{"then the environment file's line", goEnv{
			files: map[string]string{"/config/go/env": "GOFLAGS=-mod=mod\nGOCACHE=/from-file\n"},
		}, "/from-file"},
		{"GOENV names the environment file", goEnv{
			env:   map[string]string{"GOENV": "/elsewhere/env"},
			files: map[string]string{"/elsewhere/env": "GOCACHE=/from-elsewhere\n", "/config/go/env": "GOCACHE=/from-file\n"},
		}, "/from-elsewhere"},
		{"GOENV off reads no file", goEnv{
			env:   map[string]string{"GOENV": "off"},
			files: map[string]string{"/config/go/env": "GOCACHE=/from-file\n"},
		}, "/caches/go-build"},
		{"no file is the user cache directory", goEnv{}, "/caches/go-build"},
		{"a file that sets other variables is the user cache directory", goEnv{
			files: map[string]string{"/config/go/env": "GOFLAGS=-mod=mod\n"},
		}, "/caches/go-build"},
		{"off is a host with no build cache", goEnv{env: map[string]string{"GOCACHE": "off"}}, ""},
		{"off in the environment file is a host with no build cache", goEnv{
			files: map[string]string{"/config/go/env": "GOCACHE=off\n"},
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got, err := tt.host.resolve()

			// Assert.
			if err != nil || got != tt.want {
				t.Fatalf("goBuildCacheDir = (%q, %v), want %q", got, err, tt.want)
			}
		})
	}
}

func TestGoBuildCacheDirFailsWhenItCannotTell(t *testing.T) {
	tests := []struct {
		name string
		host goEnv
	}{
		{"an unreadable environment file", goEnv{readErr: errors.New("permission denied")}},
		{"no user config directory", goEnv{configErr: errors.New("$HOME is not defined")}},
		{"no user cache directory", goEnv{cacheErr: errors.New("$HOME is not defined")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got, err := tt.host.resolve()

			// Assert.
			if err == nil || got != "" {
				t.Fatalf("goBuildCacheDir = (%q, %v), want a failure and no directory", got, err)
			}
		})
	}
}

func TestAnUnresolvableBuildCacheFailsTheSweepsBuildAndIsRecorded(t *testing.T) {
	// Arrange: the go command's environment file is a directory, which cannot
	// be read as one.
	env := map[string]string{"GOENV": t.TempDir()}
	log := dlog.NewTestLogger()

	// Act.
	sweeper, err := buildStorageSweep(nil, nil, stateroot.Layout{}, t.TempDir(), func(k string) string { return env[k] }, log)

	// Assert.
	if err == nil || sweeper != nil {
		t.Fatalf("buildStorageSweep = (%v, %v), want a failure and no sweep", sweeper, err)
	}
	errs := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: "error", Operation: opBuild, Message: "the storage sweep's Go build cache could not be resolved"})
	if len(errs) != 1 || errs[0].Context["cause"] != err.Error() {
		t.Fatalf("want one ERROR record carrying the cause %q, got %+v", err, log.Records())
	}
}

// TestTheStorageSweepIsBuiltOverItsBuildCacheAndItsRecords pins what the
// production sweep keeps where: the hourly trim's record and the daily sweep's
// are two files.
func TestTheStorageSweepIsBuiltOverItsBuildCacheAndItsRecords(t *testing.T) {
	// Arrange.
	layout := stateLayout(t, "/state")
	env := map[string]string{"GOCACHE": "/gc"}

	// Act.
	deps, err := storageSweepDeps(nil, nil, layout, "/run", func(k string) string { return env[k] }, dlog.NewTestLogger())

	// Assert.
	if err != nil {
		t.Fatalf("storageSweepDeps: %v", err)
	}
	if deps.BuildCacheDir != "/gc" || deps.BuildCacheBound != storagesweep.DefaultGoBuildCacheBound || deps.BuildCacheTarget != storagesweep.DefaultGoBuildCacheTarget {
		t.Fatalf("the build cache is %q held to %d and cut to %d, want /gc, the default bound and the default target", deps.BuildCacheDir, deps.BuildCacheBound, deps.BuildCacheTarget)
	}
	got := []string{deps.CompletedPath, deps.BuildCacheCompletedPath, deps.BuildCacheMemory, deps.BuildCacheGrowth, deps.LockPath}
	want := []string{"/state/sweeps/storage-sweep.json", "/state/sweeps/build-cache-trim.json", "/state/sweeps/build-cache.memory", "/state/sweeps/build-cache-growth.json", "/run/storage-sweep.lock"}
	if !slices.Equal(got, want) {
		t.Fatalf("the sweep keeps %q, want %q", got, want)
	}
}

func ptr(s string) *string { return &s }

func TestVolumeFree(t *testing.T) {
	tests := []struct {
		name    string
		dir     string
		wantErr error
	}{
		{name: "a directory's volume has room", dir: t.TempDir()},
		{name: "a missing directory has no volume", dir: filepath.Join(t.TempDir(), "absent"), wantErr: fs.ErrNotExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			free, err := volumeFree(tt.dir)

			// Assert.
			if !errors.Is(err, tt.wantErr) || (free > 0) != (tt.wantErr == nil) {
				t.Fatalf("volumeFree = (%d, %v), want room or %v", free, err, tt.wantErr)
			}
		})
	}
}
