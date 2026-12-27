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

	"zettel/logging/clock"
	"zettel/logging/zettelhome"
	"zettel/services/resources/internal/storagesweep"
	"zettel/shared/dlog"
	"zettel/shared/recordlock"
	"zettel/shared/stateroot"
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
// WRITER honors (tools/diagnose/profile-zettel.sh; tools/test/runner/internal/reuse), so the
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
// directories, the aged directories, and the logs the surfaces write under the
// state root.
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
	aged, err := storageAgedDirs(getenv, layout, log)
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

// storageAgedDirs are the directories swept by age: the host's caches, and the
// deploys' staging.
func storageAgedDirs(getenv func(string) string, layout stateroot.Layout, log dlog.Logger) ([]storagesweep.AgedDir, error) {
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
		{Name: "deploy-staging", Dir: layout.DeployStagingDir(), After: storagesweep.DefaultAgedAfter, Keep: func() (map[string]bool, error) {
			return stagingInUse(layout.DeployStagingDir(), log)
		}},
	}, nil
}

// opStaging is what the sweep's look at the deploys' staging is recorded under.
const opStaging = "daemon.resources.service.deploy_staging"

// stagingInUse answers the entries of ROOT, the deploys' staging, kept whatever
// their age: every one that a deploy still runs in, which holds its lock, and
// every one it cannot tell of, which is an ERROR. What is no directory was made
// by no deploy and is kept too.
//
// NOTHING RESUMES A STAGING DIRECTORY, and a deploy removes its own as it ends,
// so one nobody holds is one its deploy died in. A deploy run by a daemon from
// before the lock holds none, and its age keeps it: no deploy lasts days.
func stagingInUse(root string, log dlog.Logger) (map[string]bool, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("list the deploys' staging: %w", err)
	}
	keep := map[string]bool{}
	for _, entry := range entries {
		path := filepath.Join(root, entry.Name())
		if !entry.IsDir() {
			keep[entry.Name()] = true
			continue
		}
		release, err := recordlock.TryHoldDirectory(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			// Its deploy ended and removed it since it was listed.
		case err != nil:
			keep[entry.Name()] = true
			log.Error(opStaging, "could not tell whether a deploy still runs in a staging directory; it is kept", dlog.WithCause(dlog.Context{"staging": path}, err))
		case release == nil:
			keep[entry.Name()] = true
			log.Debug(opStaging, "a deploy still runs in a staging directory; it is kept", dlog.Context{"staging": path})
		default:
			release()
		}
	}
	return keep, nil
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
