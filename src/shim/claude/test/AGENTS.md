# shim/test/

The shim's unit (`test/`) and integration (`test/integration/`) suites. Two module-wide rules govern every test here (`AGENTS.md`):

- "Tests NEVER run real git or a real vendor"
- "A system's integration tests run that system alone; every other system is a mock"

## What is real and what is a mock here

- Real: the shim, the one system under test.
- Vendor: the mocked SDK (`src/fake/`).
- Store: the in-process fake store (`test/fakes/store-server.ts`).
- Daemon: the test itself starts the shim with the argv and environment the daemon gives it, inside the test process or as a real one (`AGENTS.md`, "An integration case's shim runs inside the test process"), and speaks for the daemon. No daemon is started here.
- Git: no test here runs git. One that ever needs it uses the fake git executable (`tools/test/fake-git.sh`).
