package main

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/stateroot"
	"zettel/daemon/internal/storagesweep"
	"zettel/logging/clock"
	"zettel/logging/zettelhome"
)

// storageSweepLockName is the storage sweep's cross-process lock, in the
// kernel-lock directory: an incumbent and its handover successor never sweep
// at once.
const storageSweepLockName = "storage-sweep.lock"

// The files the storage sweep keeps under the state root's sweeps directory:
// when the last whole sweep and the last trim of the Go build cache completed,
// what that trim knew of the cache, and what it left for the next one's need to
// be judged by.
const (
	storageSweepCompletedFile = "storage-sweep.json"
	buildCacheCompletedFile   = "build-cache-trim.json"
	buildCacheMemoryFile      = "build-cache.memory"
	buildCacheGrowthFile      = "build-cache-growth.json"
)

// The cache directories the storage sweep ages, each with the override its
// WRITER honors (bin/profile-zettel.sh; testrun/internal/reuse), so the
// sweep reads the same directory the writer filled.
const (
	envProfileRoot = "ZETTEL_PROFILE_ROOT"
	envTestPasses  = "ZETTEL_TEST_PASSES"
)

// The profiling session root's own files: the open session's id, and the
// arming marker. Neither is a session.
const (
	profileActiveFile = "active"
	profileArmedFile  = "armed"
)

// buildStorageSweep builds the storage sweep over the state root's shim
// directories, the host's aged cache directories, and the logs the surfaces
// write under the state root.
func buildStorageSweep(registry storagesweep.Registry, logs storagesweep.Logs, layout stateroot.Layout, runDir string, getenv func(string) string, log dlog.Logger) (*storagesweep.Sweeper, error) {
	deps, err := storageSweepDeps(registry, logs, layout, runDir, getenv, log)
	if err != nil {
		return nil, err
	}
	sweeper, err := storagesweep.New(deps)
	if err != nil {
		return nil, fmt.Errorf("zettel-resources: build the storage sweep: %w", err)
	}
	return sweeper, nil
}

// storageSweepDeps is what the production storage sweep is built from. A cache
// directory that cannot be resolved is a BOOT FATAL, recorded here.
func storageSweepDeps(registry storagesweep.Registry, logs storagesweep.Logs, layout stateroot.Layout, runDir string, getenv func(string) string, log dlog.Logger) (storagesweep.Deps, error) {
	aged, err := storageAgedDirs(getenv)
	if err != nil {
		log.Error(opBuild, "the storage sweep's cache directories could not be resolved", dlog.Context{"cause": err.Error()})
		return storagesweep.Deps{}, err
	}
	buildCache, err := goBuildCacheDir(getenv, os.ReadFile, os.UserConfigDir, os.UserCacheDir)
	if err != nil {
		log.Error(opBuild, "the storage sweep's Go build cache could not be resolved", dlog.Context{"cause": err.Error()})
		return storagesweep.Deps{}, err
	}
	return storagesweep.Deps{
		Registry: registry,
		Clock:    clock.System{},
		LockPath: filepath.Join(runDir, storageSweepLockName),
		ShimDir:  layout.ShimDir(),
		Aged:     aged,
		LogsDir:  layout.LogsDir(),
		Logs:     logs,

		BuildCacheDir:        buildCache,
		BuildCacheFS:         storagesweep.OSBuildCacheFS{},
		Zone:                 time.Local,
		BuildCacheEvery:      storagesweep.DefaultBuildCacheEvery,
		BuildCacheCheckEvery: storagesweep.DefaultBuildCacheCheckEvery,
		BuildCacheBound:      storagesweep.DefaultGoBuildCacheBound,
		BuildCacheTarget:     storagesweep.DefaultGoBuildCacheTarget,
		VolumeFree:           volumeFree,
		BuildCacheMemory:     filepath.Join(layout.SweepsDir(), buildCacheMemoryFile),
		BuildCacheGrowth:     filepath.Join(layout.SweepsDir(), buildCacheGrowthFile),

		CompletedPath:           filepath.Join(layout.SweepsDir(), storageSweepCompletedFile),
		BuildCacheCompletedPath: filepath.Join(layout.SweepsDir(), buildCacheCompletedFile),

		LandedAfter: storagesweep.DefaultLandedAfter,
		ClosedAfter: storagesweep.DefaultClosedAfter,
		LogsAfter:   storagesweep.DefaultLogsAfter,
		StartDelay:  storagesweep.DefaultStartDelay,
		Every:       storagesweep.DefaultEvery,
		Log:         log,
	}, nil
}

// goBuildCacheDir is the Go build cache the go command on this host uses,
// resolved as `go env GOCACHE` resolves it and without running the go command:
// the GOCACHE variable, else the GOCACHE line of the go command's environment
// file (the GOENV variable names it, `off` meaning none; by default
// <user config dir>/go/env), else <user cache dir>/go-build. A GOCACHE of
// `off` is a host with no build cache, answered as the empty string.
func goBuildCacheDir(getenv func(string) string, readFile func(string) ([]byte, error), userConfigDir, userCacheDir func() (string, error)) (string, error) {
	cache := getenv("GOCACHE")
	if cache == "" {
		fromFile, err := goEnvFileValue("GOCACHE", getenv, readFile, userConfigDir)
		if err != nil {
			return "", err
		}
		cache = fromFile
	}
	switch cache {
	case "off":
		return "", nil
	case "":
		dir, err := userCacheDir()
		if err != nil {
			return "", fmt.Errorf("resolve the user cache directory the Go build cache lives under: %w", err)
		}
		return filepath.Join(dir, "go-build"), nil
	}
	return cache, nil
}

// goEnvFileValue reads one variable out of the go command's environment
// file, the `KEY=value` lines `go env -w` writes. A file that is not there,
// or turned off, sets nothing.
func goEnvFileValue(key string, getenv func(string) string, readFile func(string) ([]byte, error), userConfigDir func() (string, error)) (string, error) {
	path := getenv("GOENV")
	switch path {
	case "off":
		return "", nil
	case "":
		dir, err := userConfigDir()
		if err != nil {
			return "", fmt.Errorf("resolve the user config directory the go command's environment file lives under: %w", err)
		}
		path = filepath.Join(dir, "go", "env")
	}
	body, err := readFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the go command's environment file %s: %w", path, err)
	}
	for _, line := range strings.Split(string(body), "\n") {
		if name, value, found := strings.Cut(line, "="); found && name == key {
			return value, nil
		}
	}
	return "", nil
}

// storageAgedDirs are the cache directories swept by age.
func storageAgedDirs(getenv func(string) string) ([]storagesweep.AgedDir, error) {
	home, err := zettelhome.ResolveWith(getenv)
	if err != nil {
		return nil, fmt.Errorf("resolve the home the caches live under: %w", err)
	}
	profiles := cmp.Or(getenv(envProfileRoot), home.Profiles())
	return []storagesweep.AgedDir{
		{Name: "profiles", Dir: profiles, After: storagesweep.DefaultAgedAfter, Keep: func() (map[string]bool, error) {
			return openProfileSession(profiles)
		}},
		{Name: "test-passes", Dir: cmp.Or(getenv(envTestPasses), home.Path("test-passes")), After: storagesweep.DefaultAgedAfter},
	}, nil
}

// volumeFree is how many bytes the volume holding DIR has free for this user.
func volumeFree(dir string) (int64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return 0, fmt.Errorf("statfs %s: %w", dir, err)
	}
	return int64(stat.Bavail) * int64(stat.Bsize), nil
}

// openProfileSession answers the profiling root's entries kept whatever their
// age: its own two files, and the session its active file names.
func openProfileSession(root string) (map[string]bool, error) {
	keep := map[string]bool{profileActiveFile: true, profileArmedFile: true}
	body, err := os.ReadFile(filepath.Join(root, profileActiveFile))
	if os.IsNotExist(err) {
		return keep, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the open profiling session: %w", err)
	}
	if id := strings.TrimSpace(string(body)); id != "" {
		keep[id] = true
	}
	return keep, nil
}
