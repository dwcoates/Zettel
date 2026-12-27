package promptapi

import (
	"testing"

	"zettel/daemon/internal/sessioncommand"
	conversationv1 "zettel/proto/conversation/v1"
)

func TestRecognizeReportsTheFourPanels(t *testing.T) {
	for _, literal := range []string{"/status", "/todos", "/mcp", "/context"} {
		t.Run(literal, func(t *testing.T) {
			// Arrange / Act
			got := Recognize(literal)
			// Assert
			if got.Kind != RecognizedPanel {
				t.Fatalf("%s = %s, want a panel", literal, RecognitionName(got.Kind))
			}
		})
	}
}

func TestRecognizeRefusesAgentsAndHelp(t *testing.T) {
	for _, literal := range []string{"/agents", "/help"} {
		t.Run(literal, func(t *testing.T) {
			// Arrange / Act
			got := Recognize(literal)
			// Assert
			if got.Kind != RecognizedRefused {
				t.Fatalf("%s = %s, want a refusal", literal, RecognitionName(got.Kind))
			}
		})
	}
}

// TestRecognizeFallsAnUnnamedCommandThroughToTheVendor covers the closed set's
// edge: `command_refused` is for a command the daemon RECOGNIZES and neither
// answers nor forwards, and endpoint_submit_prompt.proto says an unrecognized
// command falls through to the vendor like any other text. Refusing here would
// suppress every vendor and user-authored slash command the enum lacks.
func TestRecognizeFallsAnUnnamedCommandThroughToTheVendor(t *testing.T) {
	// Arrange / Act
	got := Recognize("/deploy-everything")
	// Assert
	if got.Kind != RecognizedNone {
		t.Fatalf("recognition = %s, want it forwarded as an ordinary prompt", RecognitionName(got.Kind))
	}
}

// TestRecognizeForwardsTheCommandsTheEnumNamesOnlyForTheSidecar pins that
// /effort, /plugin and /low-priority -- named by SessionCommand so the sidecar
// classifies their transcript envelopes, and forwarded to the vendor as
// ordinary text before the enum named them -- are STILL forwarded, bare or
// with an argument, never refused.
func TestRecognizeForwardsTheCommandsTheEnumNamesOnlyForTheSidecar(t *testing.T) {
	tests := []struct {
		name string
		text string
	}{
		{name: "/effort bare", text: "/effort"},
		{name: "/effort with an argument", text: "/effort high"},
		{name: "/plugin bare", text: "/plugin"},
		{name: "/plugin with an argument", text: "/plugin install foo"},
		{name: "/low-priority bare", text: "/low-priority"},
		{name: "/low-priority with trailing text", text: "/low-priority please"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange / Act
			got := Recognize(tc.text)
			// Assert
			if got.Kind != RecognizedNone {
				t.Fatalf("recognize(%q) = %s, want it forwarded as an ordinary prompt", tc.text, RecognitionName(got.Kind))
			}
		})
	}
}

// TestForwardedCommandsAreNamedByTheEnum pins that every forwarded command is
// one the SessionCommand table recognizes: an entry the enum does not name
// would be dead, since an unnamed command is forwarded anyway.
func TestForwardedCommandsAreNamedByTheEnum(t *testing.T) {
	for command := range ForwardedCommands {
		t.Run(command.String(), func(t *testing.T) {
			// Arrange
			found := false
			// Act
			for _, spec := range sessioncommand.Specs() {
				if spec.Command == command {
					found = true
				}
			}
			// Assert
			if !found {
				t.Fatalf("%s is forwarded but the SessionCommand table does not name it", command)
			}
		})
	}
}

func TestRecognizeRefusesBareModel(t *testing.T) {
	// Arrange / Act
	got := Recognize("/model")
	// Assert: the vendor's own picker is unreachable through us.
	if got.Kind != RecognizedRefused {
		t.Fatalf("recognition = %s, want a refusal", RecognitionName(got.Kind))
	}
}

func TestRecognizeMakesAnActOfModelWithAnArgument(t *testing.T) {
	// Arrange / Act
	got := Recognize("/model opus")
	// Assert
	if got.Kind != RecognizedAct {
		t.Fatalf("recognition = %s, want a session act", RecognitionName(got.Kind))
	}
	if got.Arg != "opus" {
		t.Fatalf("arg = %q, want the model id", got.Arg)
	}
}

func TestRecognizeMakesActsOfTheContextCuts(t *testing.T) {
	tests := []struct {
		text string
		kind string
	}{
		{"/clear", ActClear},
		{"/compact", ActCompact},
		{"/clear foo", ActClear},
		{"/reset", ActClear},
		{"/new", ActClear},
		{"/reset foo", ActClear},
	}
	for _, tc := range tests {
		t.Run(tc.text, func(t *testing.T) {
			// Arrange / Act
			got := Recognize(tc.text)
			// Assert
			if got.Kind != RecognizedAct {
				t.Fatalf("recognition = %s, want a session act", RecognitionName(got.Kind))
			}
			if ActCommands[got.Spec.Command] != tc.kind {
				t.Fatalf("act kind = %q, want %q", ActCommands[got.Spec.Command], tc.kind)
			}
		})
	}
}

func TestRecognizeLeavesOrdinaryProseAlone(t *testing.T) {
	// Arrange / Act
	got := Recognize("please fix the failing test")
	// Assert
	if got.Kind != RecognizedNone {
		t.Fatalf("recognition = %s, want an ordinary prompt", RecognitionName(got.Kind))
	}
}

func TestRecognizeKeepsAProseTailOnAnArgumentLessCommand(t *testing.T) {
	// Arrange / Act: FALSE IS THE SAFE SIDE — "/status of the build" is a
	// prompt the user meant, and a suppressed prompt is never recovered.
	got := Recognize("/status of the build")
	// Assert
	if got.Kind != RecognizedNone {
		t.Fatalf("recognition = %s, want an ordinary prompt", RecognitionName(got.Kind))
	}
}

func TestRecognizeAcceptsAnArgumentOnACommandThatTakesOne(t *testing.T) {
	// Arrange / Act
	got := Recognize("/compact focus on the tests")
	// Assert
	if got.Kind != RecognizedAct {
		t.Fatalf("recognition = %s, want a session act", RecognitionName(got.Kind))
	}
	if got.Arg != "focus on the tests" {
		t.Fatalf("arg = %q, want the command's argument", got.Arg)
	}
}

// TestRecognizeReadsAnArgumentAfterANewline pins the vendor's split: the CLI
// ends a command's name at the first whitespace of any kind, so a /compact
// whose instructions start on the next line is still a compaction.
func TestRecognizeReadsAnArgumentAfterANewline(t *testing.T) {
	// Arrange / Act
	got := Recognize("/compact\nfocus on the tests")
	// Assert
	if got.Kind != RecognizedAct || got.Arg != "focus on the tests" {
		t.Fatalf("recognition = %s arg = %q, want a session act carrying its argument", RecognitionName(got.Kind), got.Arg)
	}
}

func TestRecognizeIgnoresSurroundingWhitespace(t *testing.T) {
	// Arrange / Act
	got := Recognize("  /status  ")
	// Assert
	if got.Kind != RecognizedPanel {
		t.Fatalf("recognition = %s, want a panel", RecognitionName(got.Kind))
	}
}

func TestPanelCommandsAreExactlyTheFeedsPanelArms(t *testing.T) {
	// Arrange: the feed can draw four panels, so the daemon claims exactly
	// those four.
	want := map[conversationv1.SessionCommand]bool{
		conversationv1.SessionCommand_SESSION_COMMAND_STATUS:  true,
		conversationv1.SessionCommand_SESSION_COMMAND_TODOS:   true,
		conversationv1.SessionCommand_SESSION_COMMAND_MCP:     true,
		conversationv1.SessionCommand_SESSION_COMMAND_CONTEXT: true,
	}
	// Act / Assert
	if len(PanelCommands) != len(want) {
		t.Fatalf("panel commands = %v, want exactly the feed's four arms", PanelCommands)
	}
	for command := range want {
		if !PanelCommands[command] {
			t.Fatalf("%s must be a panel command", command)
		}
	}
}

func TestRecognizeLeavesANearMissOfAClearAliasAPrompt(t *testing.T) {
	for _, text := range []string{"/newer", "/resetting", "please /new"} {
		t.Run(text, func(t *testing.T) {
			// Arrange / Act
			got := Recognize(text)
			// Assert
			if got.Kind != RecognizedNone {
				t.Fatalf("recognition = %s, want an ordinary prompt", RecognitionName(got.Kind))
			}
		})
	}
}

func TestRecognizeTextAnswersRecognizesKind(t *testing.T) {
	tests := []struct {
		name string
		text string
	}{
		{name: "a context cut", text: "/compact keep the plan"},
		{name: "a panel", text: "/status"},
		{name: "a refused command", text: "/help"},
		{name: "ordinary prose", text: "please fix the failing test"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange / Act
			got := RecognizeText(tt.text)
			// Assert
			if want := Recognize(tt.text).Kind; got != want {
				t.Fatalf("RecognizeText(%q) = %s, want %s", tt.text, RecognitionName(got), RecognitionName(want))
			}
		})
	}
}
