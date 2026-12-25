package headless

import (
	"encoding/json"
	"fmt"
	"strings"

	"zettel/daemon/internal/vendorcall"
)

// EVERY RUN IS READ AS THE CLI'S EVENT STREAM (`--output-format stream-json
// --verbose --include-partial-messages`): one JSON object per line, the
// vendor's every assistant message with its own usage, and the result envelope
// last. The stream is the one shape that states each vendor call's usage, which
// the spend series count (vendorcall), and its result envelope is the answer a
// run returns.
//
// AN ASSISTANT MESSAGE NEVER STATES THE CALL'S OUTPUT: its usage is the one the
// response opened with, a handful of tokens however long the answer became. The
// final count is on the `message_delta` that ends the response, which the CLI
// writes only when it is asked for partial messages.

// streamFormat is the one output format every run asks the CLI for.
const streamFormat = "stream-json"

// syntheticModel is the model the CLI names a message it wrote itself with
// (conversation.v1.ModelMarker SYNTHETIC): no vendor call.
const syntheticModel = "<synthetic>"

// streamLine is the slice of one stream line this package reads.
type streamLine struct {
	Type    string `json:"type"`
	Message *struct {
		ID    string       `json:"id"`
		Model string       `json:"model"`
		Usage *streamUsage `json:"usage"`
	} `json:"message"`
	// Event is the vendor API's own stream event, on a `stream_event` line.
	// It is decoded there alone: other lines carry an `event` of another shape
	// (a `system` line's is a string).
	Event json.RawMessage `json:"event"`
	// Parent is the call whose subagent the line belongs to, "" for the run's
	// own loop.
	Parent  string `json:"parent_tool_use_id"`
	Result  string `json:"result"`
	IsError bool   `json:"is_error"`
	Subtype string `json:"subtype"`
}

// streamUsage is one assistant message's usage.
type streamUsage struct {
	InputTokens   uint64 `json:"input_tokens"`
	OutputTokens  uint64 `json:"output_tokens"`
	CacheRead     uint64 `json:"cache_read_input_tokens"`
	CacheCreation uint64 `json:"cache_creation_input_tokens"`
	Split         *struct {
		OneHour uint64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
}

// call is one vendor call's usage, by message id.
type call struct {
	model  string
	tokens vendorcall.Tokens
}

// stream is a run's stdout, read line by line as it comes: the result
// envelope, when the run stated one, and every vendor call it stated, each
// once (one per message id, its largest restatement). A line that does not
// parse breaks the stream: what was read before it stands, and nothing after
// it is read.
type stream struct {
	lines int
	// begun reports that the run may have taken its question: it wrote a line
	// a process still waiting for one does not. That one writes system lines
	// other than `init` alone; a line nobody can read may be anything.
	begun  bool
	result *envelope
	calls  []vendorcall.Call
	byID   map[string]int
	// answering is the message id each loop's response has, by streamLine.Parent.
	answering map[string]string
	// ended holds the message ids whose final output was stated.
	ended map[string]bool
	// told is how many of calls were already handed to the spend sink.
	told int
	// err is why the stream broke, nil while it reads.
	err error
	// said is everything written but the partial messages, which only repeat
	// what the whole ones say, kept for a failure's account.
	said strings.Builder
}

// read takes one line.
func (s *stream) read(line string) {
	s.lines++
	text := strings.TrimSpace(line)
	if text == "" {
		return
	}
	var l streamLine
	err := json.Unmarshal([]byte(text), &l)
	if l.Type != "stream_event" {
		s.said.WriteString(line + "\n")
	}
	if s.err != nil {
		return
	}
	if err != nil {
		s.err = fmt.Errorf("stream line %d did not parse: %w", s.lines, err)
		s.begun = true
		return
	}
	if l.Type != "system" || l.Subtype == "init" {
		s.begun = true
	}
	switch l.Type {
	case "result":
		s.result = &envelope{Result: l.Result, IsError: l.IsError, Subtype: l.Subtype}
	case "assistant":
		if l.Message == nil || l.Message.Usage == nil || l.Message.ID == "" || l.Message.Model == syntheticModel {
			return
		}
		c := vendorcall.Call{Model: l.Message.Model, Tokens: tokensOf(l.Message.Usage)}
		if i, seen := s.byID[l.Message.ID]; seen {
			s.calls[i] = larger(s.calls[i], c)
			return
		}
		if s.byID == nil {
			s.byID = map[string]int{}
		}
		s.byID[l.Message.ID] = len(s.calls)
		s.calls = append(s.calls, c)
	case "stream_event":
		s.readEvent(l)
	}
}

// vendorEvent is the slice of one vendor stream event this package reads.
type vendorEvent struct {
	Type    string `json:"type"`
	Message struct {
		ID string `json:"id"`
	} `json:"message"`
	Usage *streamUsage `json:"usage"`
}

// readEvent takes one of the vendor's own stream events: a `message_start`
// names the response its loop answers with, and the `message_delta` that ends
// it states what it wrote.
func (s *stream) readEvent(l streamLine) {
	if l.Event == nil {
		return
	}
	var event vendorEvent
	if err := json.Unmarshal(l.Event, &event); err != nil {
		s.err = fmt.Errorf("stream line %d's event did not parse: %w", s.lines, err)
		return
	}
	switch event.Type {
	case "message_start":
		if s.answering == nil {
			s.answering = map[string]string{}
		}
		s.answering[l.Parent] = event.Message.ID
	case "message_delta":
		id := s.answering[l.Parent]
		i, counted := s.byID[id]
		if !counted || event.Usage == nil {
			return
		}
		// ITS INPUT IS NOT READ: it carries no tier split, so an hour's write
		// would be counted again at the five-minute tier.
		s.calls[i].Tokens.Output = max(s.calls[i].Tokens.Output, event.Usage.OutputTokens)
		if s.ended == nil {
			s.ended = map[string]bool{}
		}
		s.ended[id] = true
	}
}

// unended answers how many calls never stated their final output, which are
// counted at the output their response opened with.
func (s *stream) unended() int { return len(s.calls) - len(s.ended) }

// untold answers the calls the spend sink has not been handed, and counts
// them as handed: each call is answered once, however often it is asked.
func (s *stream) untold() []vendorcall.Call {
	calls := s.calls[s.told:]
	s.told = len(s.calls)
	return calls
}

// tokensOf answers a usage's tokens by kind: a write with no tier split is
// the five-minute tier's, as the shim reads it.
func tokensOf(u *streamUsage) vendorcall.Tokens {
	var oneHour uint64
	if u.Split != nil {
		oneHour = u.Split.OneHour
	}
	fiveMin := uint64(0)
	if u.CacheCreation > oneHour {
		fiveMin = u.CacheCreation - oneHour
	}
	return vendorcall.Tokens{UncachedInput: u.InputTokens, CacheRead: u.CacheRead, CacheWrite5M: fiveMin, CacheWrite1H: oneHour, Output: u.OutputTokens}
}

// larger is a call's restatement: each figure the larger of the two.
func larger(a, b vendorcall.Call) vendorcall.Call {
	return vendorcall.Call{Model: a.Model, Tokens: vendorcall.Tokens{
		UncachedInput: max(a.Tokens.UncachedInput, b.Tokens.UncachedInput),
		CacheRead:     max(a.Tokens.CacheRead, b.Tokens.CacheRead),
		CacheWrite5M:  max(a.Tokens.CacheWrite5M, b.Tokens.CacheWrite5M),
		CacheWrite1H:  max(a.Tokens.CacheWrite1H, b.Tokens.CacheWrite1H),
		Output:        max(a.Tokens.Output, b.Tokens.Output),
	}}
}
