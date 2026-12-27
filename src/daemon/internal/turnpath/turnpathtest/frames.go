package turnpathtest

import (
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/integration/fakeshim/shimfacts"
)

// The frames a turn-path test serves most. A rate-limit verdict, which blocks
// the session's prompts and serves them again, is ratelimittest's.

// ContextUsage is a context holding TOKENS of a million.
func ContextUsage(tokens int64) *conversationv1.SessionUpdate {
	return &conversationv1.SessionUpdate{Update: &conversationv1.SessionUpdate_ContextUsage{ContextUsage: &conversationv1.SessionContextUsage{
		TotalTokens: tokens, MaxTokens: 1_000_000, RawMaxTokens: 1_000_000, Percentage: tokens / 10_000, Model: shimfacts.DefaultModel,
	}}}
}

// VendorTitle is the vendor's own title for the conversation.
func VendorTitle(text string) *conversationv1.SessionUpdate {
	return &conversationv1.SessionUpdate{Update: &conversationv1.SessionUpdate_Title{Title: &conversationv1.SessionTitle{Text: text}}}
}

// ActivityFrame is one activity as an agent's frame.
func ActivityFrame(activity *conversationv1.AgentActivity) *conversationv1.AgentFrame {
	return &conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_Update{Update: &conversationv1.AgentUpdate{
		Update: &conversationv1.AgentUpdate_Activity{Activity: activity},
	}}}
}

// PermissionAsked is the ask ID for a permission titled TITLE, standing.
func PermissionAsked(id, title string) *conversationv1.AgentFrame {
	return &conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_Update{Update: &conversationv1.AgentUpdate{Update: &conversationv1.AgentUpdate_Permission{Permission: &conversationv1.AgentPermission{
		Id: &conversationv1.AgentPermissionId{Value: id},
		Result: &conversationv1.AgentPermission_Start{Start: &conversationv1.AgentPermissionStart{
			Prompt: &conversationv1.AgentPermissionPrompt{Title: title}, StartedAt: startedAtEpoch(),
		}},
	}}}}}
}

// QuestionAsked is the ask ID with the one question TEXT, answered yes or no,
// standing.
func QuestionAsked(id, text string) *conversationv1.AgentFrame {
	return &conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_Update{Update: &conversationv1.AgentUpdate{Update: &conversationv1.AgentUpdate_Question{Question: &conversationv1.AgentQuestion{
		Id: &conversationv1.AgentQuestionId{Value: id},
		Result: &conversationv1.AgentQuestion_Start{Start: &conversationv1.AgentQuestionStart{
			Batch: &conversationv1.AgentQuestionBatch{Questions: []*conversationv1.AgentQuestionAsked{{
				Question: &conversationv1.AgentQuestionText{Text: text}, Header: "Choice",
				Choices: &conversationv1.AgentQuestionAsked_SingleSelect{SingleSelect: &conversationv1.AgentQuestionSingleSelect{Options: []*conversationv1.AgentQuestionOption{
					{Label: &conversationv1.AgentQuestionOptionLabel{Label: "Yes"}}, {Label: &conversationv1.AgentQuestionOptionLabel{Label: "No"}},
				}}},
			}}},
			StartedAt: startedAtEpoch(),
		}},
	}}}}}
}

// BashStarted is the shell call ACTIVITY running LINE.
func BashStarted(activity, line string) *conversationv1.AgentFrame {
	return ActivityFrame(&conversationv1.AgentActivity{
		ActivityId: &conversationv1.AgentActivityId{Value: activity},
		Item: &conversationv1.AgentActivity_Bash{Bash: &conversationv1.AgentBash{Result: &conversationv1.AgentBash_Start{Start: &conversationv1.AgentBashStart{
			Command: &conversationv1.AgentBashCommand{Line: line}, StartedAt: startedAtEpoch(),
		}}}},
	})
}

// BashDetached announces that the main agent's shell call ACTIVITY goes on as
// the detached shell WORK, whose own frames ServeBash serves.
func BashDetached(work, activity string) *conversationv1.AgentFrame {
	return &conversationv1.AgentFrame{Result: &conversationv1.AgentFrame_DetachedWork{DetachedWork: &conversationv1.AgentDetachedWork{
		Work:  &conversationv1.DetachedWorkId{Value: work},
		Owner: &conversationv1.AgentId{Value: MainAgent},
		Kind:  &conversationv1.DetachedWorkKind{Kind: &conversationv1.DetachedWorkKind_Bash{Bash: &conversationv1.DetachedWorkKindBash{}}},
		Origin: &conversationv1.AgentDetachedWork_Detached{Detached: &conversationv1.DetachedWorkDetached{
			DetachedFromId: &conversationv1.AgentActivityId{Value: activity},
			Cause:          &conversationv1.DetachedWorkDetached_Requested{Requested: &conversationv1.DetachedCauseRequested{}},
		}},
	}}}
}

// startedAtEpoch is every activity's start: the instant the drivers' clocks
// start at.
func startedAtEpoch() *conversationv1.AgentActivityStartedAt {
	return &conversationv1.AgentActivityStartedAt{AtMs: Epoch.UnixMilli()}
}
