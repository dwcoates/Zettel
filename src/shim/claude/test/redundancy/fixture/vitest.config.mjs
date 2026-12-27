// The package test/integration/redundancy-*.test.ts measure. Its cases are
// not named as tests are, so no suite of the shim collects them.
import { zettelViteServer } from "../../../../../../bin/vite-server.mjs";

export default { server: zettelViteServer, test: { include: ["cases/*.case.ts"] } };
