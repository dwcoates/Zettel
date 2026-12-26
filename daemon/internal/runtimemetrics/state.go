package runtimemetrics

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/state/filestate"
	"zettel/daemon/internal/state/workspacestate"

	"zettel/logging"
	"zettel/logging/causelog"
	"zettel/logging/clock"
	"zettel/logging/metrics"

	"github.com/prometheus/client_golang/prometheus"
)

// The state series: what Zettel keeps on disk and how many workspaces
// it holds, read when scraped.
const (
	LogBytesName    = "zettel_log_bytes"
	LogFilesName    = "zettel_log_files"
	WorkspacesName  = "zettel_workspaces"
	DBFreeBytesName = "zettel_db_free_bytes"
)

// logRuntimes are the runtimes a central log file's name can begin with
// (daemon.run.log); any file in the logs directory that is neither one nor a
// workspace log (dlog.ParseWorkspaceLogName) is counted under "other".
var logRuntimes = map[string]bool{"daemon": true, "shim": true, "webapp": true, "sidecar": true, "emacs": true}

// workspacesReadBound bounds the scrape's one state database read of the
// registry (collectWorkspaces): the workspaces counted per repository and
// standing (wsm.CountWorkspaces).
// Measured 2026-12-14 on the live 3.25GB database: the count read the
// workspaces table's 211 pages (864KB) in under 10ms warm, about 20ms from
// disk, and the daemon's `daemon.wsm.conn_hold` records of 2026-12-02 to
// 2026-12-05 put the scrape's waits at most 15ms, except behind the loaded
// pages' read that Prometheus gathers beside it (under 250ms). The healthy
// worst case is about 270ms, so the bound is two and a half times it. The
// 4.5s bound it replaces bounded a full listing of every workspace, which
// missed it once, at 4407ms, as the machine woke from sleep on 2026-12-07.
const workspacesReadBound = 700 * time.Millisecond

// pageSessionsReadBound bounds the scrape's one read of the loaded pages'
// session records (pagesCollector.countUnheld). Measured from the daemon's
// `daemon.wsm.conn_hold` records of 2026-12-02 to 2026-12-05: the read itself
// never held the connection past 250ms, and it may wait behind the workspaces
// count Prometheus gathers beside it, which holds it for about 20ms
// (workspacesReadBound, 2026-12-14). The healthy worst case is about 270ms, so
// the bound is two and a half times it.
const pageSessionsReadBound = 700 * time.Millisecond

// fileSpaceReadBound bounds the scrape's one read of the state database's free
// space: four numbers of its first page, measured at 0.03 ms on 2026-12-24. It
// waits for the connection behind the same reads the workspaces count does, so it
// has that read's bound (workspacesReadBound).
const fileSpaceReadBound = workspacesReadBound

// StateStore is the slice of the state client the state series read. wsm.DB is
// the production one.
type StateStore interface {
	WorkspaceCounter
	// FileSpace answers what the state database's file is made of.
	FileSpace(ctx context.Context) (filestate.FileSpace, error)
}

// WorkspaceCounter counts the registry's workspaces per repository and
// standing. wsm.DB is the production one.
type WorkspaceCounter interface {
	CountWorkspaces(ctx context.Context) ([]workspacestate.WorkspaceCount, error)
}

// stateCollector serves the logs directory's size and file count per
// runtime, and the workspaces per repository and state.
type stateCollector struct {
	logsDir string
	store   StateStore
	log     dlog.Logger
	causes  causelog.Tracker

	logBytes, logFiles, workspaces, dbFree *prometheus.Desc
}

// logRuntime answers the runtime a log file's name carries: a workspace
// log's (dlog.ParseWorkspaceLogName), or a central file's named for its
// runtime (daemon.run.log and its rotations, daemon.stdio.log,
// emacs.central.log and its rotations).
func logRuntime(name string) string {
	if central, _, ok := strings.Cut(name, "."); ok && logRuntimes[central] {
		return central
	}
	if parsed, ok := dlog.ParseWorkspaceLogName(name); ok {
		return parsed.Runtime
	}
	return "other"
}

// Describe implements prometheus.Collector.
func (c *stateCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.logBytes
	ch <- c.logFiles
	ch <- c.workspaces
	ch <- c.dbFree
}

// Collect implements prometheus.Collector. A read that fails is recorded once
// per cause and omits only what it would have served.
func (c *stateCollector) Collect(ch chan<- prometheus.Metric) {
	c.collectLogs(ch)
	c.collectWorkspaces(ch)
	c.collectFreeSpace(ch)
}

func (c *stateCollector) note(step string, err error) bool {
	return c.causes.Note(step, err, func(cause string) {
		c.log.Error(Operation, "a state metrics read failed; what it measures is omitted until it succeeds", dlog.Context{"step": step, "error": cause})
	}, func() {
		c.log.Info(Operation, "a state metrics read succeeds again", dlog.Context{"step": step})
	})
}

func (c *stateCollector) collectLogs(ch chan<- prometheus.Metric) {
	entries, err := os.ReadDir(c.logsDir)
	if !c.note("logs", err) {
		return
	}
	bytes, files := map[string]float64{}, map[string]float64{}
	var statErr error
	for _, e := range entries {
		// A file a roll is preparing is no log yet.
		if !e.Type().IsRegular() || logging.IsReplacement(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			if !os.IsNotExist(err) {
				statErr = fmt.Errorf("stat %s: %w", e.Name(), err)
			}
			continue
		}
		rt := logRuntime(e.Name())
		bytes[rt] += float64(info.Size())
		files[rt]++
	}
	c.note("log_stat", statErr)
	for rt, n := range files {
		ch <- prometheus.MustNewConstMetric(c.logBytes, prometheus.GaugeValue, bytes[rt], rt)
		ch <- prometheus.MustNewConstMetric(c.logFiles, prometheus.GaugeValue, n, rt)
	}
}

func (c *stateCollector) collectWorkspaces(ch chan<- prometheus.Metric) {
	ctx, cancel := clock.System{}.WithTimeout(context.Background(), workspacesReadBound)
	defer cancel()
	counts, err := c.store.CountWorkspaces(ctx)
	if !c.note("workspaces", err) {
		return
	}
	for _, n := range counts {
		ch <- prometheus.MustNewConstMetric(c.workspaces, prometheus.GaugeValue, float64(n.Count), n.Repository, n.Standing)
	}
}

func (c *stateCollector) collectFreeSpace(ch chan<- prometheus.Metric) {
	ctx, cancel := clock.System{}.WithTimeout(context.Background(), fileSpaceReadBound)
	defer cancel()
	space, err := c.store.FileSpace(ctx)
	if !c.note("db_free", err) {
		return
	}
	ch <- prometheus.MustNewConstMetric(c.dbFree, prometheus.GaugeValue, float64(space.FreeBytes()), stateDBName)
}

// stateDBName is the state database's `db` label.
const stateDBName = "wsm"

// RegisterState registers the state collector (the logs under logsDir, the
// workspaces and the free space store answers) and the sizes of the state
// database's files at dbPath (metrics.NewDBFiles). The off surface registers
// nothing.
func (s *Surface) RegisterState(logsDir, dbPath string, store StateStore) error {
	if s == nil {
		return nil
	}
	c := &stateCollector{
		logsDir: logsDir, store: store, log: s.log,
		logBytes:   prometheus.NewDesc(LogBytesName, "Bytes of Zettel's log files, by the runtime that wrote them.", []string{"runtime"}, nil),
		logFiles:   prometheus.NewDesc(LogFilesName, "Zettel's log files, by the runtime that wrote them.", []string{"runtime"}, nil),
		workspaces: prometheus.NewDesc(WorkspacesName, "Workspaces in the registry, by repository and state (open, backlogged, closed).", []string{"repository", "state"}, nil),
		dbFree:     prometheus.NewDesc(DBFreeBytesName, "Bytes of a SQLite database's file that hold nothing, by db.", []string{"db"}, nil),
	}
	if err := s.srv.Registry().Register(c); err != nil {
		return fmt.Errorf("runtimemetrics: register the state collector: %w", err)
	}
	if err := s.srv.Registry().Register(metrics.NewDBFiles(stateDBName, dbPath)); err != nil {
		return fmt.Errorf("runtimemetrics: register the state database's sizes: %w", err)
	}
	return nil
}
