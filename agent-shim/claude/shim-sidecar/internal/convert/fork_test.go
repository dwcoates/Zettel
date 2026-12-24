package convert

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// forkedLine stamps `line` as one the vendor's fork copied from `parentUUID`.
func forkedLine(t *testing.T, line, parentUUID string) string {
	t.Helper()
	record := decode(t, line)
	record["forkedFrom"] = map[string]any{"sessionId": "parent-session", "messageUuid": parentUUID}
	raw, err := json.Marshal(record)
	if err != nil {
		t.Fatalf("marshal forked line: %v", err)
	}
	return string(raw)
}

func TestInheritedByFork(t *testing.T) {
	cases := []struct {
		name   string
		record map[string]any
		want   bool
	}{
		{name: "a record the fork copied", record: map[string]any{"forkedFrom": map[string]any{"sessionId": "p", "messageUuid": "u"}}, want: true},
		{name: "a record of the fork's own", record: map[string]any{"type": "user"}, want: false},
		{name: "a null stamp", record: map[string]any{"forkedFrom": nil}, want: false},
		{name: "a stamp that is not an object", record: map[string]any{"forkedFrom": "p"}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			got := inheritedByFork(tc.record)

			// Assert.
			if got != tc.want {
				t.Fatalf("inheritedByFork = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestAForkedRecordStoresNothingWhileTheForksOwnRecordIsStored(t *testing.T) {
	cases := []struct {
		name       string
		forked     bool
		wantStored bool
	}{
		{name: "a prompt the fork copied from the parent", forked: true, wantStored: false},
		{name: "the same prompt said by the fork itself", forked: false, wantStored: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			c := newTestConverter(t)
			line := kaPrompt(t, "u1", "", "p1", "hello")
			if tc.forked {
				line = forkedLine(t, line, "parent-u1")
			}

			// Act.
			entries := convertLines(t, c, line)

			// Assert.
			if stored := len(entries) > 0; stored != tc.wantStored {
				t.Fatalf("stored = %v (%d entries), want %v", stored, len(entries), tc.wantStored)
			}
		})
	}
}

// TestAForkSkipIsLoggedAtDebugWithNoUpsertKey asserts the one record each skip
// leaves: DEBUG, and naming no row, because none was stored.
func TestAForkSkipIsLoggedAtDebugWithNoUpsertKey(t *testing.T) {
	// Arrange.
	c, sink := loggedConverter(t)

	// Act.
	convertLines(t, c,
		forkedLine(t, kaPrompt(t, "u1", "", "p1", "hello"), "parent-u1"),
		forkedLine(t, kaReply(t, "a1", "u1", "msg_1", "hi"), "parent-a1"))

	// Assert.
	var skips []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(sink.String()), "\n") {
		var rec map[string]any
		if json.Unmarshal([]byte(raw), &rec) != nil {
			continue
		}
		if rec["operation"] == "fork-inherited-skip" {
			skips = append(skips, rec)
		}
	}
	if len(skips) != 2 {
		t.Fatalf("fork-inherited-skip records = %d, want one per record (2); log:\n%s", len(skips), sink.String())
	}
	for _, rec := range skips {
		if rec["level"] != "debug" {
			t.Errorf("fork-inherited-skip level = %v, want debug", rec["level"])
		}
		fields, _ := rec["context"].(map[string]any)
		if _, named := fields["upsert_key"]; named {
			t.Errorf("fork-inherited-skip names upsert_key %v, but no row was stored", fields["upsert_key"])
		}
	}
}

// interruptedResultLine is the result a fork's vendor process writes, as the
// fork's OWN record, for a copied call the parent had not finished.
func interruptedResultLine(uuid, callID string) string {
	const said = `"[Tool call interrupted: the session ended before this call's result was recorded, so its outcome is unknown.]"`
	return toolResultLineWithError(uuid, callID, ts2, said, said, true)
}

// TestAForksOwnRecordNeverWritesAUnitTheForkCopied covers every join a fork's
// own record can make to a call its copied context opened. The unit's row is in
// the parent's book, so a write of it from here is one the store skips as a row
// moving between books.
func TestAForksOwnRecordNeverWritesAUnitTheForkCopied(t *testing.T) {
	spawnCall := assistantWith("a0", "msg_0", ts1, toolCall("toolu_parent", "Agent", `{"description":"d","prompt":"p"}`))
	spawnLaunch := toolResultLine("u0", "toolu_parent", ts1, `[{"type":"text","text":"launched"}]`,
		`{"isAsync":true,"agentId":"a9","outputFile":"/tmp/a9.output"}`)

	cases := []struct {
		name   string
		copied []string
		own    []string
	}{
		{
			name:   "an interrupted result for a modeled tool",
			copied: []string{assistantWith("a1", "msg_1", ts1, toolCall("toolu_parent", "Bash", `{"command":"ls"}`))},
			own:    []string{interruptedResultLine("u1", "toolu_parent")},
		},
		{
			name:   "an interrupted result for a tool with no modeled schema",
			copied: []string{assistantWith("a1", "msg_1", ts1, toolCall("toolu_parent", "BrandNewTool", `{}`))},
			own:    []string{interruptedResultLine("u1", "toolu_parent")},
		},
		{
			name:   "an interrupted result for a spawn, whose copied call announced no unit",
			copied: []string{spawnCall},
			own:    []string{interruptedResultLine("u1", "toolu_parent")},
		},
		{
			name: "a skill document for a copied invocation",
			copied: []string{
				assistantWith("a1", "msg_1", ts1, toolCall("toolu_parent", "Skill", `{"skill":"graphify"}`)),
				toolResultLine("u1", "toolu_parent", ts2, `[{"type":"text","text":"graphify"}]`, `{"commandName":"graphify","success":true}`),
			},
			own: []string{`{"type":"user","uuid":"u2","isSidechain":false,"isMeta":true,"sourceToolUseID":"toolu_parent",` +
				`"timestamp":"` + ts2 + `","message":{"role":"user","content":[{"type":"text","text":"# body"}]}}`},
		},
		{
			name:   "a task notification for a copied spawn",
			copied: []string{spawnCall, spawnLaunch},
			own: []string{`{"type":"user","uuid":"u2","isSidechain":false,"timestamp":"` + ts2 +
				`","origin":{"kind":"task-notification"},"message":{"role":"user","content":"<task-notification>\n<task-id>a9</task-id>\n<tool-use-id>toolu_parent</tool-use-id>\n<status>completed</status>\n</task-notification>"}}`},
		},
		{
			name:   "the fork's own TaskStop of a copied spawn",
			copied: []string{spawnCall, spawnLaunch},
			own: []string{
				assistantWith("a2", "msg_2", ts2, toolCall("toolu_stop", "TaskStop", `{"task_id":"a9"}`)),
				toolResultLine("u2", "toolu_stop", ts2, `[{"type":"text","text":"stopped"}]`,
					`{"command":"stop","task_type":"agent","task_id":"a9","message":"stopped"}`),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			c, sink := loggedConverter(t)
			for i, line := range tc.copied {
				if stored := convertLines(t, c, forkedLine(t, line, "parent-"+strconv.Itoa(i))); len(stored) != 0 {
					t.Fatalf("a copied record stored %v, want nothing", allKeys(stored))
				}
			}

			// Act.
			entries := convertLines(t, c, tc.own...)

			// Assert.
			if len(entries) != 1 || vendorKindOf(entries[0]) != "fork/inherited_unit" {
				t.Fatalf("entries = %v, want exactly one fork/inherited_unit residue", allKeys(entries))
			}
			rec := recordForMessage(t, sink, "names a unit the fork copied from its parent")
			if rec["level"] != "debug" {
				t.Errorf("level = %v, want debug", rec["level"])
			}
			fields, _ := rec["context"].(map[string]any)
			if fields["activity_id"] != "toolu_parent" {
				t.Errorf("activity_id = %v, want the parent's unit", fields["activity_id"])
			}
			if key, named := fields["upsert_key"]; named {
				t.Errorf("the record names upsert_key %v, but no row was stored", key)
			}
		})
	}
}

// TestAForksOwnCallStillSettlesBesideACopiedOne answers a copied call and the
// fork's own in one record: only the copied one's unit is withheld.
func TestAForksOwnCallStillSettlesBesideACopiedOne(t *testing.T) {
	// Arrange.
	c := newTestConverter(t)
	convertLines(t, c,
		forkedLine(t, assistantWith("a1", "msg_1", ts1, toolCall("toolu_parent", "Bash", `{"command":"ls"}`)), "p-a1"),
		assistantWith("a2", "msg_2", ts1, toolCall("toolu_own", "Bash", `{"command":"pwd"}`)))
	both := `{"type":"user","uuid":"u1","isSidechain":false,"timestamp":"` + ts2 + `","message":{"role":"user","content":[` +
		`{"type":"tool_result","tool_use_id":"toolu_parent","content":"x","is_error":true},` +
		`{"type":"tool_result","tool_use_id":"toolu_own","content":"x","is_error":true}]}}`

	// Act.
	entries := convertLines(t, c, both)

	// Assert.
	if len(entries) != 2 {
		t.Fatalf("entries = %v, want the fork's own settle and one residue", allKeys(entries))
	}
	if activityOf(entryByKey(t, entries, ActivityKey("toolu_own"))).GetBash().GetFailure() == nil {
		t.Fatal("the fork's own call did not settle as failed")
	}
	if got := vendorKindOf(entries[1]); got != "fork/inherited_unit" {
		t.Fatalf("residue kind = %q, want fork/inherited_unit", got)
	}
}
