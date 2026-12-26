package workspaceapi

import (
	conversationv1 "zettel/proto/conversation/v1"
)

// The arms a create naming a model the creating login does not know is
// refused with (zettel.v1.CreateWorkspaceError).
const (
	// ArmModelNotInCatalog refuses a model that is not an option of the
	// creating login's catalog. It carries `model`, `config_dir` and the
	// catalog's `options`.
	ArmModelNotInCatalog = "model_not_in_catalog"
	// ArmModelCatalogUnknown refuses any model on a login no session has
	// served a catalog for. It carries `model` and `config_dir`.
	ArmModelCatalogUnknown = "model_catalog_unknown"
)

// CreationCatalog is what the daemon knows of the models a new workspace in a
// repository may be created under (zettel.v1.ListCreationModels).
type CreationCatalog struct {
	// ConfigDir is the account root (login) the new workspace spends as.
	ConfigDir string
	// Options is the catalog the last session on that login served, in the
	// vendor's order. Meaningful only when Known.
	Options []*conversationv1.ModelOption
	// Known is false when no session on the login has served a catalog yet.
	Known bool
}

// Names answers the options' model names, the strings a create may name.
func (c CreationCatalog) Names() []string {
	names := make([]string, 0, len(c.Options))
	for _, option := range c.Options {
		names = append(names, option.GetModel().GetName())
	}
	return names
}
