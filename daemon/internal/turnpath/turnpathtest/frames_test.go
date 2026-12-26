package turnpathtest

import (
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
)

// TestEachFrameSaysWhatItWasAskedTo proves every builder's arm carries its
// arguments, whose loss would leave a test asserting on an empty frame.
func TestEachFrameSaysWhatItWasAskedTo(t *testing.T) {
	bash := func(f *conversationv1.AgentFrame) *conversationv1.AgentActivity { return f.GetUpdate().GetActivity() }
	tests := []struct {
		name string
		got  []string
		want []string
	}{
		{name: "a title", got: []string{VendorTitle("a title").GetTitle().GetText()}, want: []string{"a title"}},
		{
			name: "a permission",
			got: []string{
				PermissionAsked("p-1", "read").GetUpdate().GetPermission().GetId().GetValue(),
				PermissionAsked("p-1", "read").GetUpdate().GetPermission().GetStart().GetPrompt().GetTitle(),
			},
			want: []string{"p-1", "read"},
		},
		{
			name: "a question",
			got: []string{
				QuestionAsked("q-1", "Which?").GetUpdate().GetQuestion().GetId().GetValue(),
				QuestionAsked("q-1", "Which?").GetUpdate().GetQuestion().GetStart().GetBatch().GetQuestions()[0].GetQuestion().GetText(),
			},
			want: []string{"q-1", "Which?"},
		},
		{
			name: "a shell call",
			got: []string{
				bash(BashStarted("bash-1", "ls")).GetActivityId().GetValue(),
				bash(BashStarted("bash-1", "ls")).GetBash().GetStart().GetCommand().GetLine(),
			},
			want: []string{"bash-1", "ls"},
		},
		{
			name: "a detached shell",
			got: []string{
				BashDetached("shell-1", "bash-1").GetDetachedWork().GetWork().GetValue(),
				BashDetached("shell-1", "bash-1").GetDetachedWork().GetDetached().GetDetachedFromId().GetValue(),
			},
			want: []string{"shell-1", "bash-1"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for i, want := range tt.want {
				if tt.got[i] != want {
					t.Errorf("part %d is %q, want %q", i, tt.got[i], want)
				}
			}
		})
	}
}

func TestAContextUsageIsAShareOfAMillion(t *testing.T) {
	// Act
	usage := ContextUsage(420_000).GetContextUsage()

	// Assert
	if usage.GetTotalTokens() != 420_000 || usage.GetMaxTokens() != 1_000_000 || usage.GetPercentage() != 42 {
		t.Fatalf("the usage is %v, want 420000 of 1000000, 42 percent", usage)
	}
}
