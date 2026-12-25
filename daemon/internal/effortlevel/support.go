package effortlevel

import (
	"slices"

	conversationv1 "zettel/proto/conversation/v1"
)

// Support is what is known of the effort levels one model accepts. The zero
// value is NOT KNOWN, which is never the same answer as a model that takes no
// level: a level is refused as unsupported only by a Known support.
type Support struct {
	known    bool
	accepted []conversationv1.AgentEffortLevel
}

// Accepting is the support of a model that accepts exactly LEVELS, none for a
// model that takes no effort level.
func Accepting(levels ...conversationv1.AgentEffortLevel) Support {
	return Support{known: true, accepted: levels}
}

// SupportOf answers what CATALOG states MODEL accepts: not known when the
// catalog holds no such model or states nothing of its effort support.
func SupportOf(catalog []*conversationv1.ModelOption, model string) Support {
	return OptionSupport(Option(catalog, model))
}

// OptionSupport answers what one catalog row states its model accepts, not
// known for a nil row or one that states nothing.
func OptionSupport(option *conversationv1.ModelOption) Support {
	if option.GetCapabilities().GetEffortUnsupported() != nil {
		return Accepting()
	}
	supported := option.GetCapabilities().GetEffortSupported()
	if supported == nil {
		return Support{}
	}
	// A level the shim could not spell arrives UNSPECIFIED, and an option is
	// never UNSPECIFIED (topbar.proto): it is not offered.
	levels := make([]conversationv1.AgentEffortLevel, 0, len(supported.GetLevels()))
	for _, level := range supported.GetLevels() {
		if level != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED {
			levels = append(levels, level)
		}
	}
	return Accepting(levels...)
}

// Option is the CATALOG row MODEL is: the row named exactly so, else the row
// whose vendor resolution it is (the vendor reports a dated id where the
// catalog offers an alias). Nil when no row is.
func Option(catalog []*conversationv1.ModelOption, model string) *conversationv1.ModelOption {
	for _, option := range catalog {
		if option.GetModel().GetName() == model {
			return option
		}
	}
	for _, option := range catalog {
		if resolved := option.GetCapabilities().GetResolvedModel(); resolved != nil && resolved.GetName() == model {
			return option
		}
	}
	return nil
}

// Known reports whether what the model accepts has been stated at all.
func (s Support) Known() bool { return s.known }

// Accepted is the levels the model accepts, in the vendor's order: empty for a
// model that takes none, and while nothing is known.
func (s Support) Accepted() []conversationv1.AgentEffortLevel { return s.accepted }

// Accepts reports whether the model is known to accept LEVEL.
func (s Support) Accepts(level conversationv1.AgentEffortLevel) bool {
	return slices.Contains(s.accepted, level)
}
