package mergeapi

// The deploy config refusals' arms (zettel.v1.FinishWorkspaceError). An
// async request's are its CreateWorkspaceError arms, renamed by its handler.
const (
	// ArmNoDeployConfig refuses a deploy into a repository with no
	// `.zettel/lifecycle.yaml`. Its `path` field names the file.
	ArmNoDeployConfig = "no_deploy_config"
	// ArmDeployConfigInvalid refuses a deploy into a repository whose config
	// is unusable. Its `path` and `detail` fields name the file and why.
	ArmDeployConfigInvalid = "deploy_config_invalid"
)

// ArmUnknownDeploy refuses a rollout naming no running deploy
// (RollOutLandingError.unknown_deploy).
const ArmUnknownDeploy = "unknown_deploy"
