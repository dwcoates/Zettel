package server

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"
)

func TestStartupClockHeld(t *testing.T) {
	tests := []struct {
		name        string
		wall, awake time.Duration
		want        bool
	}{
		{"the clocks agree", 8 * time.Second, 8 * time.Second, true},
		{"the reads lie a loaded host's moment apart", 8*time.Second + 90*time.Millisecond, 8 * time.Second, true},
		{"the host slept for a second", 9 * time.Second, 8 * time.Second, false},
		{"the clock was set forward 14 hours", 14*time.Hour + 8*time.Second, 8 * time.Second, false},
		{"the clock was set back a second", 7 * time.Second, 8 * time.Second, false},
		{"the clock was kept right for six hours", 6*time.Hour + 10*time.Second, 6 * time.Hour, true},
		{"the host slept a minute in six hours", 6*time.Hour + time.Minute, 6 * time.Hour, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := startupClockHeld(tt.wall, tt.awake); got != tt.want {
				t.Fatalf("startupClockHeld(%v, %v) = %v, want %v", tt.wall, tt.awake, got, tt.want)
			}
		})
	}
}

// TestReportLatenciesRecordsAStartupOnlyWhenItsClockHeld pins each outcome of
// a reported startup with its one record, which names the milestones.
func TestReportLatenciesRecordsAStartupOnlyWhenItsClockHeld(t *testing.T) {
	tests := []struct {
		name     string
		arrange  func(h *harness, t *zettelv1.EditorStartupTimeline)
		recorded bool
		level    string
		message  string
	}{
		{
			name:     "a startup whose clock held is recorded",
			arrange:  func(*harness, *zettelv1.EditorStartupTimeline) {},
			recorded: true, level: "INFO", message: "recorded the editor's startup milestones",
		},
		{
			name: "a startup the clock was set forward through is not",
			arrange: func(_ *harness, t *zettelv1.EditorStartupTimeline) {
				t.StartedAtMs -= (14 * time.Hour).Milliseconds()
			},
			level: "INFO", message: "the host slept or its clock was set since the editor started; none of the startup is recorded",
		},
		{
			name:    "a startup whose editor exited is not",
			arrange: func(h *harness, _ *zettelv1.EditorStartupTimeline) { h.ProcessAges.pid = editorPID + 1 },
			level:   "INFO", message: "the editor exited before its startup's clock could be checked; none of the startup is recorded",
		},
		{
			name:    "a startup the kernel does not answer for is not, loudly",
			arrange: func(h *harness, _ *zettelv1.EditorStartupTimeline) { h.ProcessAges.err = errors.New("refused") },
			level:   "ERROR", message: "the kernel did not say how long the editor has been awake; none of its startup is recorded",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := &recordingLogger{}
			h := newHarness(t, func(deps *Deps) { deps.Log = &fakeSurfaces{global: log} })
			timeline := startupTimeline(h, 8*time.Second,
				startup(zettelv1.EditorStartupMilestone_EDITOR_STARTUP_MILESTONE_FIRST_PAGE, 4.5))
			tt.arrange(h, timeline)

			// Act
			resp, err := reportBatch(t, h, &zettelv1.ReportLatenciesRequest{EditorStartupTimeline: timeline})

			// Assert
			if err != nil || resp.GetSuccess().GetRecorded() == nil {
				t.Fatalf("ReportLatencies = %v, %v; want the batch taken", resp, err)
			}
			if got := len(h.Latencies.startups()); (got == 1) != tt.recorded || got > 1 {
				t.Fatalf("restarts = %v, want recorded = %v", h.Latencies.startups(), tt.recorded)
			}
			var said []dlog.Context
			for _, rec := range log.at(tt.level) {
				if rec.Message == tt.message {
					said = append(said, rec.Context)
				}
			}
			if len(said) != 1 {
				t.Fatalf("records = %+v, want one %s %q", log.records(), tt.level, tt.message)
			}
			if m, ok := said[0]["milestones"].(map[string]float64); !ok || len(m) != 1 || m["first_page"] != 4.5 {
				t.Fatalf("context = %v, want the milestone and its seconds", said[0])
			}
		})
	}
}

func TestReportLatenciesRefusesAMalformedStartupTimeline(t *testing.T) {
	tests := []struct {
		name  string
		spoil func(*zettelv1.EditorStartupTimeline)
		field string
	}{
		{"no pid", func(t *zettelv1.EditorStartupTimeline) { t.Pid = 0 }, "editor_startup_timeline.pid"},
		{"a negative pid", func(t *zettelv1.EditorStartupTimeline) { t.Pid = -4 }, "editor_startup_timeline.pid"},
		{"no start", func(t *zettelv1.EditorStartupTimeline) { t.StartedAtMs = 0 }, "editor_startup_timeline.started_at_ms"},
		{"no milestone", func(t *zettelv1.EditorStartupTimeline) { t.Milestones = nil }, "editor_startup_timeline.milestones"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			timeline := startupTimeline(h, 8*time.Second,
				startup(zettelv1.EditorStartupMilestone_EDITOR_STARTUP_MILESTONE_INIT, 1))
			tt.spoil(timeline)

			// Act
			_, err := reportBatch(t, h, &zettelv1.ReportLatenciesRequest{EditorStartupTimeline: timeline})

			// Assert
			if code := connectCode(t, err); code != connect.CodeInvalidArgument || !strings.Contains(err.Error(), tt.field+":") {
				t.Fatalf("err = %v, want InvalidArgument naming %s", err, tt.field)
			}
			if got := h.Latencies.startups(); len(got) != 0 {
				t.Fatalf("restarts = %v, want none", got)
			}
		})
	}
}

// TestReportLatenciesPassesOverAnOlderEditorsStartup pins what a rollout meets:
// an Emacs from before the timeline sends its milestones in the retired field,
// timed from a later instant. They are not recorded, and the rest is.
func TestReportLatenciesPassesOverAnOlderEditorsStartup(t *testing.T) {
	// Arrange
	h := newHarness(t)
	body := `{"editorStartup":[{"milestone":"EDITOR_STARTUP_MILESTONE_INIT","spawned":{},"secondsSinceProcessStart":1.0}],` +
		`"editorLatencies":[{"kind":"EDITOR_LATENCY_KIND_STALL","seconds":0.25}]}`

	// Act
	resp, err := h.HTTP.Client().Post(h.HTTP.URL+zettelv1connect.ZettelReportLatenciesProcedure, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	// Assert
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %s, want the batch taken", resp.Status)
	}
	if got := h.Latencies.startups(); len(got) != 0 {
		t.Fatalf("restarts = %v, want none", got)
	}
	if got := h.Latencies.editorLatencies(); len(got) != 1 {
		t.Fatalf("editor latencies = %v, want the one beside them", got)
	}
}
