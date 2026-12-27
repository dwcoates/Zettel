package main

import (
	"context"
	"fmt"
	"time"
	"zettel/shared/layout"

	"zettel/daemon/internal/merge"
	"zettel/shared/dlog"
	"zettel/shared/scriptrunner"
)

// The deploy's window read is one read of every system's warnings and errors over a
// deploy's window: bin/logs.sh --all --level warn, which opens only each
// sink's warnings file (src/proto/vocab/log-warnings-sink.json). Measured
// 2026-11-17 over 1,404 log files (10 GB) for a 20-minute window: 0.86s cold,
// 0.52s warm, before any warnings file existed, so the read was the reader's
// discovery of every sink. (Before the warnings files the same read filtered
// every record ever written: 7s measured on 2026-11-15, and it outlived an 18s
// bound on 2026-11-17, holding the merge queue.) Measured again 2026-11-24
// over 11,830 log files: 0.96-0.99s warm idle, most of it logs.sh building
// five reader arguments per daemon workspace in bash; the then 3s bound timed
// out at 3003ms on 2026-11-25 during a handover.
//
// Since the reader enumerates the workspaces' logs itself, measured
// 2026-11-25 over 11,972 log files and 1,627 daemon workspaces, the window of
// that timeout (51s) read in 0.40-0.50s over ten runs on a host at load
// average 8. That idle figure underestimated the read under a deploy: the 28
// records of daemon.merge.logs_read over the 14 handovers of 2026-11-25
// 17:48-22:05Z, each read during the handover that brought the daemon up, took
// 319-1621ms, the first read of each handover the slower (536-1621ms).
//
// logsReadMeasured is that healthy worst case under handover load, of a
// window holding few records.
const logsReadMeasured = 1621 * time.Millisecond

// logsReadPerRecord is what each record the window holds adds: 623,915
// records read in 5.34-5.61s, 9.0us each, measured 2026-12-25 over the window
// that outlived the fixed bound of 4.863s this file held until then.
const logsReadPerRecord = 9 * time.Microsecond

// logsReadExpected is how long a healthy read of a window holding RECORDS
// records takes.
func logsReadExpected(records int64) time.Duration {
	return logsReadMeasured + time.Duration(records)*logsReadPerRecord
}

// logsReadBound bounds a read at three times its expected time.
func logsReadBound(records int64) time.Duration { return 3 * logsReadExpected(records) }

// opLogsRead is the operation of the record every window read leaves.
const opLogsRead = "daemon.merge.logs_read"

// lineRunner runs a script and answers its output (scriptrunner.Runner).
type lineRunner interface {
	RunLinesWith(ctx context.Context, dir string, argv []string, opts scriptrunner.Options, onLine func(string)) (scriptrunner.Run, error)
}

// logsReader is the deploy intake's log reader (merge.Deps.ReadLogs): agent-
// repl's own bin/logs.sh, under MODULEROOT, read as JSONL over the span. A
// read that fails, times out or prints no records is an error: the intake's
// facts are never a guess.
func logsReader(runner lineRunner, moduleRoot string, log dlog.Logger) merge.LogReader {
	return func(ctx context.Context, repoDir string, since, until time.Time, expected int64) ([]merge.LogRecord, error) {
		script, err := layout.SourcePath(moduleRoot, layout.LogsScript)
		if err != nil {
			return nil, fmt.Errorf("zettel: find the log reader: %w", err)
		}
		bound := logsReadBound(expected)
		argv := []string{script, "--all", "--json", "--level", "warn",
			"--since", since.UTC().Format(time.RFC3339Nano), "--until", until.UTC().Format(time.RFC3339Nano)}
		run, err := runner.RunLinesWith(ctx, repoDir, argv, scriptrunner.Options{Timeout: bound}, func(string) {})
		if err != nil {
			return nil, fmt.Errorf("zettel: run %s: %w", script, err)
		}
		fields := dlog.Context{
			"duration_ms":      run.Wall.Milliseconds(),
			"bound_ms":         bound.Milliseconds(),
			"expected_ms":      logsReadExpected(expected).Milliseconds(),
			"expected_records": expected,
			"since":            since.UTC().Format(time.RFC3339Nano),
			"until":            until.UTC().Format(time.RFC3339Nano),
		}
		if run.TimedOut {
			fields["outcome"] = "timed_out"
			log.Error(opLogsRead, "the deploy's window read outlived its bound", fields)
			return nil, fmt.Errorf("zettel: %s outlived its bound of %s (expected %s for %d records)", script, bound, logsReadExpected(expected), expected)
		}
		if run.ExitCode != 0 {
			return nil, fmt.Errorf("zettel: %s exited %d: %s", script, run.ExitCode, run.Output)
		}
		records, err := merge.ParseLogLines(run.Output)
		if err != nil {
			return nil, err
		}
		fields["records"] = len(records)
		log.Info(opLogsRead, "read the deploy's window", fields)
		return records, nil
	}
}
