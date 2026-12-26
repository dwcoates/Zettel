package workspace

import (
	"context"
	"fmt"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/dlog"
)

const opCreationCatalog = "daemon.workspace.creation_catalog"

// CreationCatalog answers the login a create in REPO_DIR spends as and the
// catalog that login last served.
//
// ONE LOGIN FOR THE LIST AND THE CHECK. The login is the path routing of the
// directory the repository's new worktrees are made in (WorktreeParent).
// Every new worktree is a direct child of it, and routing is directory
// containment, so it answers the login every new workspace's own directory
// routes to. The listing and checkCreateModel both read it here, so the
// picker never offers a model the create refuses.
func (v *verbs) CreationCatalog(ctx context.Context, repoDir string) (CreationCatalog, error) {
	log := v.deps.Log.Global().With(dlog.Context{"repo_dir": repoDir})
	parent, err := WorktreeParent(repoDir)
	if err != nil {
		log.Error(opCreationCatalog, "could not resolve where the repository's worktrees are made", dlog.Context{"cause": err.Error()})
		return CreationCatalog{}, fmt.Errorf("resolve the worktree parent of %q: %w", repoDir, err)
	}
	configDir := v.deps.Accounts.ConfigDirFor(parent)
	catalog, known, err := v.deps.DB.AccountModelCatalog(ctx, configDir)
	if err != nil {
		log.Error(opCreationCatalog, "could not read the login's model catalog", dlog.Context{
			"config_dir": configDir, "cause": err.Error(),
		})
		return CreationCatalog{}, fmt.Errorf("read the model catalog of login %q: %w", configDir, err)
	}
	log.Debug(opCreationCatalog, "resolved the creating login's model catalog", dlog.Context{
		"config_dir": configDir, "known": known, "options": len(catalog.GetOptions()),
	})
	return CreationCatalog{ConfigDir: configDir, Options: catalog.GetOptions(), Known: known}, nil
}

// checkCreateModel refuses a create whose requested model the creating login
// does not know, before anything is named or built. A create naming no model
// runs under the daemon's default and is never refused here.
func (v *verbs) checkCreateModel(ctx context.Context, log dlog.Logger, spec createRun, repoDir string) error {
	if spec.Model == "" {
		return nil
	}
	catalog, err := v.CreationCatalog(ctx, repoDir)
	if err != nil {
		return fmt.Errorf("create: check the model %q: %w", spec.Model, err)
	}
	if !catalog.Known {
		return refuseWith(log, "CreateWorkspace", ArmModelCatalogUnknown,
			fmt.Sprintf("the model %q cannot be checked: no session on login %q has served a model catalog", spec.Model, catalog.ConfigDir),
			false, map[string]any{"model": spec.Model, "config_dir": catalog.ConfigDir})
	}
	if contains(catalog.Names(), spec.Model) {
		return nil
	}
	options := make([]proto.Message, 0, len(catalog.Options))
	for _, option := range catalog.Options {
		options = append(options, option)
	}
	return refuseWith(log, "CreateWorkspace", ArmModelNotInCatalog,
		fmt.Sprintf("the model %q is not in the catalog of login %q %v", spec.Model, catalog.ConfigDir, catalog.Names()),
		false, map[string]any{"model": spec.Model, "config_dir": catalog.ConfigDir, "options": options})
}
