package workspaceapi

import (
	"fmt"
)

// ProjectKind is which tree a new project is made in, and so which account
// its sessions run under (zettel.v1.CreateProjectRequest.kind).
type ProjectKind int

const (
	// ProjectPersonal is a personal project, made under ~/workspace.
	ProjectPersonal ProjectKind = iota + 1
	// ProjectWork is a work project, made under $MULTI_REPO_ROOT.
	ProjectWork
)

// String is the kind as the log records name it.
func (k ProjectKind) String() string {
	switch k {
	case ProjectPersonal:
		return "personal"
	case ProjectWork:
		return "work"
	}
	return fmt.Sprintf("ProjectKind(%d)", int(k))
}
