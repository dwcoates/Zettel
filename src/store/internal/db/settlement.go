package db

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	conversationv1 "zettel/proto/conversation/v1"
	"zettel/shim-store/internal/logging"
)

// settlement.go — which detached runs the record already holds as ENDED, and
// the lookup the sidecar asks it through before its LOST policy tracks a run.
//
// WHY IT EXISTS. The sidecar used to know that a run settled only in its own
// memory. A restarted sidecar resumes each file at its committed cursor, past
// the terminator it already converted, so it re-tracked a finished run from its
// quiet file and later concluded it LOST — and that LOST terminal superseded
// the real one (2026-09-30, docs/design/protobuf-design/run-settlements.md). The
// settle is durable in exactly one place, the run's `detached_work` row, so
// that is what answers.
//
// A RUN IS SETTLED ONLY WHEN EVERY ROW ITS ORIGIN UNIT LOCATES HAS ENDED. The
// table holds one row per run by construction (resolveDetachedRowKey); should
// two ever share an origin, one still live means the record does not hold the
// run as ended, and the answer leaves it out rather than guessing it settled.
// A run with no row is left out too: absence is "not settled", never an error.

// runSettlementsSQL answers each asked run whose rows have all ended, with the
// latest end instant and that row's terminal: SQLite reads a bare column beside a
// lone MAX() from the row that MAX() chose (https://www.sqlite.org/lang_select.html,
// "Bare columns in an aggregate query"). The `%s` is expanded to the asked ids (expandInList). At
// package scope so the suite EXPLAINs the production text itself.
const runSettlementsSQL = `
	  SELECT origin_unit, MAX(ended_at_ms), terminal FROM detached_work
	  WHERE origin_unit IN (%s)
	  GROUP BY origin_unit
	  HAVING COUNT(*) = COUNT(ended_at_ms)
	  ORDER BY origin_unit ASC`

// SettledRun is one asked run the record holds as ended.
type SettledRun struct {
	RunID     string
	EndedAtMs int64
	Ending    RunEnding
}

// RunEnding is what a run's recorded ending rests on.
type RunEnding int

const (
	// RunEndingUnread is an ending whose stored terminal could not be read, so
	// the store does not say what it rests on. It is the zero value, so an
	// ending nobody read is never taken for one on evidence.
	RunEndingUnread RunEnding = iota
	// RunEndingOnEvidence is the run's own terminator, the vendor's
	// notification, or a person's stop.
	RunEndingOnEvidence
	// RunEndingLost is the reader's "we stopped seeing it".
	RunEndingLost
)

// agentFrameUpdate is the field a terminal that is a whole AgentFrame carries
// and one that is a bare AgentBash never does (recordedEnding).
var agentFrameUpdate = (&conversationv1.AgentFrame{}).ProtoReflect().Descriptor().Fields().ByName("update").Number()

// recordedEnding reads what an ended row's TERMINAL rests on.
//
// THE COLUMN HOLDS ONE OF TWO MESSAGES: a shell run's own terminal is its
// AgentBash (applyBashLifecycle), and a row its spawning call's settle closed
// holds that activity's whole AgentFrame (closeDetachedByOrigin). Nothing beside
// it says which, and either's bytes may well decode as the other, so they are
// told apart by a field only one of them has: an activity's frame is always on
// its `update` arm, whose number is no arm of a terminal AgentBash.
func recordedEnding(terminal []byte) (RunEnding, error) {
	if len(terminal) == 0 {
		return RunEndingUnread, errors.New("the row has ended and holds no terminal")
	}
	fromActivity, err := hasField(terminal, agentFrameUpdate)
	if err != nil {
		return RunEndingUnread, err
	}
	if fromActivity {
		frame := &conversationv1.AgentFrame{}
		if err := proto.Unmarshal(terminal, frame); err != nil {
			return RunEndingUnread, fmt.Errorf("the terminal is no agent frame: %w", err)
		}
		activity := frame.GetUpdate().GetActivity()
		if activity == nil || !activityIsTerminal(activity) {
			return RunEndingUnread, errors.New("the terminal is an agent frame that settles no activity")
		}
		return endingOf(settlesLost(activity)), nil
	}
	bash := &conversationv1.AgentBash{}
	if err := proto.Unmarshal(terminal, bash); err != nil {
		return RunEndingUnread, fmt.Errorf("the terminal is no shell frame: %w", err)
	}
	if bash.GetSuccess() == nil && bash.GetFailure() == nil {
		return RunEndingUnread, errors.New("the terminal is a shell frame that ends no run")
	}
	return endingOf(bashIsLost(bash)), nil
}

// endingOf names an ending that was read.
func endingOf(lost bool) RunEnding {
	if lost {
		return RunEndingLost
	}
	return RunEndingOnEvidence
}

// hasField reports whether a serialized message carries field WANT at its top
// level.
func hasField(message []byte, want protowire.Number) (bool, error) {
	for len(message) > 0 {
		number, _, length := protowire.ConsumeField(message)
		if length < 0 {
			return false, fmt.Errorf("the terminal is no serialized message: %w", protowire.ParseError(length))
		}
		if number == want {
			return true, nil
		}
		message = message[length:]
	}
	return false, nil
}

// RunSettlements answers which of the asked runs the record holds as ended,
// by the spawning call's activity id (the row's origin unit). A run absent from
// the answer is not settled. No ids, or an empty id, is refused before any
// statement runs.
//
// A TERMINAL THAT CANNOT BE READ LEAVES ITS RUN'S ENDING UNSTATED, recorded at
// ERROR, and fails nothing else: the run has ended either way, and refusing the
// lookup would keep every run asked about beside it from being tracked.
func (d *DB) RunSettlements(ctx context.Context, runIDs []string) ([]SettledRun, error) {
	base := logging.Fields{Operation: "store.db.run-settlements", Table: "detached_work"}
	args, err := idListArgs(runIDs, "run_ids",
		"run_ids is empty — the lookup names the runs it answers", "a run id is empty — every asked id names a run")
	if err != nil {
		return nil, d.refuse(base, err)
	}
	started := d.mono()
	rows, err := d.read.QueryContext(ctx, expandInList(runSettlementsSQL, len(args)), args...)
	if err != nil {
		return nil, d.refuse(base, storagef(err, "reading the settlements of %d run(s)", len(args)))
	}
	defer rows.Close() //nolint:errcheck // the deferred close of a read
	var out []SettledRun
	for rows.Next() {
		var settled SettledRun
		var terminal []byte
		if err := rows.Scan(&settled.RunID, &settled.EndedAtMs, &terminal); err != nil {
			return nil, d.refuse(base, storagef(err, "reading a run settlement"))
		}
		ending, err := recordedEnding(terminal)
		if err != nil {
			unread := base
			unread.Level = "error"
			unread.ActivityID = settled.RunID
			d.log.Log(unread, "this run's ending is answered without what it rests on, since its stored terminal ({terminal_bytes} bytes) could not be read: {cause}",
				logging.Values{"terminal_bytes": len(terminal), "cause": err.Error()})
		}
		settled.Ending = ending
		out = append(out, settled)
	}
	if err := rows.Err(); err != nil {
		return nil, d.refuse(base, storagef(err, "reading the settlements of %d run(s)", len(args)))
	}
	d.observeQuery(StatementRunSettlements, "detached_work", base, started, int64(len(out)))
	d.traceStatement(ctx, StatementRunSettlements, "detached_work", base, int64(len(out)))
	d.log.LogVerbose(base, "answered {answered} settled run(s) of {asked} asked", logging.Values{"answered": len(out), "asked": len(args)})
	return out, nil
}
