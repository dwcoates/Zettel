package headless

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/vendorcall"
)

// spendSink records every run's spend it is told.
type spendSink struct {
	configDirs []string
	entries    [][]vendorcall.Call
}

func (s *spendSink) sink(configDir string, entries []vendorcall.Call) {
	s.configDirs = append(s.configDirs, configDir)
	s.entries = append(s.entries, entries)
}

// assistantLine is one stream line of message ID on MODEL with USAGE.
func assistantLine(id, model, usage string) string {
	return `{"type":"assistant","message":{"id":"` + id + `","model":"` + model + `","usage":` + usage + `}}` + "\n"
}

// eventLine is one stream line carrying the vendor's own stream event EVENT, of
// the loop PARENT's call started, or the run's own when PARENT is empty.
func eventLine(parent, event string) string {
	of := "null"
	if parent != "" {
		of = `"` + parent + `"`
	}
	return `{"type":"stream_event","parent_tool_use_id":` + of + `,"event":` + event + `}` + "\n"
}

const coldUsage = `{"input_tokens":3,"output_tokens":5,"cache_read_input_tokens":0,"cache_creation_input_tokens":2000,"cache_creation":{"ephemeral_1h_input_tokens":0,"ephemeral_5m_input_tokens":2000}}`

func scriptedSpend(t *testing.T, out string, runErr error) (*Client, *spendSink) {
	t.Helper()
	sink := &spendSink{}
	c, _ := scripted(t, permissiveGuard(t), "fake-claude", out, runErr)
	c.spend = sink.sink
	return c, sink
}

func TestARunsCallsAreCountedOncePerMessage(t *testing.T) {
	// Arrange: one call restated as it streamed, its output grown.
	out := assistantLine("m1", "claude-haiku-5-5", coldUsage) +
		assistantLine("m1", "claude-haiku-5-5", `{"input_tokens":3,"output_tokens":9,"cache_read_input_tokens":0,"cache_creation_input_tokens":2000}`) +
		okStream
	c, sink := scriptedSpend(t, out, nil)
	// Act
	if _, err := c.Run(context.Background(), Request{Kind: KindInference, Site: "classifier", ConfigDir: "/roots/multi", Prompt: "q", Timeout: time.Minute}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Assert
	if len(sink.entries) != 1 || len(sink.entries[0]) != 1 || sink.configDirs[0] != "/roots/multi" {
		t.Fatalf("spend told = %v for %v, want one run's one entry billed to its root", sink.entries, sink.configDirs)
	}
	e := sink.entries[0][0]
	want := vendorcall.Call{Model: "claude-haiku-5-5", Tokens: vendorcall.Tokens{UncachedInput: 3, CacheWrite5M: 2000, Output: 9}}
	if e != want {
		t.Fatalf("call = %+v, want %+v: one call, its output grown to 9", e, want)
	}
}

func TestARunsEachMessageIsItsOwnCall(t *testing.T) {
	// Arrange
	out := assistantLine("m1", "claude-sonnet-5-5", coldUsage) + assistantLine("m2", "claude-sonnet-5-5", coldUsage) + okStream
	c, sink := scriptedSpend(t, out, nil)
	// Act
	if _, err := c.Run(context.Background(), Request{Kind: KindToolCalls, Site: "news_digest_ipo", Tools: []string{"WebSearch"}, Prompt: "q", Timeout: time.Minute}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Assert
	if len(sink.entries[0]) != 2 {
		t.Fatalf("calls = %v, want one per message id", sink.entries[0])
	}
}

func TestACallsOutputIsTheOneItsEndStates(t *testing.T) {
	const (
		startM1 = `{"type":"message_start","message":{"id":"m1"}}`
		startM2 = `{"type":"message_start","message":{"id":"m2"}}`
		// The end restates the input with no tier split.
		end = `{"type":"message_delta","usage":{"input_tokens":3,"output_tokens":4368,"cache_creation_input_tokens":2000}}`
	)
	hourUsage := `{"input_tokens":3,"output_tokens":5,"cache_creation_input_tokens":2000,"cache_creation":{"ephemeral_1h_input_tokens":2000}}`
	call := func(output uint64) vendorcall.Call {
		return vendorcall.Call{Model: "claude-haiku-5-5", Tokens: vendorcall.Tokens{UncachedInput: 3, CacheWrite1H: 2000, Output: output}}
	}
	m1, m2 := assistantLine("m1", "claude-haiku-5-5", hourUsage), assistantLine("m2", "claude-haiku-5-5", hourUsage)
	tests := []struct {
		name string
		out  string
		want []vendorcall.Call
	}{
		{name: "the end of its response", out: eventLine("", startM1) + m1 + eventLine("", end), want: []vendorcall.Call{call(4368)}},
		{name: "a message restated after the end", out: eventLine("", startM1) + m1 + eventLine("", end) + m1, want: []vendorcall.Call{call(4368)}},
		{name: "each response's own end", out: eventLine("", startM1) + m1 + eventLine("", end) + eventLine("", startM2) + m2, want: []vendorcall.Call{call(4368), call(5)}},
		{name: "another loop's end is not its own", out: eventLine("", startM1) + m1 + eventLine("t1", startM2) + eventLine("t1", end), want: []vendorcall.Call{call(5)}},
		{name: "an end no start named", out: m1 + eventLine("", end), want: []vendorcall.Call{call(5)}},
		{name: "an end with no usage", out: eventLine("", startM1) + m1 + eventLine("", `{"type":"message_delta"}`), want: []vendorcall.Call{call(5)}},
		{name: "a line with no event", out: m1 + `{"type":"stream_event"}` + "\n", want: []vendorcall.Call{call(5)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, sink := scriptedSpend(t, tt.out+okStream, nil)
			// Act
			if _, err := c.Run(context.Background(), Request{Kind: KindInference, Site: "classifier", Prompt: "q", Timeout: time.Minute}); err != nil {
				t.Fatalf("Run: %v", err)
			}
			// Assert
			if len(sink.entries) != 1 || !slices.Equal(sink.entries[0], tt.want) {
				t.Fatalf("calls = %+v, want %+v", sink.entries, tt.want)
			}
		})
	}
}

func TestAStreamLinesEventIsReadOnAStreamEventAlone(t *testing.T) {
	tests := []struct {
		name       string
		line       string
		wantBroken bool
	}{
		{name: "a system line's event is a string", line: `{"type":"system","subtype":"ui_invalidate","event":"ui.render"}`},
		{name: "a stream event's is not one", line: `{"type":"stream_event","event":"ui.render"}`, wantBroken: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var s stream

			// Act
			s.read(tt.line)

			// Assert
			if broken := s.err != nil; broken != tt.wantBroken {
				t.Fatalf("err = %v, want broken: %v", s.err, tt.wantBroken)
			}
		})
	}
}

func TestAFailedRunsAccountLeavesOutThePartialMessages(t *testing.T) {
	// Arrange
	delta := eventLine("", `{"type":"content_block_delta"}`)
	out := delta + "Invalid API key\n" + delta
	c, _ := scriptedSpend(t, out, errors.New("exit status 1"))
	// Act
	_, err := c.Run(context.Background(), Request{Kind: KindInference, Site: "classifier", Prompt: "q", Timeout: time.Minute})
	// Assert
	if err == nil || !strings.HasSuffix(err.Error(), "the cli said: Invalid API key") {
		t.Fatalf("Run = %v, want the failure with only what the cli said for itself", err)
	}
}

func TestAFailedRunsCallsAreCountedToo(t *testing.T) {
	// Arrange
	out := assistantLine("m1", "claude-haiku-5-5", coldUsage) + `{"type":"result","subtype":"error_during_execution","is_error":true,"result":"overloaded"}`
	c, sink := scriptedSpend(t, out, errors.New("exit status 1"))
	// Act
	_, err := c.Run(context.Background(), Request{Kind: KindInference, Site: "classifier", Prompt: "q", Timeout: time.Minute})
	// Assert
	if err == nil || len(sink.entries) != 1 {
		t.Fatalf("Run = %v and spend told %d times; want the failure and its call counted", err, len(sink.entries))
	}
}

func TestARunStatingNoCallTellsNoSpend(t *testing.T) {
	tests := []struct {
		name string
		out  string
	}{
		{name: "a result alone", out: okStream},
		{name: "the CLI's own message", out: assistantLine("m1", syntheticModel, coldUsage) + okStream},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, sink := scriptedSpend(t, tt.out, nil)
			// Act
			if _, err := c.Run(context.Background(), Request{Kind: KindInference, Site: "classifier", Prompt: "q", Timeout: time.Minute}); err != nil {
				t.Fatalf("Run: %v", err)
			}
			// Assert
			if len(sink.entries) != 0 {
				t.Fatalf("spend told %v, want none", sink.entries)
			}
		})
	}
}

func TestEffectiveConfigDir(t *testing.T) {
	tests := []struct {
		name, named, env, home, want string
	}{
		{name: "the run's own root", named: "/roots/multi", env: "/env/root", want: "/roots/multi"},
		{name: "the environment's root", env: "/env/root", want: "/env/root"},
		{name: "the CLI's default under the home", home: "/home/u", want: filepath.Join("/home/u", ".claude")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			t.Setenv("CLAUDE_CONFIG_DIR", tt.env)
			if tt.home != "" {
				t.Setenv("HOME", tt.home)
			}
			// Act
			got := effectiveConfigDir(tt.named)
			// Assert
			if got != tt.want {
				t.Fatalf("effectiveConfigDir(%q) = %q, want %q", tt.named, got, tt.want)
			}
		})
	}
}

func TestNewPanicsWithNoSpendSink(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("New with no spend sink did not panic")
		}
	}()
	New(permissiveGuard(t), "fake-claude", nil, dlog.NewTestLogger())
}
