package rolltest

import (
	"os"
	"path/filepath"
	"testing"

	"zettel/logging"
)

// atCap answers a log of Cap standing at it.
func atCap(t *testing.T) (*logging.RotatingFile, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "svc.log")
	log, err := logging.OpenRotating(path, Cap, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = log.Close() })
	if _, err := log.Write([]byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	Fill(t, log, log.Size())
	return log, path
}

func TestFillBringsALogToItsCap(t *testing.T) {
	log, _ := atCap(t)
	if log.Size() != Cap || !log.RollsBefore(1) {
		t.Errorf("size = %d, want the cap %d", log.Size(), Cap)
	}
}

func TestARollThatIsBlockedFailsAndOneThatIsOccupiedIsLeft(t *testing.T) {
	tests := []struct {
		name      string
		stop      func(t testing.TB, path string)
		elsewhere bool
	}{
		{"blocked", func(t testing.TB, path string) { Block(t, path) }, false},
		{"occupied", Occupy, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log, path := atCap(t)
			tt.stop(t, path)

			// Act
			report, stopped := logging.AsRollReport(log.Roll())

			// Assert
			if !stopped || report.Step != logging.StepOpen || report.Elsewhere != tt.elsewhere || report.Size != Cap {
				t.Errorf("report = %+v, want it stopped at the open, elsewhere %v", report, tt.elsewhere)
			}
		})
	}
}

func TestAnUnblockedLogRolls(t *testing.T) {
	// Arrange
	log, path := atCap(t)
	unblock := Block(t, path)

	// Act
	unblock()
	err := log.Roll()

	// Assert
	if err != nil || log.Size() != 0 {
		t.Errorf("Roll = %v at size %d, want a fresh file", err, log.Size())
	}
}

func TestALogRolledByAnotherJoinsItsFile(t *testing.T) {
	// Arrange
	log, path := atCap(t)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	before := &judged{TB: t}
	RolledByAnother(t, path)
	RequireJoined(before, log, info.Mode().Perm())

	// Act
	outcome, err := log.TryRoll()

	// Assert
	if err != nil || outcome != logging.RollJoined {
		t.Errorf("TryRoll = %v, %v; want the file joined", outcome, err)
	}
	if _, err := log.Write([]byte("{}\n")); err != nil {
		t.Fatal(err)
	}
	RequireJoined(t, log, info.Mode().Perm())
	if !before.failed {
		t.Error("RequireJoined passes a log still on its old file")
	}
}

// judged is a testing.TB that only notes that it failed.
type judged struct {
	testing.TB
	failed bool
}

func (j *judged) Helper()               {}
func (j *judged) Errorf(string, ...any) { j.failed = true }

func TestRequireJudgesEveryValue(t *testing.T) {
	want := Record{Operation: "svc.log.roll_failed", Level: "error", Log: "/l/svc.log", Cap: Cap}
	sound := func() map[string]any {
		return map[string]any{"operation": want.Operation, "level": want.Level, "context": map[string]any{
			"log": want.Log, "step": logging.StepOpen, "rolled": false, "size_bytes": float64(Cap), "cap_bytes": float64(Cap), "cause": "no room",
		}}
	}
	joined := func(rec, ctx map[string]any) {
		ctx["step"], ctx["rolled"], ctx["size_bytes"] = logging.StepJoin, true, 0.0
	}
	tests := []struct {
		name   string
		spoil  func(rec, ctx map[string]any)
		refuse bool
	}{
		{"a sound record", func(_, _ map[string]any) {}, false},
		{"a join, where a failure is wanted", joined, true},
		{"another level", func(rec, _ map[string]any) { rec["level"] = "info" }, true},
		{"no log", func(_, ctx map[string]any) { delete(ctx, "log") }, true},
		{"no step", func(_, ctx map[string]any) { delete(ctx, "step") }, true},
		{"no word of whether it rolled", func(_, ctx map[string]any) { delete(ctx, "rolled") }, true},
		{"no size", func(_, ctx map[string]any) { delete(ctx, "size_bytes") }, true},
		{"no cap", func(_, ctx map[string]any) { delete(ctx, "cap_bytes") }, true},
		{"no cause", func(_, ctx map[string]any) { delete(ctx, "cause") }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			rec, judge := sound(), &judged{TB: t}
			tt.spoil(rec, rec["context"].(map[string]any))

			// Act
			got := Require(judge, []map[string]any{{"operation": "svc.other"}, rec}, want)

			// Assert
			if judge.failed != tt.refuse || got["operation"] != want.Operation {
				t.Errorf("failed = %v, want %v", judge.failed, tt.refuse)
			}
		})
	}
}
