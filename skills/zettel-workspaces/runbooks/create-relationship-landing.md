# Creating a workspace: relationship and landing target

Whether to create a workspace at all, and what its prompt holds, is the
metaprompt's "One task is done and landed by the one workspace that does it".
So a create is a ONE-SHOT (`-one-shot`) unless its work has no single branch to
land, and then it says why with `-stays-open REASON` (`create-flags`).

NOTHING IS IMPLIED. Every create names its repository (`-repository here` or
a main-checkout directory), its relationship, its context, and, when it is
not the relationship's default, its landing target:

- `-relationship` is how the new workspace stands to its creator's work:
  - `child -parent WS` works on part of WS's work and keeps coordinating
    with it. WS is its parent and OWNER: the sidebar nests it under WS (under
    a divider naming its repository when that is not WS's), WS FOLLOWS it
    automatically without `workspace subscribe` (WS is told its questions,
    its landing and its finish; NOT its turn ends, see "TURN-END
    SUBSCRIPTIONS" in `subscribe.md`), and WS reviews it and finishes
    it. WS cannot be finished, backlogged or merged away while the child
    is open. A `-parent` naming a space instead makes it a quiet member of
    that space (`create-placement`).
  - `peer` is tangential, self-sufficient, fire-and-forget: in its
    repository's own space, followed by nobody, with no owner, and it always lands itself. Who created it is still recorded (`createdBy` in its
    status).
- `-lands-into` is the landing target, SEPARATE from the relationship and
  optional. A workspace is always cut from what it lands into.
  - Unset is the relationship's default: a child lands into its parent when
    the parent is of the same repository, and on its own repository's main
    branch otherwise (no branch crosses repositories); a peer lands on main.
  - `-lands-into main` opts out of the default, e.g. a piece of a split task,
    which lands on its own.
  - `-lands-into WS` lands into any open workspace of the SAME repository,
    e.g. a fix sent into another workspace's unlanded branch.
  - `-origin-master` cuts the workspace from origin's main branch, fetched as
    the create runs, when the work must start from what is pushed rather than
    the local main branch; it goes only with `-lands-into main`.

Choose the combination from what the work needs (every `fork` row is within
one repository, except the move in `reorganize.md`):

| want | form | relationship | lands into | context | how common |
|---|---|---|---|---|---|
| one task, told of its landing: a tangential fix, a round of instrumentation, a lead's task | `-one-shot` | `child -parent here` | `-lands-into main` | `fresh` or `fork -fork here` | common |
| one task this workspace need not hear of | `-one-shot` | `peer` | main | `fresh` or `fork -fork here` | common |
| each of the two or more pieces of a task that really needs splitting, created before its code is written | `-one-shot` | `child -parent here` | `-lands-into main` | `fresh` or `fork -fork here` | situational |
| a task on main that needs another workspace Y's context | `-one-shot` | `peer` | main | `fork -fork Y` | uncommon |
| one task in a different repository (`-repository DIR`) | `-one-shot` | `child -parent here` or `peer` | its main | `fresh` | situational |
| a fix another workspace W needs on its unlanded branch | `-one-shot` | `child -parent W` | W (default) | `fork -fork W` or `fresh` | uncommon |
| open-ended work with the user, or a review they will discuss | `-stays-open REASON` | `peer` | main | `fresh` | situational |
| coordinating several pieces, e.g. all the work in a different repository | `-stays-open REASON` | `child -parent here` | its main | `fresh` | situational |

- A piece that depends on another's landing finishes with
  `-placement behind=<its merge>` (`/zettel-merge-queue`).

- Rework or a fix to a change another workspace made is never a created
  workspace; it is sent to that workspace with `workspace prompt`
  (reopened with `workspace open` first if finished), per the metaprompt's
  "Rework" section.
- EVERY WORKSPACE LANDS ITSELF, whatever its relationship and context: a
  child still nests under its parent and is followed by
  it, and its parent (or the user) may also land it with
  `workspace finished CHILD`. Any other workspace is refused
  (`requester_may_not_land`).
