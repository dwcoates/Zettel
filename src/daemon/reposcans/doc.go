// Package reposcans holds the tests that read more than one system's tree:
// the checks that keep the merge gate's suite selection honest against every
// suite's real dependencies, and the source scans that hold the whole
// repository to one rule.
//
// They live in a module of their own, outside every system's suite, so no
// system's reuse key covers the other systems' trees (tools/test/runner/internal/reuse):
// a webapp edit no longer invalidates the daemon suite.
//
// EACH PACKAGE HOLDS THE SCANS THAT READ THE SAME TREES, and declares those
// trees (tools/test/runner/roster, the repo-scans suite), so a landing reruns only the
// scans it can affect:
//
//   - this package: the scans of every file of the repository, which nearly
//     every landing reruns, so it stays cheap and links little;
//   - checkoutscans: the scans of every file that were each a shell harness's,
//     the package keyed on who the machine's user is as well, for one of them;
//   - goscans: the scans of every Go file (roster.GoTrees);
//   - selection: the merge gate's suite selection and the mock rule;
//   - agreements: the files that restate one fact, held to each other;
//   - wiredecoders: Emacs's decoders, held to the schema;
//   - daemonrules: the daemon module's rule tests, which run first in the
//     merge gate with the rest of this suite, in a tests round of its own,
//     before the rest of the gate's suites.
//
// A new scan goes in the package that already reads its trees. A unit is
// refused every path it does not declare and every path git ignores, so every
// scan reads the checkout through internal/repofiles, which leaves the ignored
// paths out and reads each listing and file once a process.
package reposcans
