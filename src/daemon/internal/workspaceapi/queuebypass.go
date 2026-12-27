package workspaceapi

import (
	"errors"
	"fmt"

	frontendv1 "zettel/proto/frontend/v1"
)

const (
	// ArmNoBypassConversation refuses an existing-context option while no
	// bypass conversation is parked. Nothing was changed.
	ArmNoBypassConversation = "no_bypass_conversation"
	// ArmCompactionFailed is a switch whose start failed on the compaction or
	// summary it owed. The swap stands and the next start asks again. It
	// carries the shim's account as `detail`.
	ArmCompactionFailed = "compaction_failed"
)

// QueueBypassChange is what UpdateQueueBypassMode asks of the mode.
type QueueBypassChange int

const (
	// QueueBypassOn takes the mode.
	QueueBypassOn QueueBypassChange = iota + 1
	// QueueBypassOff releases it.
	QueueBypassOff
	// QueueBypassToggle takes it when the workspace does not hold it, and
	// releases it when it does.
	QueueBypassToggle
)

// QueueBypassContext is how the bypass session gets its context when the
// mode is taken (frontend.v1.TopbarQueueBypassContext).
type QueueBypassContext int

const (
	// QueueBypassContextDefault names none: the behavior from before the
	// menu, which resumes the parked bypass conversation when one is parked
	// and forks the queue conversation otherwise.
	QueueBypassContextDefault QueueBypassContext = iota
	// QueueBypassContextFullMain forks the queue conversation as it stands,
	// replacing any parked bypass conversation.
	QueueBypassContextFullMain
	// QueueBypassContextCompactedMain forks the queue conversation and
	// compacts the fork at its first start, replacing any parked bypass
	// conversation.
	QueueBypassContextCompactedMain
	// QueueBypassContextExisting resumes the parked bypass conversation as
	// it was left.
	QueueBypassContextExisting
	// QueueBypassContextExistingPlusCompactedMain resumes the parked bypass
	// conversation carrying a summary of the queue conversation, which opens
	// the workspace's next prompt.
	QueueBypassContextExistingPlusCompactedMain
)

// String names the context in records.
func (c QueueBypassContext) String() string {
	switch c {
	case QueueBypassContextDefault:
		return "default"
	case QueueBypassContextFullMain:
		return "full_main"
	case QueueBypassContextCompactedMain:
		return "compacted_main"
	case QueueBypassContextExisting:
		return "existing"
	case QueueBypassContextExistingPlusCompactedMain:
		return "existing_plus_compacted_main"
	}
	return fmt.Sprintf("QueueBypassContext(%d)", int(c))
}

// Proto is the context as the wire's echo token
// (frontend.v1.TopbarQueueBypassContext): the ONE place its four arms are
// built, so the topbar's menu, the CLI and the server speak one vocabulary.
// The default names no arm, so asking for its token is a bug in the caller.
func (c QueueBypassContext) Proto() *frontendv1.TopbarQueueBypassContext {
	switch c {
	case QueueBypassContextFullMain:
		return &frontendv1.TopbarQueueBypassContext{Context: &frontendv1.TopbarQueueBypassContext_FullMain{FullMain: &frontendv1.TopbarQueueBypassContextFullMain{}}}
	case QueueBypassContextCompactedMain:
		return &frontendv1.TopbarQueueBypassContext{Context: &frontendv1.TopbarQueueBypassContext_CompactedMain{CompactedMain: &frontendv1.TopbarQueueBypassContextCompactedMain{}}}
	case QueueBypassContextExisting:
		return &frontendv1.TopbarQueueBypassContext{Context: &frontendv1.TopbarQueueBypassContext_Existing{Existing: &frontendv1.TopbarQueueBypassContextExisting{}}}
	case QueueBypassContextExistingPlusCompactedMain:
		return &frontendv1.TopbarQueueBypassContext{Context: &frontendv1.TopbarQueueBypassContext_ExistingPlusCompactedMain{ExistingPlusCompactedMain: &frontendv1.TopbarQueueBypassContextExistingPlusCompactedMain{}}}
	}
	panic(fmt.Sprintf("workspace: the queue-bypass context %s has no echo token", c))
}

// QueueBypassContextFrom reads an echo token back into the context it names:
// unset is the default, and a token with no arm, or one this build does not
// define, is refused.
func QueueBypassContextFrom(token *frontendv1.TopbarQueueBypassContext) (QueueBypassContext, error) {
	if token == nil {
		return QueueBypassContextDefault, nil
	}
	switch token.GetContext().(type) {
	case *frontendv1.TopbarQueueBypassContext_FullMain:
		return QueueBypassContextFullMain, nil
	case *frontendv1.TopbarQueueBypassContext_CompactedMain:
		return QueueBypassContextCompactedMain, nil
	case *frontendv1.TopbarQueueBypassContext_Existing:
		return QueueBypassContextExisting, nil
	case *frontendv1.TopbarQueueBypassContext_ExistingPlusCompactedMain:
		return QueueBypassContextExistingPlusCompactedMain, nil
	case nil:
		return QueueBypassContextDefault, errors.New("a set queue-bypass context names one of its arms")
	}
	return QueueBypassContextDefault, fmt.Errorf("the queue-bypass context %T is not one this contract defines", token.GetContext())
}

// ResumesExisting reports whether the context resumes the parked bypass
// conversation, and so needs one parked.
func (c QueueBypassContext) ResumesExisting() bool {
	return c == QueueBypassContextExisting || c == QueueBypassContextExistingPlusCompactedMain
}
