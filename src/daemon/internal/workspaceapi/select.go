package workspaceapi

// Interaction is how the user interacted with a workspace, for the record:
// every kind has the same effect (RecordInteraction).
type Interaction string

const (
	InteractionFeedScrolled  Interaction = "feed_scrolled"
	InteractionComposerTyped Interaction = "composer_typed"
	InteractionFeedNavigated Interaction = "feed_navigated"
	// InteractionLeftWithDraft is the one kind that lowers the viewed marker:
	// the user switched away with text still in the workspace's composer.
	InteractionLeftWithDraft Interaction = "left_with_draft"
)
