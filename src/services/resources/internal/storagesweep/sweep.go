// Package storagesweep is the daemon's STORAGE SWEEP: a low-priority
// background sweep that deletes Zettel's own on-disk data once nothing
// will read it again, run once a day and on demand (zettel.v1.PruneStorage).
// Its schedules survive the service's restarts (sweepguard.Timetable).
//
// It owns four kinds of data:
//
//   - each workspace's shim state directory (<state root>/shim/<key>, see
//     shim.go), judged by the workspace's close record in the registry;
//   - directories of dated entries no record points at (AgedDir): the
//     profiling sessions, the test runner's reuse records and the staging of
//     deploys that died, judged by age;
//   - the daemon-written logs of each closed workspace nobody touched for days (see
//     logs.go), which their writers' last-write retention never reaches;
//   - the host's Go build cache, which test runs fill (see buildcache.go): its
//     entries nothing used for two business days, and its least recently used
//     ones past a size, which it also trims on its own schedule: as the cache
//     grows, and at least once an hour (see growth.go).
//
// Worktrees are the landed-worktree reaper's (src/services/resources/internal/worktreereap), and
// every other log is its writer's own retention's; neither is touched here.
//
// A DRY RUN judges exactly as a sweep does and deletes nothing, so what it
// reports is what a sweep at that instant would delete.
package storagesweep

import (
	"context"
	"errors"
	"fmt"
	"time"

	"zettel/logging/clock"
	"zettel/services/resources/internal/wsrecord"
	"zettel/shared/dlog"
	"zettel/shared/sweepguard"
)

// The records this package writes.
const (
	opSweep = "daemon.storagesweep.sweep"
	opShim  = "daemon.storagesweep.shim"
	opAged  = "daemon.storagesweep.aged"
	opLogs  = "daemon.storagesweep.logs"
	opRun   = "daemon.storagesweep.run"

	opBuildCache = "daemon.storagesweep.build_cache"
)

// Production windows (owner rulings 2026-10-25 and 2026-11-11: nothing the
// sweep judges by age outlives five days).
const (
	// DefaultLandedAfter is how long a workspace's shim state outlives the
	// merge that landed and closed it.
	DefaultLandedAfter = 3 * 24 * time.Hour
	// DefaultClosedAfter is how long any other closed workspace's
	// transcript backups are kept.
	DefaultClosedAfter = 5 * 24 * time.Hour
	// DefaultAgedAfter is how long an entry of an AgedDir is kept.
	DefaultAgedAfter = 5 * 24 * time.Hour
	// DefaultLogsAfter is how long after anybody last touched a workspace its
	// daemon-written logs are kept.
	DefaultLogsAfter = 5 * 24 * time.Hour
	// DefaultStartDelay is the earliest after a start a sweep that is due
	// runs: after the boot's adoptions and the editor's first opens settle.
	DefaultStartDelay = 10 * time.Minute
	// DefaultEvery is the time from one completed sweep to the next.
	DefaultEvery = 24 * time.Hour
)

// ErrSweepRunning is Sweep's refusal while another sweep is in flight.
var ErrSweepRunning = sweepguard.ErrRunning

// ErrHeldElsewhere is Sweep's answer when another daemon holds the sweep's
// kernel lock: nothing was swept, and nothing is wrong.
var ErrHeldElsewhere = sweepguard.ErrHeldElsewhere

// Registry is the part of the state client the sweep reads.
type Registry interface {
	ListWorkspaces(ctx context.Context) ([]wsrecord.Workspace, error)
}

// AgedDir is a directory whose entries are deleted once older than After.
type AgedDir struct {
	// Name names the directory in records and reports.
	Name string
	// Dir is the directory. A missing one holds nothing to sweep.
	Dir string
	// After is the age past which an entry is deleted.
	After time.Duration
	// Keep answers the entries kept whatever their age (an open profiling
	// session, a deploy under way); nil keeps none. An error keeps the whole directory.
	Keep func() (map[string]bool, error)
}

// Deps are the sweep's collaborators and windows.
type Deps struct {
	Registry Registry
	Clock    clock.Clock
	// LockPath is the kernel lock one sweep holds for its whole run.
	LockPath string
	// ShimDir is <state root>/shim.
	ShimDir string
	// Aged are the directories swept by age.
	Aged []AgedDir
	// LogsDir is the state root's logs directory, and Logs the surfaces that
	// write into it.
	LogsDir string
	Logs    Logs
	// BuildCacheDir is the Go build cache (`go env GOCACHE`), walked through
	// BuildCacheFS; empty on a host that has none. Zone is the zone its
	// business days are counted in, and BuildCacheEvery the longest it goes
	// between trims. Past BuildCacheBound it is trimmed down to
	// BuildCacheTarget. VolumeFree answers how many bytes a directory's volume
	// has free, read every BuildCacheCheckEvery to trim the cache sooner as it
	// grows. BuildCacheMemory and BuildCacheGrowth are the files a trim keeps
	// what it knows of the cache in, and what the next one's need is judged by.
	BuildCacheDir        string
	BuildCacheFS         BuildCacheFS
	Zone                 *time.Location
	BuildCacheEvery      time.Duration
	BuildCacheCheckEvery time.Duration
	BuildCacheBound      int64
	BuildCacheTarget     int64
	VolumeFree           func(dir string) (int64, error)
	BuildCacheMemory     string
	BuildCacheGrowth     string
	// CompletedPath and BuildCacheCompletedPath are the files the last whole
	// sweep's and the last build cache trim's completions are kept in.
	CompletedPath           string
	BuildCacheCompletedPath string
	// LandedAfter, ClosedAfter, LogsAfter, StartDelay and Every are the
	// windows; see the defaults.
	LandedAfter time.Duration
	ClosedAfter time.Duration
	LogsAfter   time.Duration
	StartDelay  time.Duration
	Every       time.Duration
	Log         dlog.Logger
}

// Sweeper is the storage sweep.
type Sweeper struct {
	deps  Deps
	guard *sweepguard.Guard
	// sweeps and trims are when the next whole sweep and the next trim of the
	// build cache are due.
	sweeps, trims sweepguard.Timetable
	// growth is what makes a trim of the build cache due before its cadence.
	growth cacheGrowth
}

// New builds the sweep, refusing a missing collaborator or a non-positive
// window rather than running on a zero value.
func New(deps Deps) (*Sweeper, error) {
	switch {
	case deps.Registry == nil:
		return nil, errors.New("storagesweep: Registry is required")
	case deps.Clock == nil:
		return nil, errors.New("storagesweep: Clock is required")
	case deps.LockPath == "":
		return nil, errors.New("storagesweep: LockPath is required")
	case deps.ShimDir == "":
		return nil, errors.New("storagesweep: ShimDir is required")
	case deps.LogsDir == "":
		return nil, errors.New("storagesweep: LogsDir is required")
	case deps.Logs == nil:
		return nil, errors.New("storagesweep: Logs is required")
	case deps.BuildCacheFS == nil:
		return nil, errors.New("storagesweep: BuildCacheFS is required")
	case deps.Zone == nil:
		return nil, errors.New("storagesweep: Zone is required")
	case deps.VolumeFree == nil:
		return nil, errors.New("storagesweep: VolumeFree is required")
	case deps.Log == nil:
		return nil, errors.New("storagesweep: Log is required")
	case deps.BuildCacheDir != "" && (deps.BuildCacheTarget <= 0 || deps.BuildCacheTarget > deps.BuildCacheBound):
		return nil, fmt.Errorf("storagesweep: the build cache at %s needs a positive target (%d) no larger than its bound (%d)", deps.BuildCacheDir, deps.BuildCacheTarget, deps.BuildCacheBound)
	case deps.BuildCacheDir != "" && (deps.BuildCacheMemory == "" || deps.BuildCacheGrowth == ""):
		return nil, fmt.Errorf("storagesweep: the build cache at %s needs a memory (%q) and a record of its growth (%q)", deps.BuildCacheDir, deps.BuildCacheMemory, deps.BuildCacheGrowth)
	case deps.CompletedPath == deps.BuildCacheCompletedPath:
		// Every trim would put the daily sweep off by another day.
		return nil, fmt.Errorf("storagesweep: the whole sweep and the build cache's trims need a completion record each (both %q)", deps.CompletedPath)
	case deps.LandedAfter <= 0, deps.ClosedAfter <= 0, deps.LogsAfter <= 0, deps.StartDelay <= 0, deps.Every <= 0, deps.BuildCacheEvery <= 0, deps.BuildCacheCheckEvery <= 0:
		return nil, fmt.Errorf("storagesweep: the windows must be positive (landed after %v, closed after %v, logs after %v, start delay %v, every %v, build cache every %v, checked every %v)",
			deps.LandedAfter, deps.ClosedAfter, deps.LogsAfter, deps.StartDelay, deps.Every, deps.BuildCacheEvery, deps.BuildCacheCheckEvery)
	}
	for _, a := range deps.Aged {
		if a.Name == "" || a.Dir == "" || a.After <= 0 {
			return nil, fmt.Errorf("storagesweep: an aged directory needs a name, a directory and a positive age (%+v)", a)
		}
	}
	s := &Sweeper{
		deps: deps, guard: sweepguard.New("storagesweep", deps.LockPath, opSweep),
		sweeps: sweepguard.Timetable{Name: "the storage sweep", Op: opRun, RecordPath: deps.CompletedPath, Clock: deps.Clock, StartDelay: deps.StartDelay, Every: deps.Every},
		// NO START DELAY: a service restarted more often than the delay would
		// never trim, and one that is not due does nothing.
		trims: sweepguard.Timetable{Name: "the Go build cache trim", Op: opRun, RecordPath: deps.BuildCacheCompletedPath, Clock: deps.Clock, Every: deps.BuildCacheEvery, CheckEvery: deps.BuildCacheCheckEvery},
	}
	s.trims.Sooner = s.buildCacheFilled
	if err := errors.Join(s.sweeps.Check(), s.trims.Check()); err != nil {
		return nil, fmt.Errorf("storagesweep: %w", err)
	}
	return s, nil
}

// Removal is one entry a sweep deleted, or a dry run would have.
type Removal struct {
	// Path is what was deleted: a directory or file.
	Path string
	// Reason is the rule that deleted it.
	Reason Reason
	// Bytes is what it held.
	Bytes int64
	// Entries is how many entries under Path were deleted when Path itself
	// stays under the build cache's age rule; zero for every other rule.
	Entries int
}

// Report is one sweep's account.
type Report struct {
	// DryRun reports that nothing was deleted.
	DryRun bool
	// Removed lists every deletion, in the order made.
	Removed []Removal
	// Kept counts the entries left alone, by reason.
	Kept map[KeepReason]int
	// Failures counts every step that failed and was recorded at ERROR.
	Failures int
	// Measured is the build cache's size once the age rule ran, and its bound.
	Measured []Measured

	// skipped is set when a rule of the sweep could not run at all: what it
	// judges by could not be read. The sweep is then not the day's (sweep).
	skipped bool
	// untrimmed is the same of the build cache's rules, which have their own
	// schedule.
	untrimmed bool
}

// Measured is a bounded cache's size as one sweep found it.
type Measured struct {
	Name  string
	Dir   string
	Bytes int64
	Bound int64
}

// Bytes is what every removal held together.
func (r Report) Bytes() int64 {
	var total int64
	for _, rm := range r.Removed {
		total += rm.Bytes
	}
	return total
}

// Sweep runs one sweep, or with dryRun judges one and deletes nothing. It
// refuses with ErrSweepRunning while another sweep is in flight, and with
// ErrHeldElsewhere while another daemon holds the sweep's kernel lock. A
// failure on one entry is recorded at ERROR and the sweep goes on; only a
// registry that cannot be read ends the shim rule early. A sweep that ran to its
// end is the schedule's last completion, whoever asked for it; a dry run, a sweep
// that was stopped and one that had to skip a whole rule are not.
func (s *Sweeper) Sweep(ctx context.Context, dryRun bool) (Report, error) {
	return s.guarded(dryRun, func(report *Report) error { return s.sweep(ctx, report) })
}

// guarded runs one pass under the sweep's guard and answers its report: at
// most one pass runs in this daemon, and at most one daemon runs one.
func (s *Sweeper) guarded(dryRun bool, pass func(*Report) error) (Report, error) {
	report := Report{DryRun: dryRun, Kept: map[KeepReason]int{}}
	var err error
	ran, guardErr := s.guard.Do(s.deps.Log, func() { err = pass(&report) })
	if guardErr != nil {
		return Report{}, guardErr
	}
	if !ran {
		return Report{}, ErrHeldElsewhere
	}
	return report, err
}

// sweep is one sweep, run under the guard.
func (s *Sweeper) sweep(ctx context.Context, report *Report) error {
	now := s.deps.Clock.Now()
	s.deps.Log.Info(opSweep, "sweeping Zettel's stored data", dlog.Context{
		"dry_run": report.DryRun, "landed_after": s.deps.LandedAfter.String(), "closed_after": s.deps.ClosedAfter.String(),
		"logs_after": s.deps.LogsAfter.String(),
	})
	err := s.sweepShims(ctx, now, report)
	for _, a := range s.deps.Aged {
		if ctx.Err() != nil {
			break
		}
		s.sweepAged(a, now, report)
	}
	if ctx.Err() == nil {
		s.sweepLogs(ctx, now, report)
	}
	if ctx.Err() == nil {
		s.trimBuildCache(ctx, now, report)
	}
	if ctx.Err() != nil {
		s.deps.Log.Info(opSweep, "the sweep stopped with the daemon", summary(*report))
		return ctx.Err()
	}
	s.deps.Log.Info(opSweep, "the sweep finished", summary(*report))
	s.trimmed(report)
	if !report.DryRun && !report.skipped {
		s.sweeps.Completed(s.deps.Log)
	}
	return err
}

// summary is a report's record context.
func summary(r Report) dlog.Context {
	ctx := dlog.Context{"dry_run": r.DryRun, "removed": len(r.Removed), "bytes": r.Bytes(), "failures": r.Failures}
	for reason, n := range r.Kept {
		ctx["kept_"+string(reason)] = n
	}
	return ctx
}

// Run drives the schedules for the daemon's whole serving lifetime: a whole
// sweep whenever one is due, Every after the last one completed and never
// earlier than StartDelay after this start, and beside it the build cache's own
// trims (runBuildCacheTrims). A sweep's failures are recorded inside it and never
// end the loop. Run returns once both schedules stopped.
func (s *Sweeper) Run(ctx context.Context) error {
	s.deps.Log.Debug(opRun, "the storage sweep is scheduled", dlog.Context{
		"start_delay": s.deps.StartDelay.String(), "every": s.deps.Every.String(),
		"build_cache_every": s.deps.BuildCacheEvery.String(), "build_cache_check_every": s.deps.BuildCacheCheckEvery.String(),
	})
	trims := make(chan struct{})
	// inflight: joined: the function that starts it waits for it.
	go func() {
		defer close(trims)
		s.runBuildCacheTrims(ctx)
	}()
	defer func() { <-trims }()
	err := s.sweeps.Run(ctx, s.deps.Log, func(ctx context.Context) error {
		_, err := s.Sweep(ctx, false)
		return err
	})
	s.deps.Log.Debug(opRun, "the storage sweep stopped with its context", nil)
	return err
}
