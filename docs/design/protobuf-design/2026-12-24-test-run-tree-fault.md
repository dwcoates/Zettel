# A test run's abort says when the tree is at fault

A test run that stopped before it planned reached the daemon as one shape whatever stopped it, so a worktree whose `go.mod` needed `go mod tidy` was recorded as a daemon failure at ERROR.

## Landed changes

### The abort states the tested tree's own fault

- **What changed**: `testrun.v1.TestRunAborted` gained an optional tree fault, an empty message whose presence says the tested tree's contents are the whole cause.
- **Why**: only the runner sees the go command's failure as it happens. The daemon would otherwise have to read a person's sentence to tell a half-made edit from a host failure.
- **Consequences**:
  - Unset means the runner's own failure. A worktree cut before this change runs its own older runner, which never sets it, so its aborts stay ERROR.
  - The runner decides by the go command's own words (`tools/test/runner/internal/reuse/treefault.go`), since that command exits 1 for a failed download too. A wording it does not know stays the runner's.
  - When several suites fail at once, one failure that is not the tree's keeps the abort the runner's.
- **Rejected**: an exit status like `uncompilable-runner-outcome`'s. That case has no runner to send an event; here the runner is running and already states its abort.
