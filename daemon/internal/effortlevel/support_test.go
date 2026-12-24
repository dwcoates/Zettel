package effortlevel

import (
	"slices"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
)

const (
	low         = conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_LOW
	high        = conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH
	unspecified = conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED
)

// accepts is a catalog row named NAME, resolving to RESOLVED when stated, that
// accepts LEVELS.
func accepts(name, resolved string, levels ...conversationv1.AgentEffortLevel) *conversationv1.ModelOption {
	option := &conversationv1.ModelOption{Model: &conversationv1.AgentModel{Name: name}, Capabilities: &conversationv1.ModelCapabilities{
		EffortSupport: &conversationv1.ModelCapabilities_EffortSupported{EffortSupported: &conversationv1.ModelEffortSupported{Levels: levels}},
	}}
	if resolved != "" {
		option.Capabilities.ResolvedModel = &conversationv1.AgentModel{Name: resolved}
	}
	return option
}

func TestSupportOf(t *testing.T) {
	takesNone := &conversationv1.ModelOption{Model: &conversationv1.AgentModel{Name: "haiku"}, Capabilities: &conversationv1.ModelCapabilities{
		EffortSupport: &conversationv1.ModelCapabilities_EffortUnsupported{EffortUnsupported: &conversationv1.ModelEffortUnsupported{}},
	}}
	tests := []struct {
		name    string
		catalog []*conversationv1.ModelOption
		model   string
		want    Support
	}{
		{name: "the row named exactly so", catalog: []*conversationv1.ModelOption{accepts("opus", "", low, high)}, model: "opus", want: Accepting(low, high)},
		{name: "the row whose resolution it is", catalog: []*conversationv1.ModelOption{accepts("opus", "claude-opus-5", high)}, model: "claude-opus-5", want: Accepting(high)},
		{name: "a row named exactly so before one that resolves to it", catalog: []*conversationv1.ModelOption{accepts("alias", "opus", low), accepts("opus", "", high)}, model: "opus", want: Accepting(high)},
		{name: "a level the vendor's spelling could not name is not accepted", catalog: []*conversationv1.ModelOption{accepts("opus", "", low, unspecified)}, model: "opus", want: Accepting(low)},
		{name: "a model stated to take no level", catalog: []*conversationv1.ModelOption{takesNone}, model: "haiku", want: Accepting()},
		{name: "a row stating nothing of its effort is not known", catalog: []*conversationv1.ModelOption{{Model: &conversationv1.AgentModel{Name: "opus"}}}, model: "opus"},
		{name: "a model the catalog lacks is not known", catalog: []*conversationv1.ModelOption{accepts("opus", "", low)}, model: "sonnet"},
		{name: "an empty catalog knows nothing", model: "opus"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the table. Act.
			got := SupportOf(tt.catalog, tt.model)

			// Assert.
			if got.Known() != tt.want.Known() || !slices.Equal(got.Accepted(), tt.want.Accepted()) {
				t.Errorf("SupportOf = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestSupportAccepts(t *testing.T) {
	tests := []struct {
		name    string
		support Support
		level   conversationv1.AgentEffortLevel
		want    bool
	}{
		{name: "an accepted level", support: Accepting(low, high), level: high, want: true},
		{name: "a level left out", support: Accepting(low), level: high},
		{name: "a model that takes none", support: Accepting(), level: high},
		{name: "a support that is not known", level: high},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the table. Act.
			got := tt.support.Accepts(tt.level)

			// Assert.
			if got != tt.want {
				t.Errorf("Accepts(%v) = %v, want %v", tt.level, got, tt.want)
			}
		})
	}
}
