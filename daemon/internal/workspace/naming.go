package workspace

import (
	"zettel/daemon/internal/slugrule"

	"fmt"
	"os"
	"path/filepath"
	"strings"

	"zettel/daemon/internal/dirpath"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/worktreedir"
)

// The naming rule's constants. The rule itself — lowercase, hyphenated, at
// most four words — is stated to the model by
// prompts/workspace-name-from-prompt.md and checked here on its answer: a
// name is validated, never repaired.
const (
	// UnnamedSlugPrefix leads the name a create with neither a supplied name
	// nor an initial prompt is given: the workspace's own minted id, prefixed
	// so the roster reads it as an unnamed workspace rather than a hash.
	UnnamedSlugPrefix = "workspace-"
	// SlugMaxLen bounds the slug's length in characters.
	SlugMaxLen = slugrule.MaxLen
	// WorktreeDirSuffix is appended to a repository's own directory name to
	// form the SIBLING worktrees directory new worktrees are created in
	// (worktreedir.Suffix).
	WorktreeDirSuffix = worktreedir.Suffix
	// PrefixEnv names the workspace-name prefix. A prefix makes names
	// "<prefix>/<slug>" (the "ABC/" convention), and the worktree directory is
	// still the bare slug.
	PrefixEnv = "AGENT_WORKSPACE_PREFIX"
	// LegacyPrefixEnv is the older spelling of PrefixEnv external launchers
	// still set. PrefixEnv beats it.
	LegacyPrefixEnv = "CLAUDE_WORKSPACE_PREFIX"
)

// Prefix reports the workspace-name prefix in bare form (no trailing slash),
// empty when neither environment variable names one.
func Prefix() string {
	if v := os.Getenv(PrefixEnv); v != "" {
		return v
	}
	return os.Getenv(LegacyPrefixEnv)
}

// SlugWordCount counts the words in a naming answer: its runs of ASCII letters
// and digits. On a well-shaped slug that is its hyphen-separated words; on any
// other answer ("Fix the login bug") it is still the count a person would
// read, which is what the naming call's correction reports back.
func SlugWordCount(answer string) int { return slugrule.WordCount(answer) }

// ValidateSlug reports whether a naming answer is a legal slug — its shape
// AND its limits — naming what is wrong with it when it is not.
func ValidateSlug(slug string) error {
	if err := ValidateSlugShape(slug); err != nil {
		return err
	}
	if words := SlugWordCount(slug); words > SlugWordLimit {
		return fmt.Errorf("the answer is %d words, over the %d-word limit", words, SlugWordLimit)
	}
	if len(slug) > SlugMaxLen {
		return fmt.Errorf("the answer is %d characters, over the %d-character bound", len(slug), SlugMaxLen)
	}
	return nil
}

// refuseSuppliedName refuses SUPPLIED as RPC's invalid_name, recorded on
// LOG, when it breaks the naming rule (ValidateSuppliedName), and answers nil
// for a legal name. It is the ONE spelling of that refusal: a create's
// supplied name and a rename are held to one rule, so they are refused alike.
func refuseSuppliedName(log dlog.Logger, rpc, supplied string) error {
	breach := ValidateSuppliedName(supplied)
	if breach == nil {
		return nil
	}
	return refuseWith(log, rpc, ArmInvalidName,
		fmt.Sprintf("the name %q breaks the %s rule at %q", supplied, breach.Rule, breach.Component), false,
		breach.Fields(supplied))
}

// IsInvalidName reports whether ERR, from a create, refuses the name it was
// given for breaking the naming rule. No later try of the same name changes
// that, while a name something else holds (IsNameRefusal) may come free.
func IsInvalidName(err error) bool {
	refused, ok := AsRefusal(err)
	return ok && refused.Arm == ArmInvalidName
}

// Name composes the workspace name (which is also the branch name) from the
// prefix and the slug: "<prefix>/<slug>" when a prefix is set, the bare slug
// otherwise.
func Name(prefix, slug string) string {
	if prefix == "" {
		return slug
	}
	return strings.TrimSuffix(prefix, "/") + "/" + slug
}

// WorktreeDir answers where a new worktree for branch goes, given the
// repository directory it is cut from. The rule, unchanged from the system this
// replaces:
//
//   - the directory name is the branch's BARE component;
//   - when repoDir is the MAIN worktree (its .git is a directory), the parent
//     is the SIBLING directory "<repo basename><WorktreeDirSuffix>" beside it —
//     `~/.config/doom` yields `~/.config/doom-worktrees/<slug>`;
//   - when repoDir is itself a worktree (its .git is a regular file), the
//     parent is repoDir's own parent, so worktrees stay siblings of each other
//     rather than nesting.
//
// A repository is identified throughout the daemon by its COMMON DIR
// ("<repo>/.git"), which is what a create is handed; the placement rule is
// about the WORKTREE, so a common dir is read back to the main worktree it
// belongs to first.
//
// A branch with no safe directory component is an error rather than a guess.
func WorktreeDir(repoDir, branch string) (string, error) {
	bare := BareName(branch)
	if bare == "" || bare == "." || bare == string(filepath.Separator) {
		return "", fmt.Errorf("branch %q has no safe worktree directory name", branch)
	}
	parent, err := WorktreeParent(repoDir)
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, bare), nil
}

// WorktreeParent answers the directory repoDir's new worktrees are made in,
// by WorktreeDir's placement rule: the one rule the landed-worktree reaper
// reads too (internal/worktreedir).
var WorktreeParent = worktreedir.Parent

// MainWorktreeDir answers the worktree a repository directory names
// (worktreedir.Main).
var MainWorktreeDir = worktreedir.Main

// IsWorktree reports whether dir is a git worktree at all: it holds a .git
// entry, either the main worktree's directory or a linked worktree's file. A
// directory that is neither is refused at registration.
func IsWorktree(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// normalizeDir is the one spelling of "the same directory": dirpath.Canonical's
// (absolute, cleaned, symlinks resolved, on-disk case). Registration is
// idempotent by this, and a WorkspaceRef's dir is compared against it.
func normalizeDir(dir string) (string, error) {
	if dir == "" {
		return "", fmt.Errorf("a workspace directory is required")
	}
	normalized, err := dirpath.Canonical(dir)
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", dir, err)
	}
	return normalized, nil
}
