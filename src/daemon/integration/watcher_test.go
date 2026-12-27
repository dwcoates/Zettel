//go:build integration

package integration

import (
	"strings"
	"testing"

	"connectrpc.com/connect"

	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"
)

// TestAFinishedWorkflowRunIsToldThroughTheRealWatcher joins the real Watcher
// (src/services/watcher) with a real daemon, each process reached through the
// other's socket: the daemon passes the follow on, the Watcher reads the
// workspace from the daemon's state file and the run from GitHub, and hands
// its notice back to the daemon, which starts a turn on the workspace's shim.
//
// The run is already finished when it is asked about, so the follow wakes the
// Watcher's own delivery and nothing waits for its next poll. That it wakes is
// src/services/watcher/internal/watcherserver's to prove: without it the poll would still tell the
// run here, only later.
//
// THE DAEMON IS ITS OWN: the suite's shared one keeps its state in memory,
// which another process cannot attach.
func TestAFinishedWorkflowRunIsToldThroughTheRealWatcher(t *testing.T) {
	t.Parallel()
	// Arrange
	const url = "https://github.com/acme/site/actions/runs/7"
	f := newOpened(t, harness.Opts{DurableState: true, GitHub: harness.GitHubAnswers{
		"repos/acme/site/actions/runs/7": harness.GitHubJSON(`{"name": "Release", "status": "completed", "conclusion": "success", "head_sha": "c0ffee", "html_url": "` + url + `"}`),
	}})
	f.shim.ExpectStartSession()

	// Act
	resp, err := f.d.Client().SubscribeGithubWorkflowRun(f.d.Ctx(), connect.NewRequest(&zettelv1.SubscribeGithubWorkflowRunRequest{
		Subscriber: f.ws,
		Run:        &zettelv1.SubscribeGithubWorkflowRunRequest_Url{Url: url},
	}))

	// Assert: the Watcher's answer reaches the caller, and its notice the shim.
	if err != nil || resp.Msg.GetSuccess().GetAlreadyCompleted() == nil {
		t.Fatalf("SubscribeGithubWorkflowRun = (%v, %v), want a run already finished", resp, err)
	}
	// How the notice reads is src/services/watcher/internal/prwatch's to prove, so only the facts
	// that crossed are looked for here.
	turn := f.shim.ExpectStartTurn()
	if got := turn.GetOrigin(); got != conversationv1.PromptOrigin_PROMPT_ORIGIN_GITHUB_WORKFLOW_RUN_NOTICE {
		t.Fatalf("the notice's turn came under %v, want a workflow run's notice", got)
	}
	said := text(turn.GetSaid())
	for _, fact := range []string{"acme/site/runs/7", `"Release" finished: success`, "c0ffee", url} {
		if !strings.Contains(said, fact) {
			t.Fatalf("the notice's turn said %q, want it to name %q", said, fact)
		}
	}
	// The daemon's answer to the submission reaches the Watcher, which records
	// the notice as told under the turn the shim was given. The daemon must
	// not end before that answer: its end would cut the call short.
	f.d.AwaitLogRecord(f.d.WatcherRunLogPath(), "the notice recorded as told", func(r harness.LogRecord) bool {
		return r.Operation == "watcher.prwatch.notice" && r.Context["turn"] == turn.GetTurn().GetValue()
	})
}
