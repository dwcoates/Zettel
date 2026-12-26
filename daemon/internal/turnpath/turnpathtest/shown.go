package turnpathtest

import (
	"context"
	"reflect"
	"strings"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	frontendv1 "zettel/proto/frontend/v1"

	"zettel/protohelpers/rosterwalk"

	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/protoarm"
)

// Shown is what a workspace's views show at one moment, in the words a test
// compares: what a reader of the page and of the roster would say they see.
type Shown struct {
	// Feed is the root feed's prompts, responses and turn ends, oldest first:
	// "prompt: <text>", "response: <text>", "ended: concluded". A row of any
	// other kind reads as its kind alone.
	Feed []string
	// Held is the held tray, first out first: "<text> (<why it waits>)", where
	// why is the arm of HeldPrompt.classification, then of its hold.
	Held []string
	// Footer is the footer's status, and under it what it is doing:
	// "working.thinking".
	Footer string
	// Row is the roster row's status.
	Row string
}

// Shown reads the workspace's views.
func (w *Workspace) Shown() Shown {
	w.d.t.Helper()
	page, held := w.RootFeed()
	out := Shown{Footer: status(w.Footer().GetStrip().GetStatus()), Row: status(w.Row())}
	for _, row := range page {
		out.Feed = append(out.Feed, rowSays(row))
	}
	for _, item := range held {
		out.Held = append(out.Held, heldSays(item))
	}
	return out
}

// Expect fails the test unless the views show WANT. WHEN names the moment.
func (w *Workspace) Expect(when string, want Shown) {
	w.d.t.Helper()
	if got := w.Shown(); !reflect.DeepEqual(got, want) {
		w.d.t.Fatalf("%s the views show\n  feed:   %q\n  held:   %q\n  footer: %s\n  row:    %s\nwant\n  feed:   %q\n  held:   %q\n  footer: %s\n  row:    %s",
			when, got.Feed, got.Held, got.Footer, got.Row, want.Feed, want.Held, want.Footer, want.Row)
	}
}

// RootFeed is the root feed's newest page, oldest row first, and its held
// tray.
func (w *Workspace) RootFeed() ([]*frontendv1.FeedRow, []*frontendv1.FeedHeldItem) {
	w.d.t.Helper()
	page, _, held, err := w.d.Path.Feed.OpenPage(context.Background(), w.ID, feedid.Feed{Root: true})
	if err != nil {
		w.d.t.Fatalf("turnpathtest: open the root feed of %s: %v", w.ID, err)
	}
	if page.GetSuccess() == nil {
		w.d.t.Fatalf("turnpathtest: the root feed of %s answered %v, want a page", w.ID, page)
	}
	return page.GetSuccess().GetRows(), held.GetItems()
}

// Footer is the footer's newest view.
func (w *Workspace) Footer() *frontendv1.FooterView {
	view, _ := w.d.Path.Footer.Topic(w.ID).Latest()
	return view
}

// Topbar is the topbar's newest view.
func (w *Workspace) Topbar() *frontendv1.TopbarView {
	view, _ := w.d.Path.Topbar.Topic(w.ID).Latest()
	return view
}

// Row is the workspace's roster row.
func (w *Workspace) Row() *frontendv1.RosterRow {
	w.d.t.Helper()
	row, _, ok := w.d.Path.Sidebar.Row(w.ID)
	if !ok {
		w.d.t.Fatalf("turnpathtest: the roster holds no row for %s", w.ID)
	}
	return row
}

// RowWalk runs ACT, a step or several, and answers every status the roster
// published the workspace's row with, from the one standing before ACT to the
// one standing after it, consecutive repeats collapsed: for a test of the
// states a row passes through, which Shown, read between steps, never sees.
func (w *Workspace) RowWalk(act func()) []string {
	w.d.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// EACH PUSH IS WORK IN FLIGHT UNTIL IT IS READ, so a step of ACT ends with
	// every push it caused in the walk.
	pushes, read := w.d.Path.Sidebar.Topic().SubscribeCounted(ctx)
	var walk []string
	ended := make(chan struct{})
	// inflight: joined: the walk waits for it.
	go func() {
		defer close(ended)
		for push := range pushes {
			for _, row := range rosterwalk.AllRows(push) {
				if row.GetWorkspace().GetWorkspace().GetId() != string(w.ID) {
					continue
				}
				if says := status(row); len(walk) == 0 || walk[len(walk)-1] != says {
					walk = append(walk, says)
				}
			}
			read()
		}
	}()
	act()
	cancel()
	<-ended
	return walk
}

// rowSays is one feed row in words.
func rowSays(row *frontendv1.FeedRow) string {
	switch {
	case row.GetUserPrompt() != nil:
		return "prompt: " + bodyText(row.GetUserPrompt().GetSuccess().GetBody())
	case row.GetActivity().GetResponse() != nil:
		return "response: " + row.GetActivity().GetResponse().GetSuccess().GetProse().GetProse().GetSource().GetMarkdown()
	case row.GetTurnEnded() != nil:
		return "ended: " + arm(row.GetTurnEnded(), "outcome")
	}
	return arm(row, "row")
}

// heldSays is one held item in words.
func heldSays(item *frontendv1.FeedHeldItem) string {
	prompt := item.GetPrompt()
	if prompt == nil {
		return arm(item, "item")
	}
	why := []string{arm(prompt, "classification")}
	if hold := arm(prompt, "hold"); hold != "" {
		why = append(why, hold)
	}
	return bodyText(prompt.GetBody()) + " (" + strings.Join(why, ", ") + ")"
}

// bodyText is a prompt's drawn text.
func bodyText(body *frontendv1.FeedUserPromptBody) string {
	var out []string
	for _, block := range body.GetBlocks() {
		out = append(out, block.GetText().GetProse().GetSource().GetMarkdown())
	}
	return strings.Join(out, "\n")
}

// status is a status in words: the arm its `status` oneof holds, and the arm
// of that one's own `substatus` under it, for a status that has steps.
func status(m proto.Message) string {
	set, ok := protoarm.Set(m.ProtoReflect(), "status")
	if !ok {
		return ""
	}
	under := m.ProtoReflect().Get(set).Message()
	if under.Descriptor().Oneofs().ByName("substatus") == nil {
		return string(set.Name())
	}
	if step, ok := protoarm.Name(under, "substatus"); ok {
		return string(set.Name()) + "." + string(step)
	}
	return string(set.Name())
}

// arm is the name of the arm M's oneof ONEOF holds, "" when none is set.
func arm(m proto.Message, oneof protoreflect.Name) string {
	name, _ := protoarm.Name(m.ProtoReflect(), oneof)
	return string(name)
}
