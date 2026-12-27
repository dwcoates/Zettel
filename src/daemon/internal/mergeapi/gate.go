package mergeapi

// TestRunnerDoesNotCompile is the exit status of a test run whose runner the
// compiler rejected at the tree's own source (tools/test/test-all.sh
// RUNNER_DOES_NOT_COMPILE). It is the tree's failure: a gate takes it as any
// failed run, with a fixing attempt, and a workspace's own run is answered
// without an ERROR of the daemon's (server.RunTests). No runner exits it, so
// it never stands for one that compiled and died.
const TestRunnerDoesNotCompile = 65
