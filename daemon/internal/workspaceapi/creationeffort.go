package workspaceapi

// The arms a create naming an effort is refused with
// (zettel.v1.CreateWorkspaceError).
const (
	// ArmCreateEffortNotSupported refuses a level the model the session would
	// start under does not accept. It carries `effort`, `model`, `config_dir`
	// and the `accepted` levels.
	ArmCreateEffortNotSupported = "effort_not_supported"
	// ArmCreateEffortUnknown refuses any level while what the model accepts is
	// not known. It carries `effort`, `config_dir` and, when known, `model`.
	ArmCreateEffortUnknown = "effort_capabilities_unknown"
)
