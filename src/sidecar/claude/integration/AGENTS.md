# src/sidecar/claude/integration/

The sidecar's integration suite. Two module-wide rules govern every test here (`AGENTS.md`):

- "Tests NEVER run real git or a real vendor"
- "A system's integration tests run that system alone; every other system is a mock"

## What is real and what is a mock here

- Real: the sidecar binary, the one system under test.
- Store: the in-process fake store (`startFakeStore` in `helpers_test.go`), which keeps what the store's contract makes durable with a batch (cursors, shell run claims), validates writes with the store's own `protohelpers/storewrite`, and answers each agent's book as the sidecar wrote it. The real `shim-store` binary is never started here; what the store does with the sidecar's writes (paging, watches, restamps, identity refusals) is tested in `shim-store`'s suite.
- Vendor: never reached. Vendor files are built from `testdata/` fixtures and grown by the test itself. What the shim's fake vendor writes is read by the unit tests, from the goldens the shim's suite records (`mockgoldens_test.go`).

A test that needs the real store to say anything useful belongs in `tests/e2e/`.

A test that needs no real process and no real socket belongs in the unit tests one directory up. The tests that stay here, and what only each proves, are in `docs/optimization/tier-moves/STAY.tsv`.
