package workspaceapi

// The arms SetEffort is refused with (zettel.v1.SetEffortError).
const (
	// ArmEffortNotSupported is a level the model is KNOWN not to accept, and
	// the shim's own SetSessionEffortFailure.not_supported: the SAME spelling
	// on both sides, so the shim's arm relays by name.
	ArmEffortNotSupported = "not_supported"
	// ArmEffortCapabilitiesUnknown is a level nothing known can check: no
	// session on the login has stated what the model accepts. It carries
	// `model` when one is recorded.
	ArmEffortCapabilitiesUnknown = "capabilities_unknown"
	// ArmEffortColdGate is a workspace parked at its cold gate, which is
	// answered before any setting of its session changes.
	ArmEffortColdGate = "cold_gate"
)
