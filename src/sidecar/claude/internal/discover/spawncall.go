package discover

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"strings"

	"zettel/shim-claude-sidecar/internal/readmeter"
)

// spawningTools are the vendor tools whose call spawns a subagent: a Task or
// Agent call, and a Skill whose skill runs in a subagent of its own.
var spawningTools = map[string]bool{"Agent": true, "Task": true, "Skill": true}

// errNoSpawningCall and errAmbiguousSpawningCall are why spawningCall named
// no call: none answers the subagent's prompt, or more than one does.
var (
	errNoSpawningCall        = errors.New("no unclaimed spawning call in the parent transcript answers the subagent's prompt")
	errAmbiguousSpawningCall = errors.New("more than one unclaimed spawning call in the parent transcript answers the subagent's prompt")
)

// spawningCall finds the call that spawned the subagent whose transcript is
// at PATH when its meta names none (2026-10-19: the vendor wrote a Skill
// subagent's meta without its toolUseId when the user rejected the Skill
// call as it started). The spawning call's tool_use_id IS the subagent's
// AgentId under the cross-plane minting rule, so it is read where the vendor
// did record it: the parent transcript's assistant records of the SAME prompt
// (the subagent's first record's promptId) carry the spawning tool_use, and a
// call a sibling's meta already names spawned that sibling. EXACTLY ONE
// unclaimed call answers; none or several is an error, never a guess.
//
// THE ANSWER IS KEPT while nothing it was read from changes: the parent, the
// subagent's transcript, the directory of the metas and each meta. The parent
// is read WHOLE, and a rescan asks this about the same subagent every time
// (2026-12-24), so an unchanged one costs a stat per file instead. An answer
// that a failed read produced is never kept.
func (d *Discoverer) spawningCall(path string) (string, error) {
	if last := d.spawnCalls[path]; last != nil && last.stands(d.files) {
		last.pass = d.pass
		return last.value, last.err
	}
	look := d.now()
	subagents := filepath.Dir(path)
	parent := filepath.Dir(subagents) + ".jsonl"
	// EVERY STAMP IS TAKEN BEFORE WHAT IT STANDS FOR IS READ, so a write in
	// between moves the file past the stamp kept.
	under, settled := d.stampAll(look, path, parent, subagents)
	metas, err := d.metasIn(subagents)
	if err != nil {
		delete(d.spawnCalls, path)
		return "", err
	}
	metasUnder, metasSettled := d.stampAll(look, metas...)
	call, err := d.readSpawningCall(path, parent, metas)
	var failed *fs.PathError
	d.spawnCalls[path] = &kept[string]{
		value: call, err: err, pass: d.pass,
		under:   append(under, metasUnder...),
		trusted: settled && metasSettled && !errors.As(err, &failed),
	}
	return call, err
}

// readSpawningCall is spawningCall read from the disk.
func (d *Discoverer) readSpawningCall(path, parent string, metas []string) (string, error) {
	prompt, err := d.firstPromptID(path)
	if err != nil {
		return "", err
	}
	claimed, err := d.claimedCalls(metas)
	if err != nil {
		return "", err
	}
	calls, err := d.promptSpawningCalls(parent, prompt)
	if err != nil {
		return "", err
	}
	var unclaimed []string
	for _, id := range calls {
		if !claimed[id] {
			unclaimed = append(unclaimed, id)
		}
	}
	switch len(unclaimed) {
	case 1:
		return unclaimed[0], nil
	case 0:
		return "", fmt.Errorf("%w (prompt %s in %s)", errNoSpawningCall, prompt, parent)
	}
	return "", fmt.Errorf("%w (prompt %s in %s: %s)", errAmbiguousSpawningCall, prompt, parent, strings.Join(unclaimed, ", "))
}

// transcriptRecord is the part of a transcript record spawningCall reads.
type transcriptRecord struct {
	Type     string `json:"type"`
	PromptID string `json:"promptId"`
	Message  struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

// contentBlock is the part of a message content block spawningCall reads.
type contentBlock struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

// firstPromptID is the promptId of the transcript's first record.
func (d *Discoverer) firstPromptID(path string) (string, error) {
	f, err := d.files.Open(path)
	if err != nil {
		return "", fmt.Errorf("reading the subagent transcript %s: %w", path, err)
	}
	defer f.Close()
	scanner := transcriptScanner(path, f)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return "", fmt.Errorf("reading the subagent transcript %s: %w", path, err)
		}
		return "", fmt.Errorf("the subagent transcript %s has no record", path)
	}
	var first transcriptRecord
	if err := json.Unmarshal(scanner.Bytes(), &first); err != nil {
		return "", fmt.Errorf("parsing the first record of %s: %w", path, err)
	}
	if first.PromptID == "" {
		return "", fmt.Errorf("the first record of %s names no promptId", path)
	}
	return first.PromptID, nil
}

// metasIn is every meta file in the SUBAGENTS directory, in name order.
func (d *Discoverer) metasIn(subagents string) ([]string, error) {
	entries, err := d.files.ReadDir(subagents)
	if err != nil {
		return nil, fmt.Errorf("listing the metas in %s: %w", subagents, err)
	}
	var metas []string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".meta.json") {
			metas = append(metas, filepath.Join(subagents, entry.Name()))
		}
	}
	return metas, nil
}

// claimedCalls is every spawning call the METAS name.
func (d *Discoverer) claimedCalls(metas []string) (map[string]bool, error) {
	claimed := map[string]bool{}
	for _, p := range metas {
		meta, absent, err := d.readMeta(p)
		if err := errors.Join(absent, err); err != nil {
			return nil, err
		}
		if meta.ToolUseID != "" {
			claimed[meta.ToolUseID] = true
		}
	}
	return claimed, nil
}

// promptSpawningCalls is every spawning tool_use the PARENT transcript's
// assistant records of PROMPT carry, in order. The vendor stamps promptId on
// a prompt's user records only (the prompt and its tool results), so an
// assistant record belongs to the prompt the latest stamped record named.
func (d *Discoverer) promptSpawningCalls(parent, prompt string) ([]string, error) {
	f, err := d.files.Open(parent)
	if err != nil {
		return nil, fmt.Errorf("reading the parent transcript %s: %w", parent, err)
	}
	defer f.Close()
	scanner := transcriptScanner(parent, f)
	var calls []string
	current := ""
	for scanner.Scan() {
		var record transcriptRecord
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			return nil, fmt.Errorf("parsing a record of %s: %w", parent, err)
		}
		if record.PromptID != "" {
			current = record.PromptID
		}
		if record.Type != "assistant" || current != prompt {
			continue
		}
		var blocks []contentBlock
		if err := json.Unmarshal(record.Message.Content, &blocks); err != nil {
			continue
		}
		for _, b := range blocks {
			if b.Type == "tool_use" && spawningTools[b.Name] && b.ID != "" {
				calls = append(calls, b.ID)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading the parent transcript %s: %w", parent, err)
	}
	return calls, nil
}

// transcriptScanner reads the transcript at path record by record: one line
// each, of up to 64 MiB, since a record carries a whole tool result.
func transcriptScanner(path string, f io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(readmeter.Reader(path, f))
	scanner.Buffer(make([]byte, 0, 64*1024), 64*1024*1024)
	return scanner
}
