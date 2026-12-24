package workspace

import (
	"context"
	"fmt"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/effortlevel"
)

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

// checkCreateEffort refuses a create whose requested effort the model its
// session starts under is not known to accept, before anything is named or
// built. A create naming no effort runs at the login's own level and is never
// refused here.
//
// It answers the model the effort was checked against, empty when none was
// checked: the session must start under that very model (startModel).
func (v *verbs) checkCreateEffort(ctx context.Context, log dlog.Logger, spec CreateSpec, repoDir string) (string, error) {
	if spec.Effort == conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED {
		return "", nil
	}
	word := effortlevel.Word(spec.Effort)
	catalog, err := v.CreationCatalog(ctx, repoDir)
	if err != nil {
		return "", fmt.Errorf("create: check the effort %q: %w", word, err)
	}
	model, forkable, err := v.creationModel(ctx, spec, catalog.ConfigDir)
	if err != nil {
		log.Error(opCreate, "could not read the model the create's effort is checked against", dlog.Context{
			"effort": word, "config_dir": catalog.ConfigDir, "cause": err.Error(),
		})
		return "", fmt.Errorf("create: check the effort %q: %w", word, err)
	}
	if !forkable {
		// THE FORK ITSELF IS REFUSED, by its own arm, before anything is named
		// or built (forkableParentSession): there is no session to check.
		return "", nil
	}
	fields := modelField(map[string]any{"effort": spec.Effort, "config_dir": catalog.ConfigDir}, model)
	support := effortlevel.SupportOf(catalog.Options, model)
	if !support.Known() {
		return "", refuseWith(log, "CreateWorkspace", ArmCreateEffortUnknown, uncheckedEffort(spec.Effort, catalog.ConfigDir, model), false, fields)
	}
	if !support.Accepts(spec.Effort) {
		fields["accepted"] = support.Accepted()
		return "", refuseWith(log, "CreateWorkspace", ArmCreateEffortNotSupported,
			fmt.Sprintf("the model %q does not accept the effort %q, only %v", model, word, support.Accepted()),
			false, fields)
	}
	return model, nil
}

// startModel is the model the created workspace's session row records: the one
// SPEC names, else, for a fork of a workspace, the one its effort was CHECKED
// against. A fork with none recorded starts under whatever its transcript last
// ran on, which need not take the effort. A fresh session records no choice it
// was not given: it starts under the login's default, the model checked.
func (s CreateSpec) startModel(checked string) string {
	if s.Model == "" && s.ForkFrom != nil {
		return checked
	}
	return s.Model
}

// creationModel is the model a create's session starts under on the login at
// CONFIGDIR: the one SPEC names, else the forked workspace's, else the login's
// default. It is empty for a fork whose conversation's model is not recorded.
// FORKABLE is false for a fork of a workspace that holds no conversation.
func (v *verbs) creationModel(ctx context.Context, spec CreateSpec, configDir string) (model string, forkable bool, err error) {
	if spec.ForkFrom != nil {
		source, err := readRecordedSession(ctx, v.deps.DB, *spec.ForkFrom)
		if err != nil {
			return "", false, fmt.Errorf("read the session record of the forked workspace %q: %w", *spec.ForkFrom, err)
		}
		if !source.hasConversation() {
			return "", false, nil
		}
		model = source.session.Model
	}
	switch {
	case spec.Model != "":
		return spec.Model, true, nil
	case spec.forks():
		return model, true, nil
	default:
		model, err = loginDefaultModel(ctx, v.deps.DB, v.deps.Accounts, configDir)
		return model, true, err
	}
}
