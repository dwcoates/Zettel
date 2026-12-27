package main

// capture_support_test.go: the vendor's own recorded records, written into the
// in-process harness's files.
//
// A recording is one real session (testdata/projects) or one real record per
// kind (tests/testdata/corpus). A subject re-points the few fields that name its own
// session, call or spool and keeps the rest as the vendor wrote it, so what it
// proves holds for the shapes the vendor really sends.

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	storev1 "zettel/proto/store/v1"
	"zettel/shim-claude-sidecar/internal/recorded"
)

const (
	corpusRoot   = "../../../tests/testdata/corpus"
	capturedRoot = "testdata/projects"

	// What the captured session holds, by line: two API responses, each one
	// thinking block and one Bash call. The first call is backgrounded.
	capturedPromptLine    = 3
	capturedThinkingLine  = 7
	capturedBashLine      = 8
	capturedResultLine    = 10
	capturedThinking2Line = 12
	capturedBash2Line     = 13
	capturedResult2Line   = 16

	capturedResponse1 = "msg_011CdwKJSPRurr1J5dkq3UTJ"
	capturedResponse2 = "msg_011CdwKKaU8iPheLaxxxiqX2"
	capturedThinking1 = capturedResponse1 + ":0"
	capturedThinking2 = capturedResponse2 + ":0"
	capturedBash1     = "toolu_01HhE2ReMxc7nhxD3LsRs53L"
	capturedBash2     = "toolu_01BkZUVG3kLG2cH5A2zWBzSx"
	capturedTask1     = "bbkqcvn8k"

	// The recorded subagent: the name of its file, and its identity, which is
	// the call that spawned it.
	corpusSubagentFile = "aef975b7bc3422d4b"
	corpusSubagentCall = "toolu_019w534yMVsDAc3KqJYLGhP8"
	// corpusAsyncTask is the vendor task the recorded async launch names.
	corpusAsyncTask = "a15b5267244c1360e"
)

// vendorRecord is one transcript record a subject may re-point. Every edit
// answers a new record; none changes the one it was given.
type vendorRecord map[string]any

func decodeVendorRecord(t *testing.T, line string) vendorRecord {
	t.Helper()
	var record vendorRecord
	if err := json.Unmarshal([]byte(line), &record); err != nil {
		t.Fatalf("decoding a vendor record: %v\n%s", err, line)
	}
	return record
}

func (r vendorRecord) line(t *testing.T) string {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("encoding a vendor record: %v", err)
	}
	return string(raw)
}

// linesOf encodes records as a transcript's lines.
func linesOf(t *testing.T, records ...vendorRecord) []string {
	t.Helper()
	lines := make([]string, 0, len(records))
	for _, record := range records {
		lines = append(lines, record.line(t))
	}
	return lines
}

func (r vendorRecord) with(fields map[string]any) vendorRecord {
	out := maps.Clone(r)
	maps.Copy(out, fields)
	return out
}

// in re-points a record at the session and directory of the file it is written
// into.
func (r vendorRecord) in(session, cwd string) vendorRecord {
	return r.with(map[string]any{"sessionId": session, "cwd": cwd})
}

// message replaces fields of the record's API message.
func (r vendorRecord) message(t *testing.T, fields map[string]any) vendorRecord {
	t.Helper()
	return r.nested(t, "message", fields)
}

// nested replaces fields of one of the record's objects.
func (r vendorRecord) nested(t *testing.T, key string, fields map[string]any) vendorRecord {
	t.Helper()
	inner, ok := r[key].(map[string]any)
	if !ok {
		t.Fatalf("the record carries no %q object: %v", key, r)
	}
	inner = maps.Clone(inner)
	maps.Copy(inner, fields)
	return r.with(map[string]any{key: inner})
}

// block replaces fields of the record's one content block of kind.
func (r vendorRecord) block(t *testing.T, kind string, fields map[string]any) vendorRecord {
	t.Helper()
	inner, ok := r["message"].(map[string]any)
	if !ok {
		t.Fatalf("the record carries no message: %v", r)
	}
	blocks, _ := inner["content"].([]any)
	edited := make([]any, 0, len(blocks))
	found := 0
	for _, raw := range blocks {
		block, ok := raw.(map[string]any)
		if ok && block["type"] == kind {
			found++
			block = maps.Clone(block)
			maps.Copy(block, fields)
			raw = block
		}
		edited = append(edited, raw)
	}
	if found != 1 {
		t.Fatalf("the record holds %d %q blocks, want the one to edit: %v", found, kind, r)
	}
	return r.message(t, map[string]any{"content": edited})
}

// chainedRecords re-points each record at the one before it, as the vendor's
// parentUuid does: a subset of a capture has lost its links, and the keep-alive
// rule reads them.
func chainedRecords(records ...vendorRecord) []vendorRecord {
	out := make([]vendorRecord, len(records))
	for i, record := range records {
		if i > 0 {
			record = record.with(map[string]any{"parentUuid": out[i-1]["uuid"]})
		}
		out[i] = record
	}
	return out
}

// recordedText reads a recording whole, its recorded home made this machine's.
func recordedText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the recording %s: %v", path, err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("resolving the home a recording is replayed under: %v", err)
	}
	return recorded.Expand(string(raw), home)
}

// corpusText reads one corpus file whole.
func corpusText(t *testing.T, rel string) string {
	t.Helper()
	return recordedText(t, filepath.Join(corpusRoot, rel))
}

// corpusRecords decodes every record of a corpus fixture.
func corpusRecords(t *testing.T, rel string) []vendorRecord {
	t.Helper()
	return decodeVendorRecords(t, corpusText(t, rel))
}

func decodeVendorRecords(t *testing.T, text string) []vendorRecord {
	t.Helper()
	var out []vendorRecord
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, decodeVendorRecord(t, line))
		}
	}
	return out
}

// capturedRecords answers the one captured session, re-pointed at session and
// at the harness's workspace.
func (h *harness) capturedRecords(t *testing.T, session string) []vendorRecord {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(capturedRoot, "*", "*.jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("captured sessions = %v (%v), want the one", files, err)
	}
	records := decodeVendorRecords(t, recordedText(t, files[0]))
	for i, record := range records {
		if _, placed := record["cwd"]; placed {
			records[i] = record.in(session, h.workspace)
		} else if _, named := record["sessionId"]; named {
			records[i] = record.with(map[string]any{"sessionId": session})
		}
	}
	return records
}

// grow appends text to a file the vendor is still writing, stamped with the
// harness's clock.
func (h *harness) grow(t *testing.T, path, text string) {
	t.Helper()
	h.addRaw(t, path, text)
	if err := os.Chtimes(path, h.clock, h.clock); err != nil {
		t.Fatalf("stamping %s: %v", path, err)
	}
}

// rename moves a file, creating the directory it lands in.
func (h *harness) rename(t *testing.T, from, to string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatalf("creating %s: %v", filepath.Dir(to), err)
	}
	if err := os.Rename(from, to); err != nil {
		t.Fatalf("moving %s to %s: %v", from, to, err)
	}
}

// growRecords appends records to a transcript.
func (h *harness) growRecords(t *testing.T, path string, records ...vendorRecord) {
	t.Helper()
	h.grow(t, path, strings.Join(linesOf(t, records...), "\n")+"\n")
}

// rescanAndRead finds the files that appeared since and reads every file.
func (h *harness) rescanAndRead() {
	h.sc.rescan()
	h.readAll()
}

// backgroundShell writes a transcript whose Bash call launched a shell in the
// background and whose result names task and its spool: the captured launch, at
// the harness's clock. It answers the transcript, and the spool's path, which it
// does not write.
func (h *harness) backgroundShell(t *testing.T, session, task, call string) (transcript, spool string) {
	t.Helper()
	spool = h.spoolPath(task)
	return h.transcript(t, session, linesOf(t, h.shellLaunch(t, session, task, call, spool)...)...), spool
}

// spoolPath is where a task's spool is, written or not.
func (h *harness) spoolPath(task string) string {
	return filepath.Join(normalized(h.spool), "claude-501", "proj", "runtime-sess", "tasks", task+".output")
}

// shellLaunch is the captured background launch and its result, re-pointed at a
// task, a call and a spool.
func (h *harness) shellLaunch(t *testing.T, session, task, call, spool string) []vendorRecord {
	t.Helper()
	captured := h.capturedRecords(t, session)
	now := map[string]any{"timestamp": h.clock.UTC().Format("2006-01-02T15:04:05.000Z")}
	return []vendorRecord{
		captured[capturedBashLine].block(t, "tool_use", map[string]any{"id": call}).with(now),
		captured[capturedResultLine].block(t, "tool_result", map[string]any{
			"tool_use_id": call,
			"content": fmt.Sprintf("Command running in background with ID: %s. Output is being written to: %s. "+
				"You will be notified when it completes. To check interim output, use Read on that file path.", task, spool),
		}).nested(t, "toolUseResult", map[string]any{"backgroundTaskId": task}).with(now),
	}
}

// agentLaunch is an Agent call and the recorded async-launch result that names
// its task and spool.
func (h *harness) agentLaunch(t *testing.T, session, task, call, spool string) []vendorRecord {
	t.Helper()
	return []vendorRecord{
		h.callRecord(t, session, "Agent", call, corpusRecords(t, "tool-inputs/agent.jsonl")[0]["input"]),
		corpusRecords(t, "tool-results/agent_async_launch.jsonl")[0].in(session, h.workspace).
			block(t, "tool_result", map[string]any{"tool_use_id": call}).
			nested(t, "toolUseResult", map[string]any{"agentId": task, "outputFile": spool}),
	}
}

// callRecord is the captured tool call re-pointed at another tool.
func (h *harness) callRecord(t *testing.T, session, tool, call string, input any) vendorRecord {
	t.Helper()
	return h.capturedRecords(t, session)[capturedBashLine].
		block(t, "tool_use", map[string]any{"name": tool, "id": call, "input": input})
}

// taskStop is a TaskStop call and the recorded result that stops task. The
// vendor states the stop twice, as an object and as that object's text.
func (h *harness) taskStop(t *testing.T, session, task, taskType string) []vendorRecord {
	t.Helper()
	const call = "toolu_stop_0001"
	stopped := map[string]any{
		"message": "Successfully stopped task: " + task + " (sleep)", "task_id": task, "task_type": taskType, "command": "sleep",
	}
	text, err := json.Marshal(stopped)
	if err != nil {
		t.Fatalf("encoding the stop's text: %v", err)
	}
	return []vendorRecord{
		h.callRecord(t, session, "TaskStop", call, map[string]any{"task_id": task}),
		corpusRecords(t, "tool-results/task_stop.jsonl")[0].in(session, h.workspace).
			block(t, "tool_result", map[string]any{"tool_use_id": call, "content": string(text)}).
			nested(t, "toolUseResult", stopped),
	}
}

// ---- reading what was written ----

// cursorsFor answers every cursor the store ACCEPTED for a path, in order.
func (f *fakeStore) cursorsFor(path string) []*storev1.CursorState {
	var out []*storev1.CursorState
	for _, batch := range f.accepted() {
		if cursor := batch.GetCursorAdvance(); cursor.GetPath() == path {
			out = append(out, cursor)
		}
	}
	return out
}

// entries answers every entry the store accepted, in order.
func (f *fakeStore) entries() []*storev1.StoreEntry {
	var out []*storev1.StoreEntry
	for _, batch := range f.accepted() {
		out = append(out, batch.GetEntries()...)
	}
	return out
}

// shapeKinds answers the kind of every shape observation sent, in order.
func (f *fakeStore) shapeKinds() []string {
	var out []string
	for _, shapes := range f.shapes {
		for _, shape := range shapes {
			out = append(out, shape.GetKind())
		}
	}
	return out
}

// entriesKeyed answers the entries written under one upsert key.
func entriesKeyed(entries []*storev1.StoreEntry, key string) []*storev1.StoreEntry {
	var out []*storev1.StoreEntry
	for _, entry := range entries {
		if entry.GetUpsertKey() == key {
			out = append(out, entry)
		}
	}
	return out
}

// upsertKeys answers every entry's key, in order.
func upsertKeys(entries []*storev1.StoreEntry) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.GetUpsertKey())
	}
	return out
}
