# Merge version increment

Zettel is versioned with semantic-version git tags on master. Every
landing on Zettel's own master is tagged with the next version and one
changelog line, so the version can never fall behind what landed. The daemon
decides the increment, and the queue creates the tag in the same step that
lands the merge.

## Core design principles

### The daemon decides the increment from what the landing changes
- **Principle (owner, 2026-12-26):** a landing whose own changes add, change,
  remove or rename a `.proto` file is MINOR, and every other landing is PATCH.
  Generated bindings alone do not count. No agent states minor or patch.
- **Why:** agents called almost any changed behavior a minor, changes to
  internal test tools included (0.709.0, 0.717.0), so the number said little.
  Whether the protos changed is a fact git answers.
- **One rule:** `semver.PartFor`. It is asked at the landing, of the diff from
  the target's tip before the landing to the landed commit, never earlier from
  a stored guess, since a rebase can change what a merge brings. A batch asks
  it of each merge's own changes. The queue summary's "Will tag version" asks
  it of the branch as it stands, and `tools/deploy/land-direct.sh` asks it through
  `zettel merge-queue next-version`. A git failure is a tagging fault, never a
  silent patch. It needs no lifecycle configuration beyond `version_tag`.

### MAJOR is the one increment that can be stated
- **Principle (owner, 2026-12-26, replacing 2026-10-13's "only a human tags
  a major"):** a request may ask for a major increment, and an agent asks only
  when the user asked for a major version. It raises the major number and
  resets the other two. "Major" is the owner's judgment of the product's
  maturity, never "a breaking change".

## Landed changes

### Tag format: bare `MAJOR.MINOR.PATCH`, no `v` prefix (2026-10-13)
- **What:** product version tags read `0.0.1`, not `v0.0.1`. The owner's
  seed tag `v0.0.1` (lightweight, on `1711e67a3`) was replaced by an
  annotated `0.0.1` on the same commit.
- **Why:** the owner prefers no prefix and left the call to the lead if a
  real reason favored `v`.
- **Why the `v` lost:** Go's module tooling is the only consumer here that
  requires `v`. It reads tags only as module versions, and this repository's
  Go modules live in subdirectories, so their version tags would have to be
  path-prefixed anyway (`src/proto/gen/go/v0.1.0`). A product tag can never
  serve as a Go module version, so the prefix buys nothing. MELPA Stable
  accepts either form.
- **Consequence:** the queue and the build look for the highest tag that
  parses as bare semver among the tags reachable from master, and ignore
  every other tag (`start/*`, `wip-*` and so on).

### The changelog lives in the tag annotations (2026-10-13)
- **What:** each increment carries one changelog line. The queue writes it as
  the annotation message of the tag it creates, so there is no changelog file
  for a landing to edit (or conflict over). A `CHANGELOG.md` is generated
  from the annotations when one is wanted.

### The request's increment and its two refusals (2026-10-13, reshaped 2026-12-26)
- **What:** `zettel.v1.FinishWorkspaceLand.version_increment`
  (`MergeWorkspaceVersionIncrement`: `changelog_line` and an optional `major`;
  the numbers and names of the former `minor` and `patch` arms are reserved),
  and the error arms `version_increment_required` and
  `version_increment_unexpected` (the latter's reason: unversioned repository,
  a target that is not the default branch, or a one-shot already merged
  upstream).
- **Why:** the owner wants the version always moved by the merge queue, with
  a changelog line, and never by a forgotten step.
- **A changelog line is required only for an agent's ask:** a merge onto
  Zettel's master that the AGENT path asked for is refused without one. A merge
  the user asks for may give one, and is otherwise tagged with a line naming
  its branch. The "unexpected" refusal applies to both paths.
- **The CLI:** `-changelog-line TEXT` and `-major`. A call that still passes
  `-version-part` is refused with a sentence saying the daemon decides, since
  sessions started earlier hold the old instructions.
- **Older records:** a stored or handed-over minor or patch still decodes and
  lands under this rule; only a stored major is kept.
- **Agent's ask travels as a command-file entry, not this rpc:** the
  command-file `Entry` (src/daemon/internal/commandfile/entry.go) carries the same
  two facts in JSON; the ingress maps it onto the same `merge.Request` the rpc
  builds, so both paths share one validation site in `merge.Enqueue`.
- **Consequences:**
  - The increment is persisted with the queue row (`merge_queue`, layout 49)
    and carried across the async hand-off to the merge workspace's own row,
    because the version is computed when the merge LANDS.
  - The tag is created right after the fast-forward, inside the committing
    step; a restart that finds the target on the recorded merge commit
    re-enters the "landed" path, which creates the tag if it is missing.
    A tag already on the merge commit is the step having finished before the
    restart. A tag of the computed name on any OTHER commit is a fault: the
    landing stands (the target already moved), the fault is logged at ERROR,
    and the bubble draws no version.
  - The landed version rides `merge.outcome` and its persisted `outcomeDoc`,
    so a restart between the landing and the bubble's terminal still draws
    it.

### The bubble head's version (2026-10-13)
- **What:** `frontend.v1.FeedMergeHead.version` (`FeedMergeVersion`: leading
  text, the incremented number, optional trailing text).
- **Why (owner):** once a merge into Zettel's master lands and its bubble
  folds, the visible head shows the new version with the incremented number
  colored green.
- **Consequence:** the daemon splits the version; the webapp draws the three
  runs verbatim and colors only the incremented one, deriving nothing.
