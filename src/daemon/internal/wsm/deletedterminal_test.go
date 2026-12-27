package wsm

import "testing"

const insertTerminalSession = `INSERT INTO sessions (workspace_id, host_session_id, vendor_session_id, config_dir, model, permission_mode, started_at, last_engagement_at, terminal_kind, terminal_detail, terminal_at)
	VALUES ('ws-1', 'h', 'v', '/c', 'opus', 'auto', 1, 1, ?, ?, ?)`

func TestTheDeletedTerminalStep(t *testing.T) {
	tests := []struct {
		name     string
		kind     any
		detail   any
		at       any
		wantKind string
	}{
		{name: "a deleted session becomes a killed one", kind: "deleted", detail: "forget", at: 7, wantKind: "killed"},
		{name: "a killed session is left as it is", kind: "killed", detail: "KillWorkspace", at: 7, wantKind: "killed"},
		{name: "a parked session is left as it is", kind: "parked", detail: "idle past the cutoff", at: 7, wantKind: "parked"},
		{name: "a live session is left live", wantKind: "live"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			step := migrationTo(t, 278)
			path := fixtureAt(t, 277)
			execRaw(t, path, insertTerminalSession, tt.kind, tt.detail, tt.at)

			// Act: the step runs twice, the second run changing nothing.
			execRaw(t, path, step.DDL)
			execRaw(t, path, step.DDL)

			// Assert
			if got := rawScalar[string](t, path, `SELECT coalesce(terminal_kind, 'live') FROM sessions`); got != tt.wantKind {
				t.Errorf("terminal_kind = %q, want %q", got, tt.wantKind)
			}
			want, _ := tt.detail.(string)
			if got := rawScalar[string](t, path, `SELECT coalesce(terminal_detail, '') FROM sessions`); got != want {
				t.Errorf("terminal_detail = %q, want it kept as %q", got, want)
			}
			wantAt, _ := tt.at.(int)
			if got := rawScalar[int](t, path, `SELECT coalesce(terminal_at, 0) FROM sessions`); got != wantAt {
				t.Errorf("terminal_at = %d, want it kept as %d", got, wantAt)
			}
		})
	}
}

func TestTheDeletedTerminalStepIsAdditive(t *testing.T) {
	// Act
	step := migrationTo(t, 278)

	// Assert
	if step.Name != "deleted_terminal" || step.Kind != MigrationAdditive {
		t.Fatalf("migration 278 = %s (%s), want deleted_terminal, additive", step.Name, step.Kind)
	}
}
