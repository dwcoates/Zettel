package heldingress

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"google.golang.org/protobuf/encoding/protojson"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/prompthandler"
)

// FormatVersion is the one entry format this ingress reads. A file naming any
// other version is malformed: a reader that guessed at a newer format could
// deliver a prompt it misread.
const FormatVersion = 1

// Entry is one held prompt, exactly as a producer wrote it:
//
//	{
//	  "version": 1,
//	  "project_dir": "/abs/path/of/the/workspace/worktree",
//	  "idempotency_key": "the key of the SubmitPrompt attempt it re-drives",
//	  "origin": "PROMPT_ORIGIN_USER_SENT",
//	  "said": { ...the SubmitPromptRequest.said UserSaid, in protojson... },
//	  "queued_at": "2026-09-28T12:00:00.000000000Z",
//	  "delivery": "SUBMIT_PROMPT_DELIVERY_DEFERRED",
//	  "reference": { ...a HostWorkspaceNextPromptReference, in protojson... }
//	}
//
// `delivery` is OPTIONAL and mirrors SubmitPromptRequest.delivery: absent is
// the ordinary delivery, and a present one names the zettel.v1
// SubmitPromptDelivery value the attempt asked for.
//
// `reference` is OPTIONAL too: what the prompt referred to when it was sent
// (zettel.v1.HostWorkspaceNextPromptReference), absent when it referred to
// nothing.
//
// One file holds one prompt, so a file is removed exactly when its one prompt
// was accepted. A producer names it `<prefix><UTC timestamp>_<...>.json`, and
// files are ingested in the order of what follows the prefix. The timestamp is
// when the prompt was sent, so that is the order they were sent in.
//
// AN ENTRY WITH A REFERENCE HAS A PREFIX OF ITS OWN (referencePrefix). A daemon
// older than references takes only `held_*.json`: it would quarantine an entry
// with a field it does not know, or deliver it without what it referred to. It
// never sees one so named, and the entry waits for a daemon that reads it. The
// name and the field are therefore held to agree.
type Entry struct {
	// Version is FormatVersion.
	Version int `json:"version"`
	// ProjectDir is the workspace's worktree root, the key it is resolved by.
	ProjectDir string `json:"project_dir"`
	// IdempotencyKey is the key the prompt was first submitted under. It is
	// what makes a prompt the daemon already accepted a duplicate here.
	IdempotencyKey string `json:"idempotency_key"`
	// Origin is the PromptOrigin enum's value NAME, as protojson spells it.
	Origin string `json:"origin"`
	// Said is the composed UserSaid in protojson.
	Said json.RawMessage `json:"said"`
	// QueuedAt is when the producer wrote the entry, an RFC 3339 instant. It
	// is what the entry's held-section card says it was queued at; order is
	// the file name's.
	QueuedAt string `json:"queued_at"`
	// Delivery is the SubmitPromptDelivery value NAME, as protojson spells
	// it, empty for the ordinary delivery.
	Delivery string `json:"delivery,omitempty"`
	// Reference is what the prompt referred to when it was sent, a
	// HostWorkspaceNextPromptReference in protojson; absent when nothing.
	Reference json.RawMessage `json:"reference,omitempty"`
}

// The prefixes of an entry's file name: entryPrefix without a reference, and
// referencePrefix with one.
const (
	entryPrefix     = "held_"
	referencePrefix = "held-ref_"
)

// entryOrder is what entries are ingested in the order of: the file name past
// its prefix, which begins with the instant the entry was written.
func entryOrder(path string) string {
	name := filepath.Base(path)
	if rest, ok := strings.CutPrefix(name, referencePrefix); ok {
		return rest
	}
	return strings.TrimPrefix(name, entryPrefix)
}

// decoded is an entry with its wire fields decoded.
type decoded struct {
	Entry
	origin   conversationv1.PromptOrigin
	said     *conversationv1.UserSaid
	delivery promptstate.Delivery
	queuedAt time.Time
	// reference is nil when the entry names none.
	reference *zettelv1.HostWorkspaceNextPromptReference
}

// parse decodes DATA, the entry file named NAME, refusing anything the ingress could only act
// on by guessing. Unknown fields are refused too: a field this reader does
// not know is a producer writing a format it does not read.
func parse(name string, data []byte) (decoded, error) {
	var entry Entry
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&entry); err != nil {
		return decoded{}, fmt.Errorf("decode the entry: %w", err)
	}
	if decoder.More() {
		return decoded{}, fmt.Errorf("decode the entry: trailing data after the object")
	}
	switch {
	case entry.Version != FormatVersion:
		return decoded{}, fmt.Errorf("version %d is not the format this ingress reads (%d)", entry.Version, FormatVersion)
	case entry.ProjectDir == "" || !filepath.IsAbs(entry.ProjectDir):
		return decoded{}, fmt.Errorf("project_dir %q must be an absolute directory", entry.ProjectDir)
	case entry.IdempotencyKey == "":
		return decoded{}, fmt.Errorf("idempotency_key is required: it is what keeps an accepted prompt from being delivered twice")
	case len(entry.Said) == 0:
		return decoded{}, fmt.Errorf("said is required")
	}
	value, ok := conversationv1.PromptOrigin_value[entry.Origin]
	if !ok || conversationv1.PromptOrigin(value) == conversationv1.PromptOrigin_PROMPT_ORIGIN_UNSPECIFIED {
		return decoded{}, fmt.Errorf("origin %q is not a prompt origin", entry.Origin)
	}
	said := &conversationv1.UserSaid{}
	if err := protojson.Unmarshal(entry.Said, said); err != nil {
		return decoded{}, fmt.Errorf("decode said: %w", err)
	}
	if len(said.GetContent().GetBlocks()) == 0 {
		return decoded{}, fmt.Errorf("said carries no content blocks")
	}
	delivery, err := deliveryOf(entry.Delivery)
	if err != nil {
		return decoded{}, err
	}
	queuedAt, err := time.Parse(time.RFC3339Nano, entry.QueuedAt)
	if err != nil {
		return decoded{}, fmt.Errorf("queued_at %q is not an RFC 3339 instant: %w", entry.QueuedAt, err)
	}
	reference, err := referenceOf(name, entry.Reference)
	if err != nil {
		return decoded{}, err
	}
	return decoded{Entry: entry, origin: conversationv1.PromptOrigin(value), said: said, delivery: delivery, queuedAt: queuedAt, reference: reference}, nil
}

// referenceOf reads the reference RAW of the entry file named NAME, nil when it
// has none. One that names nothing findable is malformed, never read as none:
// the prompt would be delivered without what it referred to.
func referenceOf(name string, raw json.RawMessage) (*zettelv1.HostWorkspaceNextPromptReference, error) {
	named := strings.HasPrefix(name, referencePrefix)
	switch {
	case len(raw) == 0 && named:
		return nil, fmt.Errorf("the file name %q says the entry has a reference, and it has none", name)
	case len(raw) == 0:
		return nil, nil
	case !named:
		return nil, fmt.Errorf("the entry has a reference, which only a file named %s* may have", referencePrefix)
	}
	reference := &zettelv1.HostWorkspaceNextPromptReference{}
	if err := protojson.Unmarshal(raw, reference); err != nil {
		return nil, fmt.Errorf("decode reference: %w", err)
	}
	complete := false
	switch ref := reference.GetReference().(type) {
	case *zettelv1.HostWorkspaceNextPromptReference_Question:
		complete = ref.Question.GetRow().GetValue() != ""
	case *zettelv1.HostWorkspaceNextPromptReference_ResponseWords:
		complete = ref.ResponseWords.GetRow().GetValue() != "" && ref.ResponseWords.GetWords() != ""
	case *zettelv1.HostWorkspaceNextPromptReference_Reply:
		complete = ref.Reply.GetRow().GetValue() != ""
	case *zettelv1.HostWorkspaceNextPromptReference_ChatNode:
		complete = ref.ChatNode.GetNode().GetId() != ""
	}
	if !complete {
		return nil, fmt.Errorf("reference %s does not name what the prompt referred to", raw)
	}
	return reference, nil
}

// deliveryOf reads an entry's delivery by its value NAME through the one
// mapping (prompthandler.DeliveryOf). Absent is the ordinary one; a name this
// reader does not know is malformed, never read as the ordinary delivery.
func deliveryOf(name string) (promptstate.Delivery, error) {
	if name == "" {
		return prompthandler.DeliveryOf(nil)
	}
	value, ok := zettelv1.SubmitPromptDelivery_value[name]
	if !ok {
		return 0, fmt.Errorf("delivery %q is not a delivery this ingress honors", name)
	}
	delivery := zettelv1.SubmitPromptDelivery(value)
	return prompthandler.DeliveryOf(&delivery)
}
