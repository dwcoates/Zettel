package merge

import (
	"context"
	"fmt"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/gitclient"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/refusalarm"
	"zettel/daemon/internal/semver"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"

	"zettel/logging/logsite"
	frontendv1 "zettel/proto/frontend/v1"
)

// The reasons an increment is unexpected, spelled as the
// zettel.v1.MergeWorkspaceVersionIncrementUnexpected.reason arms.
const (
	reasonUnversionedRepository = refusalarm.Nested("unversioned_repository")
	reasonNotDefaultBranch      = refusalarm.Nested("not_default_branch")
)

// requestDeploy reads where a request's deploy lands and its repository's
// deploy config, refusing a repository that states no usable deploy. Nothing
// is recorded before it answers.
func (o *orchestrator) requestDeploy(ctx context.Context, requester workspacestate.Workspace, req Request) (deployTarget, error) {
	target, err := o.requestTarget(ctx, requester, req)
	if err != nil {
		return deployTarget{}, err
	}
	return o.deployTargetFor(ctx, requester.ID, target)
}

// checkVersion refuses a request whose say about the version does not match
// where it lands (merge_version_increment.proto): no changelog line on an
// agent's deploy onto a versioned repository's main branch, or one on any
// deploy that is not that. The user's own ask may land on main without one.
func checkVersion(ws ids.WorkspaceID, req Request, d deployTarget) error {
	version := req.Source.Version
	if version == nil && req.By == RequestedByUser {
		return nil
	}
	versioned := d.localMerge().GetVersionTag() != nil
	switch {
	case version == nil && versioned && d.toMain:
		return refuse(ArmVersionIncrementRequired, ws, "a deploy onto the main branch of a versioned repository gives its changelog line")
	case version != nil && !versioned:
		return unexpectedVersion(ws, reasonUnversionedRepository, "the repository's deploy config %s versions nothing", d.repoRoot)
	case version != nil && !d.toMain:
		return unexpectedVersion(ws, reasonNotDefaultBranch, "the deploy lands in the parent workspace's checkout, not on the repository's main branch")
	}
	return nil
}

// requestTarget answers where a request's merge will land, by the rule the
// run resolves its subject by (resolveSubject): a workspace's own branch in
// the target recorded at creation (the main worktree for the main checkout,
// which has no creation), another workspace's in that workspace's, and a named
// branch run in place in the repository's main worktree.
func (o *orchestrator) requestTarget(ctx context.Context, requester workspacestate.Workspace, req Request) (string, error) {
	switch {
	case req.Source.Kind == mergestate.MergeSourceBranch:
		return o.deps.Git.MainWorktree(ctx, requester.Dir)
	case req.Source.Kind == mergestate.MergeSourceWorkspace:
		job, err := o.layoutFor(ctx, req.Source.Workspace)
		if err != nil {
			return "", err
		}
		return job.Layout.TargetDir, nil
	}
	job, err := o.layoutFor(ctx, requester.ID)
	if err != nil {
		return "", err
	}
	return job.Layout.TargetDir, nil
}

// unexpectedVersion is the unexpected-increment refusal with its reason arm.
func unexpectedVersion(ws ids.WorkspaceID, reason refusalarm.Nested, format string, args ...any) *RefusalError {
	refusal := refuse(ArmVersionIncrementUnexpected, ws, format, args...)
	refusal.Fields = map[string]any{"reason": reason}
	return refusal
}

// landedVersion is the version a landing tagged and the part it moved.
type landedVersion struct {
	tag  string
	part semver.Part
}

// versions reports that every landing of R's merge is tagged with a version:
// it lands on the main branch of a repository that versions its landings.
func (r *run) versions() bool {
	return r.target.toMain && r.target.localMerge().GetVersionTag() != nil
}

// landingPart is which part the landing made by the merge commit moves, the
// request having said SAID (nil for nothing): semver.PartFor over what the
// merge commit itself brought to the target, its diff against its first
// parent, so a batch's merges are each judged by their own changes. It is read
// at the landing and never guessed earlier: a rebase changes what a merge
// brings.
func (r *run) landingPart(ctx context.Context, said *mergestate.VersionIncrement, commit string) (semver.Part, error) {
	return versionPartOf(ctx, r.git, r.subject.targetDir, commit+"^1.."+commit, said != nil && said.Major)
}

// versionPartOf is semver.PartFor over the paths RANGESPEC changes in DIR, the
// one reading of them the landing and its forecast share.
func versionPartOf(ctx context.Context, git gitclient.Git, dir, rangeSpec string, major bool) (semver.Part, error) {
	paths, err := git.ChangedPaths(ctx, dir, rangeSpec)
	if err != nil {
		return 0, fmt.Errorf("merge: reading what %s changes, which decides the version's increment: %w", rangeSpec, err)
	}
	return semver.PartFor(paths, major), nil
}

// tagVersion tags commit, the merge commit the target now carries, with the
// next version, counting from the highest version reachable from base (see
// landed). The part it moves is the landing's own (landingPart), and the tag's
// message is SAID's changelog line, or the landed BRANCH's name for a landing
// whose request gave none. It answers nil when the landing is not versioned.
//
// A FAULT HERE NEVER UN-LANDS THE MERGE: the target has already moved. A tag
// that cannot be made is recorded at ERROR with what the step knew, and the
// landing is drawn without a version. A part that cannot be read is such a
// fault, never a patch.
//
// THE DAEMON'S EXIT IS NO FAULT, and it is the one error answered: the step
// must stop BEFORE its landing is recorded, so the next boot resumes it at
// the committing step, finds the target on the merge commit, and tags it then.
func (r *run) tagVersion(ctx context.Context, said *mergestate.VersionIncrement, branch, commit, base string) (*landedVersion, error) {
	const op = "daemon.merge.version"
	if !r.versions() {
		return nil, nil
	}
	target := r.subject.targetDir
	fields := dlog.Context{dlog.KeyWorkspaceID: string(r.ws), "target": target, "commit": commit, "base": base, "branch": branch}
	log := r.o.log(ctx, r.ws)
	fault := func(message logsite.Message, err error) (*landedVersion, error) {
		if err != nil && r.stopping(err) {
			log.Info(op, "the daemon is exiting before the landed merge was tagged; the next boot tags it", withField(fields, "error", err.Error()))
			return nil, err
		}
		if err != nil {
			fields["error"] = err.Error()
		}
		log.Log(dlog.LevelError, op, message, fields)
		return nil, nil
	}
	// THE STEP FINISHED BEFORE A RESTART when the merge commit already carries
	// a version tag: only the queue tags a merge commit. The tag says what moved.
	at, err := r.git.TagsAt(ctx, target, commit)
	if err != nil {
		return fault(logsite.Msg("could not read the tags on the landed merge commit; it is drawn without a version"), err)
	}
	if v, ok := semver.Highest(at); ok {
		log.Info(op, "the landed merge commit already carries its version tag", withField(fields, "version", v.String()))
		return &landedVersion{tag: v.String(), part: v.MovedPart()}, nil
	}
	if r.untaggable != nil {
		return fault(logsite.Msg("another writer held the main checkout, so the landed merge could not be tagged; it is drawn without a version"), r.untaggable)
	}
	reachable, err := r.git.TagsMerged(ctx, target, base)
	if err != nil {
		return fault(logsite.Msg("could not read the version tags reachable from the tip the merge landed on; it is drawn without a version"), err)
	}
	previous, ok := semver.Highest(reachable)
	if !ok {
		return fault(logsite.Msg("no version tag is reachable from the tip the merge landed on, so there is no version to increment; tag master by hand"), nil)
	}
	part, err := r.landingPart(ctx, said, commit)
	if err != nil {
		return fault(logsite.Msg("could not read what the landed merge changed, which decides its increment; it is drawn without a version"), err)
	}
	next := previous.Next(part)
	line := "Land " + branch
	if said != nil {
		line = said.ChangelogLine
	}
	fields["previous"], fields["version"], fields["part"] = previous.String(), next.String(), part.String()
	if err := r.git.CreateAnnotatedTag(ctx, target, next.String(), commit, line); err != nil {
		return fault(logsite.Msg("could not create the landed merge's version tag; it is drawn without a version"), err)
	}
	log.Info(op, "tagged the landed merge with its version", fields)
	return &landedVersion{tag: next.String(), part: part}, nil
}

// headVersion is the bubble head's version element for a landed version.
func headVersion(v *landedVersion) *frontendv1.FeedMergeVersion {
	if v == nil {
		return nil
	}
	parsed, ok := semver.Parse(v.tag)
	if !ok {
		panic(fmt.Sprintf("merge: the landed version %q is not a version tag", v.tag))
	}
	leading, incremented, trailing := parsed.Split(v.part)
	out := &frontendv1.FeedMergeVersion{
		Leading:     &frontendv1.FeedMergeVersionLeading{Text: leading},
		Incremented: &frontendv1.FeedMergeVersionIncremented{Text: incremented},
	}
	if trailing != "" {
		out.Trailing = &frontendv1.FeedMergeVersionTrailing{Text: trailing}
	}
	return out
}

// versionDoc and landedVersion carry a landed version through the record.
type versionDoc struct {
	Tag  string `json:"tag"`
	Part string `json:"part"`
}

func toVersionDoc(v *landedVersion) *versionDoc {
	if v == nil {
		return nil
	}
	return &versionDoc{Tag: v.tag, Part: v.part.String()}
}

func (d *versionDoc) landed() (*landedVersion, error) {
	if d == nil {
		return nil, nil
	}
	part, err := semver.ParsePart(d.Part)
	if err != nil {
		return nil, err
	}
	if _, ok := semver.Parse(d.Tag); !ok {
		return nil, fmt.Errorf("merge: the recorded landed version %q is not a version tag", d.Tag)
	}
	return &landedVersion{tag: d.Tag, part: part}, nil
}
