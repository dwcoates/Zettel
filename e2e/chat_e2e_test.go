// chat_e2e_test.go — a learn chat thread, end to end: the real daemon, the
// real shim answering through the fake SDK (whose plain answer is
// "echo: <prompt> ..."), and the REAL learn holding the graph.
//
// One step crosses every process a thread runs through. What the daemon and
// learn each decide about a thread (its roster row, its branches, its
// highlights, its abbreviation, its archive) is held by their own tests.
package e2e

import (
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"zettel/e2e/kit/stack"
	frontendv1 "zettel/proto/frontend/v1"
	learnv1 "zettel/proto/learn/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"
)

// exchangesOf is a chat view's shown path, or none for an empty view.
func exchangesOf(v *frontendv1.ChatView) []*frontendv1.ChatExchange {
	return v.GetConversation().GetExchanges()
}

// settled reports whether V shows N exchanges with no question in flight, the
// last answered with WORDS.
func settled(v *frontendv1.ChatView, n int, words string) bool {
	ex := exchangesOf(v)
	return len(ex) == n && v.GetConversation().Pending == nil &&
		strings.Contains(ex[n-1].GetAnswer().GetMarkdown().GetText(), words)
}

// graphOf reads THREAD's nodes from the world's learn, oldest first.
func graphOf(t *testing.T, w *stack.World, thread *workspacev1.WorkspaceRef) []*learnv1.Node {
	t.Helper()
	resp, err := w.Learn.Client.GetThread(w.Ctx(), connect.NewRequest(&learnv1.GetThreadRequest{Thread: &learnv1.ThreadId{Id: thread.GetId()}}))
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("learn GetThread = %v, %v", resp, err)
	}
	return resp.Msg.GetSuccess().GetNodes()
}

// searched answers the threads SearchChats finds for QUERY.
func searched(t *testing.T, w *stack.World, query string) []string {
	t.Helper()
	resp, err := w.Client().SearchChats(w.Ctx(), connect.NewRequest(&zettelv1.SearchChatsRequest{Query: query}))
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("SearchChats(%q) = %v, %v", query, resp, err)
	}
	var ids []string
	for _, m := range resp.Msg.GetSuccess().GetMatches() {
		ids = append(ids, m.GetThread().GetId())
	}
	return ids
}

// testAChatThreadLivesItsWholeLife proves a chat thread's first question
// crosses every process it runs through: the daemon starts the thread, the
// real shim answers it, the real learn holds it as the graph's root, and the
// daemon's search finds it there.
//
// Seam: daemon -> shim and learn store, a chat thread from its first question to its search
func testAChatThreadLivesItsWholeLife(t *testing.T) {
	// Arrange: a question whose words no other step of the shared graph asks.
	const question = "Why do marigolds follow daylight?"
	w := stack.SharedWorld(t)
	ctx := w.Ctx()

	// Act
	created, err := w.Client().CreateThread(ctx, connect.NewRequest(&zettelv1.CreateThreadRequest{
		Question: &zettelv1.CreateThreadQuestion{Text: question},
	}))
	if err != nil || created.Msg.GetSuccess() == nil {
		t.Fatalf("CreateThread = %v, %v", created, err)
	}
	thread := created.Msg.GetSuccess().GetThread()
	w.Daemon.Claim(thread.GetDir())

	// Assert: the shim's answer is drawn, and learn holds the question.
	chat := w.WatchChat(thread)
	defer chat.Close()
	harness.AwaitView(t, ctx, chat, "the first answer", func(v *frontendv1.ChatView) bool {
		return settled(v, 1, "echo: "+question)
	})
	if nodes := graphOf(t, w, thread); len(nodes) != 1 || nodes[0].GetQuestion().GetText() != question {
		t.Fatalf("graph = %v, want the first question as its root", nodes)
	}

	// Assert: the thread is found by what was asked, and by nothing else.
	if got := searched(t, w, "marigolds"); !slices.Equal(got, []string{thread.GetId()}) {
		t.Fatalf("SearchChats(marigolds) = %v, want the thread", got)
	}
	if got := searched(t, w, "lifetimes"); len(got) != 0 {
		t.Fatalf("SearchChats(lifetimes) = %v, want none", got)
	}
}
