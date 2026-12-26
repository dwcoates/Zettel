package deployapi

const (
	// LayoutVersionFlagName asks a binary for the state layout it writes
	// (`zettel -layout-version`), and starts nothing.
	LayoutVersionFlagName = "layout-version"
	// MigrationKindFromFlagName asks a binary what its migration steps from a
	// running layout mean (`zettel -migration-kind-from N`): additive or
	// breaking. It starts nothing.
	MigrationKindFromFlagName = "migration-kind-from"
)
