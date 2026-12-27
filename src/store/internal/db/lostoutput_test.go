package db

import (
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"

	"google.golang.org/protobuf/proto"
)

// ---- a shell run's true ending keeps the output its LOST terminal carried ----

// partialText is output of which 7 earlier bytes were not kept.
func partialText(stdout string) *conversationv1.AgentBashOutput {
	return &conversationv1.AgentBashOutput{Form: &conversationv1.AgentBashOutput_Text{Text: &conversationv1.AgentBashOutputText{
		Stdout: stdout,
		Extent: &conversationv1.AgentBashOutputText_Partial{Partial: &conversationv1.AgentBashOutputPartial{BytesOmitted: 7}},
	}}}
}

// wholeText is output its reader cut nothing of.
func wholeText(stdout string) *conversationv1.AgentBashOutput {
	return &conversationv1.AgentBashOutput{Form: &conversationv1.AgentBashOutput_Text{Text: &conversationv1.AgentBashOutputText{
		Stdout: stdout,
		Extent: &conversationv1.AgentBashOutputText_Whole{Whole: &conversationv1.AgentBashOutputWhole{}},
	}}}
}

// textOfUnknownExtent is output nobody can say is everything.
func textOfUnknownExtent(stdout string) *conversationv1.AgentBashOutput {
	return &conversationv1.AgentBashOutput{Form: &conversationv1.AgentBashOutput_Text{Text: &conversationv1.AgentBashOutputText{Stdout: stdout}}}
}

func notObserved() *conversationv1.AgentBashOutput {
	return &conversationv1.AgentBashOutput{Form: &conversationv1.AgentBashOutput_NotObserved{
		NotObserved: &conversationv1.AgentBashOutputNotObserved{},
	}}
}

// lostWith is a LOST terminal carrying OUTPUT.
func lostWith(output *conversationv1.AgentBashOutput) *conversationv1.AgentBash {
	return bashInterrupted(&conversationv1.AgentBashInterrupted{
		Output: output, Cause: &conversationv1.AgentBashInterrupted_Lost{Lost: lostArm()},
	})
}

// stoppedWith is a person's stop carrying OUTPUT.
func stoppedWith(output *conversationv1.AgentBashOutput) *conversationv1.AgentBash {
	return bashInterrupted(&conversationv1.AgentBashInterrupted{
		Output: output, Cause: &conversationv1.AgentBashInterrupted_ByUser{ByUser: &conversationv1.AgentBashInterruptedByUser{}},
	})
}

// completedWith is a notified end carrying OUTPUT.
func completedWith(output *conversationv1.AgentBashOutput) *conversationv1.AgentBash {
	return &conversationv1.AgentBash{Result: &conversationv1.AgentBash_Success{Success: &conversationv1.AgentBashSuccess{
		Outcome: &conversationv1.AgentBashSuccess_Completed{Completed: &conversationv1.AgentBashCompleted{Output: output}},
	}}}
}

func TestAnEndingThatSawNoOutputKeepsTheLostTerminals(t *testing.T) {
	terminal := func(writeID string, frame *conversationv1.AgentBash) *storev1.StoreEntry {
		return bashEntry(writeID, "bash:r:terminal", "r", frame)
	}
	tests := []struct {
		name   string
		first  *storev1.StoreEntry
		ending *storev1.StoreEntry
		want   *conversationv1.AgentBash
	}{
		{name: "a notified end over the sidecar's LOST",
			first:  onFilePlane(terminal("f1", lostWith(partialText("said\n")))),
			ending: onFilePlane(terminal("f2", completedWith(notObserved()))),
			want:   completedWith(partialText("said\n"))},
		{name: "the shim's stop over the sidecar's LOST",
			first:  onFilePlane(terminal("f1", lostWith(partialText("said\n")))),
			ending: terminal("s1", stoppedWith(notObserved())),
			want:   stoppedWith(partialText("said\n"))},
		{name: "a notified end cannot say that what LOST held whole is everything",
			first:  onFilePlane(terminal("f1", lostWith(wholeText("said\n")))),
			ending: onFilePlane(terminal("f2", completedWith(notObserved()))),
			want:   completedWith(textOfUnknownExtent("said\n"))},
		{name: "a stop cannot say that what LOST held whole is everything",
			first:  onFilePlane(terminal("f1", lostWith(wholeText("said\n")))),
			ending: terminal("s1", stoppedWith(notObserved())),
			want:   stoppedWith(textOfUnknownExtent("said\n"))},
		{name: "an ending with output of its own",
			first:  onFilePlane(terminal("f1", lostWith(partialText("said\n")))),
			ending: onFilePlane(terminal("f2", completedWith(partialText("said\nand more\n")))),
			want:   completedWith(partialText("said\nand more\n"))},
		{name: "a LOST terminal that saw none either",
			first:  onFilePlane(terminal("f1", lostWith(notObserved()))),
			ending: onFilePlane(terminal("f2", completedWith(notObserved()))),
			want:   completedWith(notObserved())},
		{name: "an ending on evidence is no LOST one",
			first:  onFilePlane(terminal("f1", completedWith(partialText("said\n")))),
			ending: onFilePlane(terminal("f2", completedWith(notObserved()))),
			want:   completedWith(notObserved())},
		{name: "the run's tail row is no LOST terminal",
			first:  onFilePlane(terminal("f1", bashTail("said\n"))),
			ending: onFilePlane(terminal("f2", completedWith(notObserved()))),
			want:   completedWith(notObserved())},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			writeOK(t, d, tc.first)

			// Act
			result := writeOK(t, d, tc.ending)

			// Assert: the row, the run's own row and its watchers say the same.
			if got := storedEntry(t, d, "bash:r:terminal").GetAgentUpdate().GetBash().GetFrame(); !proto.Equal(got, tc.want) {
				t.Errorf("stored terminal = %v, want %v", got, tc.want)
			}
			recorded := &conversationv1.AgentBash{}
			if err := proto.Unmarshal(scalar[[]byte](t, d, `SELECT terminal FROM detached_work WHERE origin_unit = 'r'`), recorded); err != nil {
				t.Fatalf("decode the run's recorded terminal: %v", err)
			}
			if !proto.Equal(recorded, tc.want) {
				t.Errorf("detached_work.terminal = %v, want %v", recorded, tc.want)
			}
			if len(result.BashRows) != 1 || !proto.Equal(result.BashRows[0].Row.GetFrame(), tc.want) {
				t.Errorf("watcher rows = %v, want the one ending %v", result.BashRows, tc.want)
			}
		})
	}
}

func TestAnUnreadableLostTerminalRefusesTheEndingThatWouldDropItsOutput(t *testing.T) {
	// Arrange: the stored LOST terminal's bytes decode as no entry.
	d, s := newStore(t)
	writeOK(t, d, onFilePlane(bashEntry("f1", "bash:r:terminal", "r", lostWith(partialText("said\n")))))
	if _, err := d.sql.Exec(`UPDATE entry SET frame = x'ff' WHERE upsert_key = 'bash:r:terminal'`); err != nil {
		t.Fatalf("damage the stored terminal: %v", err)
	}

	// Act
	_, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive,
		batch(onFilePlane(bashEntry("f2", "bash:r:terminal", "r", completedWith(notObserved())))), nil)

	// Assert
	if err == nil {
		t.Fatal("the ending landed over a LOST terminal nobody could read")
	}
	if got := scalar[string](t, d, `SELECT write_id FROM entry WHERE upsert_key = 'bash:r:terminal'`); got != "f1" {
		t.Fatalf("stored write_id = %q, want the terminal left as it was", got)
	}
	s.assertOnlyError(t, `the stored frame of row "bash:r:terminal" cannot be decoded`)
}
