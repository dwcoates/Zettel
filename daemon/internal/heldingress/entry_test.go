package heldingress

import (
	"strings"
	"testing"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

const validSaid = `{"content":{"blocks":[{"text":{"text":"hello"}}]}}`

// entryJSON builds an entry document with one field overridden by a raw
// JSON fragment ("" leaves the field out).
func entryJSON(overrides map[string]string) string {
	fields := []struct{ name, value string }{
		{"version", "1"},
		{"project_dir", `"/work/one"`},
		{"idempotency_key", `"k-1"`},
		{"origin", `"PROMPT_ORIGIN_USER_SENT"`},
		{"said", validSaid},
		{"queued_at", `"2026-09-28T12:00:00Z"`},
	}
	var parts []string
	for _, f := range fields {
		value := f.value
		if o, ok := overrides[f.name]; ok {
			value = o
		}
		if value == "" {
			continue
		}
		parts = append(parts, `"`+f.name+`":`+value)
	}
	for name, value := range overrides {
		known := false
		for _, f := range fields {
			known = known || f.name == name
		}
		if !known {
			parts = append(parts, `"`+name+`":`+value)
		}
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func TestParseDecodesAWellFormedEntry(t *testing.T) {
	// Arrange
	data := []byte(entryJSON(nil))

	// Act
	got, err := parse("held_1_a.json", data)

	// Assert
	if err != nil {
		t.Fatalf("parse = %v, want a decoded entry", err)
	}
	if got.origin != conversationv1.PromptOrigin_PROMPT_ORIGIN_USER_SENT {
		t.Fatalf("origin = %v, want PROMPT_ORIGIN_USER_SENT", got.origin)
	}
	if text := got.said.GetContent().GetBlocks()[0].GetText().GetText(); text != "hello" {
		t.Fatalf("said text = %q, want hello", text)
	}
	if got.IdempotencyKey != "k-1" || got.ProjectDir != "/work/one" {
		t.Fatalf("entry = %+v, want the written key and directory", got.Entry)
	}
}

func TestParseRefusesAnEntryItCouldOnlyActOnByGuessing(t *testing.T) {
	tests := []struct {
		name      string
		body      string
		wantCause string
	}{
		{name: "another format version", body: entryJSON(map[string]string{"version": "2"}), wantCause: "version 2"},
		{name: "a relative project dir", body: entryJSON(map[string]string{"project_dir": `"work/one"`}), wantCause: "absolute"},
		{name: "no project dir", body: entryJSON(map[string]string{"project_dir": ""}), wantCause: "absolute"},
		{name: "no idempotency key", body: entryJSON(map[string]string{"idempotency_key": ""}), wantCause: "idempotency_key"},
		{name: "no said", body: entryJSON(map[string]string{"said": ""}), wantCause: "said is required"},
		{name: "an unknown origin", body: entryJSON(map[string]string{"origin": `"PROMPT_ORIGIN_NOPE"`}), wantCause: "not a prompt origin"},
		{name: "the unspecified origin", body: entryJSON(map[string]string{"origin": `"PROMPT_ORIGIN_UNSPECIFIED"`}), wantCause: "not a prompt origin"},
		{name: "a said with no blocks", body: entryJSON(map[string]string{"said": `{"content":{"blocks":[]}}`}), wantCause: "no content blocks"},
		{name: "a said that is not a UserSaid", body: entryJSON(map[string]string{"said": `{"words":"hi"}`}), wantCause: "decode said"},
		{name: "an unknown field", body: entryJSON(map[string]string{"priority": `"high"`}), wantCause: "unknown field"},
		{name: "a queued_at that is not an instant", body: entryJSON(map[string]string{"queued_at": `"yesterday"`}), wantCause: "queued_at"},
		{name: "trailing data", body: entryJSON(nil) + `{}`, wantCause: "trailing data"},
		{name: "a truncated document", body: entryJSON(nil)[:20], wantCause: "decode the entry"},
		{name: "an unknown delivery", body: entryJSON(map[string]string{"delivery": `"SUBMIT_PROMPT_DELIVERY_NOPE"`}), wantCause: "not a delivery"},
		{name: "the unspecified delivery", body: entryJSON(map[string]string{"delivery": `"SUBMIT_PROMPT_DELIVERY_UNSPECIFIED"`}), wantCause: "never UNSPECIFIED"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			_, err := parse("held_1_a.json", []byte(tc.body))

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.wantCause) {
				t.Fatalf("parse(%s) = %v, want a refusal naming %q", tc.body, err, tc.wantCause)
			}
		})
	}
}

func TestParseReadsTheEntrysDelivery(t *testing.T) {
	tests := []struct {
		name  string
		field string
		want  promptstate.Delivery
	}{
		{name: "an absent delivery is ordinary", field: "", want: promptstate.DeliveryOrdinary},
		{name: "a deferred delivery", field: `"SUBMIT_PROMPT_DELIVERY_DEFERRED"`, want: promptstate.DeliveryDeferred},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			overrides := map[string]string{}
			if tc.field != "" {
				overrides["delivery"] = tc.field
			}
			data := []byte(entryJSON(overrides))

			// Act
			got, err := parse("held_1_a.json", data)

			// Assert
			if err != nil || got.delivery != tc.want {
				t.Fatalf("parse = (%v, %v), want delivery %s", got.delivery, err, tc.want)
			}
		})
	}
}

func TestParseReadsWhatTheEntryRefersTo(t *testing.T) {
	tests := []struct {
		name, reference string
		want            func(*zettelv1.HostWorkspaceNextPromptReference) string
		wantValue       string
	}{
		{name: "a question about a card", reference: `{"question":{"row":{"value":"r-1"}}}`,
			want: func(r *zettelv1.HostWorkspaceNextPromptReference) string { return r.GetQuestion().GetRow().GetValue() }, wantValue: "r-1"},
		{name: "highlighted words", reference: `{"responseWords":{"row":{"value":"r-1"},"words":"these"}}`,
			want: func(r *zettelv1.HostWorkspaceNextPromptReference) string { return r.GetResponseWords().GetWords() }, wantValue: "these"},
		{name: "a reply", reference: `{"reply":{"row":{"value":"r-1"}}}`,
			want: func(r *zettelv1.HostWorkspaceNextPromptReference) string { return r.GetReply().GetRow().GetValue() }, wantValue: "r-1"},
		{name: "a chat's answer", reference: `{"chatNode":{"node":{"id":"n-1"}}}`,
			want: func(r *zettelv1.HostWorkspaceNextPromptReference) string { return r.GetChatNode().GetNode().GetId() }, wantValue: "n-1"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			data := []byte(entryJSON(map[string]string{"reference": tc.reference}))

			// Act
			got, err := parse("held-ref_1_a.json", data)

			// Assert
			if err != nil {
				t.Fatalf("parse = %v, want the reference read", err)
			}
			if value := tc.want(got.reference); value != tc.wantValue {
				t.Fatalf("reference = %v, want %q", got.reference, tc.wantValue)
			}
		})
	}
}

func TestParseRefusesAReferenceItCouldOnlyActOnByGuessing(t *testing.T) {
	reply := `{"reply":{"row":{"value":"r-1"}}}`
	tests := []struct {
		name, file, reference, wantCause string
	}{
		{name: "a name that promises one the entry has not", file: "held-ref_1_a.json", wantCause: "it has none"},
		{name: "a reference in a file an older daemon would take", file: "held_1_a.json", reference: reply, wantCause: "only a file named held-ref_*"},
		{name: "an arm this reader does not know", file: "held-ref_1_a.json", reference: `{"telepathy":{}}`, wantCause: "decode reference"},
		{name: "a reference to nothing", file: "held-ref_1_a.json", reference: `{"none":{}}`, wantCause: "does not name"},
		{name: "no arm", file: "held-ref_1_a.json", reference: `{}`, wantCause: "does not name"},
		{name: "a question of no card", file: "held-ref_1_a.json", reference: `{"question":{}}`, wantCause: "does not name"},
		{name: "a highlight with no words", file: "held-ref_1_a.json", reference: `{"responseWords":{"row":{"value":"r-1"}}}`, wantCause: "does not name"},
		{name: "a reply to no row", file: "held-ref_1_a.json", reference: `{"reply":{}}`, wantCause: "does not name"},
		{name: "a chat's answer without its id", file: "held-ref_1_a.json", reference: `{"chatNode":{}}`, wantCause: "does not name"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			overrides := map[string]string{}
			if tc.reference != "" {
				overrides["reference"] = tc.reference
			}

			// Act
			_, err := parse(tc.file, []byte(entryJSON(overrides)))

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.wantCause) {
				t.Fatalf("parse = %v, want a refusal naming %q", err, tc.wantCause)
			}
		})
	}
}
