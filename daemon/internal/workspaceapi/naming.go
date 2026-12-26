package workspaceapi

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"zettel/daemon/internal/refusalarm"
	"zettel/daemon/internal/slugrule"
	"zettel/daemon/internal/state/workspacestate"
)

const (
	// SlugWordLimit is the "4 words max" the naming briefs state. Raised from
	// three (owner ruling, 2026-10-11): Haiku answered four-word names often
	// enough that a create failed both attempts ("zettel-emacs-bindings").
	SlugWordLimit = slugrule.WordLimit
)

// slugShaped is the naming rule's SHAPE (slugrule.Shaped), as the daemon
// enforces it on the model's answer. The word COUNT is checked apart from the
// shape, against SlugWordLimit, so a refusal can name the count an over-long
// answer had.
//
// THERE IS NO REPAIR PATH. An answer that does not match is refused and the
// call is made again; word truncation — the old `Slug` — is deleted, because
// a truncated name is a name nobody chose. A well-shaped answer that is only
// over the limits is settled for once the retry is spent, since it is a name
// the model chose.
var slugShaped = slugrule.Shaped

// ValidateSlugShape reports whether a naming answer has the slug's SHAPE —
// a usable branch and directory name — whatever its word count or length.
// An answer of this shape that breaks only the limits is still a name the
// naming call can settle for once its retry is spent (namecall.go).
func ValidateSlugShape(slug string) error {
	if slug == "" {
		return fmt.Errorf("the answer is empty")
	}
	if !slugShaped(slug) {
		return fmt.Errorf("the answer is not at most %d lowercase hyphen-separated alphanumeric words", SlugWordLimit)
	}
	return nil
}

// prefixShape is a supplied name's PREFIX component (a person's initials, a
// team): ASCII letters and digits, optionally joined by single `.`, `_` or
// `-`. Unlike a slug it may be uppercase, because a prefix is often initials.
var prefixShape = regexp.MustCompile(`^[A-Za-z0-9]+([._-][A-Za-z0-9]+)*$`)

// The rules a supplied name can break, spelled as the
// zettel.v1.CreateWorkspaceInvalidName.rule arms.
const (
	// NameRuleSlug is a supplied name whose last component is not a slug.
	NameRuleSlug = refusalarm.Nested("slug")
	// NameRulePrefix is a supplied name with a component before the last that
	// is not a prefix.
	NameRulePrefix = refusalarm.Nested("prefix")
	// NameRuleReserved is a supplied name ending in a standing workspace's
	// name (IsStandingName).
	NameRuleReserved = refusalarm.Nested("reserved")
)

// THE STANDING WORKSPACES' NAMES. A workspace the daemon makes for itself
// (a repository's merge queue lead, and the repository lead an earlier
// build made, until its retirement) is named plainly, as any workspace is:
// its name, its branch and its worktree directory are its reserved name
// (workspacestate.ReservedLeadNames; owner ruling, 2026-11-25). A workspace's branch is
// its name, so a branch a person or an agent cut by that name would refuse
// the standing workspace's create: a hand-made `deploy-intake` branch once
// held the merge queue (2026-11-17). So the naming rule refuses every other
// create, rename and async merge whose name ends in a standing name, which
// also keeps its worktree directory (the name's bare component) the standing
// workspace's alone.
var StandingNames = func() map[string]bool {
	names := map[string]bool{}
	for _, name := range workspacestate.ReservedLeadNames {
		names[name] = true
	}
	return names
}()

// IsStandingName answers whether NAME, a name or a branch, ends in a standing
// workspace's name: its last `/`-separated component is one.
func IsStandingName(name string) bool {
	return StandingNames[BareName(name)]
}

// NameBreach is where a supplied name broke the naming rule: the
// `/`-separated component, as it appears in the name, and the rule it broke.
type NameBreach struct {
	Component string
	Rule      refusalarm.Nested
}

// ValidateSuppliedName checks a name the user SUPPLIED, which becomes the
// workspace's branch, worktree directory and tab label as it stands. Its last
// `/`-separated component must have the slug's shape (ValidateSlugShape) with
// no word or length limit, and every earlier component must be a prefix
// (prefixShape). A name ending in a standing workspace's name
// (IsStandingName) breaks the rule before its shape is read. It answers the first breach, or
// nil for a legal name. The name is validated, never repaired.
func ValidateSuppliedName(name string) *NameBreach {
	components := strings.Split(name, "/")
	if IsStandingName(name) {
		return &NameBreach{Component: components[len(components)-1], Rule: NameRuleReserved}
	}
	last := len(components) - 1
	for i, component := range components[:last] {
		if !prefixShape.MatchString(component) {
			return &NameBreach{Component: components[i], Rule: NameRulePrefix}
		}
	}
	if ValidateSlugShape(components[last]) != nil {
		return &NameBreach{Component: components[last], Rule: NameRuleSlug}
	}
	return nil
}

// Fields is the breach of SUPPLIED as the invalid_name arm's fields — its
// `name`, `component` and nested `rule` arm — so a refusal and a read that
// answers the same breach (zettel.v1.ValidateWorkspaceName) fill the wire's
// zettel.v1.CreateWorkspaceInvalidName from one spelling.
func (b *NameBreach) Fields(supplied string) map[string]any {
	return map[string]any{"name": supplied, "component": b.Component, "rule": b.Rule}
}

// BareName strips a name's prefix, which is the component the worktree
// directory is named after ("ABC/foo" yields "foo").
func BareName(name string) string {
	return filepath.Base(name)
}

// IsInvalidName reports whether ERR, from a create, refuses the name it was
// given for breaking the naming rule. No later try of the same name changes
// that, while a name something else holds (IsNameRefusal) may come free.
func IsInvalidName(err error) bool {
	refused, ok := AsRefusal(err)
	return ok && refused.Arm == ArmInvalidName
}
