package db

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
)

// ---- fixtures ----

// openMarkFile opens the store on a FILE these tests close, copy and open again.
func openMarkFile(t *testing.T, path string) *DB {
	t.Helper()
	_, log := newSink(t)
	d, err := OpenWithOptions(path, log, Options{Now: func() int64 { return testNow }, unsynced: true})
	if err != nil {
		t.Fatalf("OpenWithOptions: %v", err)
	}
	return d
}

// closeMarkFile closes D, so its file holds everything it wrote.
func closeMarkFile(t *testing.T, d *DB) {
	t.Helper()
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// markNow is the mark of BOOK at the newest write D holds: what a watch that
// has been sent everything would hold.
func markNow(t *testing.T, d *DB, book string) *storev1.StoreWriteMark {
	t.Helper()
	mark, err := d.WriteMark(ctx(), book, scalar[uint64](t, d, newestWriteSQL))
	if err != nil {
		t.Fatalf("WriteMark: %v", err)
	}
	return mark
}

// resumed is what a watch of BOOK resumed by MARK is sent before it goes live.
func resumed(t *testing.T, d *DB, book string, mark *storev1.StoreWriteMark) []LineWritten {
	t.Helper()
	opened, err := d.OpenPage(ctx(), book, Resume(mark))
	if err != nil {
		t.Fatalf("OpenPage: %v", err)
	}
	lines, err := d.LinesSince(ctx(), book, opened.PinSeq)
	if err != nil {
		t.Fatalf("LinesSince: %v", err)
	}
	return lines
}

// promptLine writes a file-plane prompt, the kind of row a re-read may retire.
// It says WRITEID, because the store takes a second write of KEY for an update
// only when its content differs.
func promptLine(t *testing.T, d *DB, writeID, key string) string {
	t.Helper()
	item := promptItem("agent-1")
	item.GetAgentPrompt().Said = &conversationv1.UserSaid{Content: &conversationv1.UserContent{Blocks: []*conversationv1.UserContentBlock{{
		Block: &conversationv1.UserContentBlock_Text{Text: &conversationv1.TextBlock{Text: writeID}},
	}}}}
	result := healBatch(t, d, 100, 1, []*storev1.StoreEntry{filePageEntry(writeID, key, "agent-1", item, 1)})
	return result.Lines[0].Line.GetAt().GetValue()
}

// ---- what a resume is owed ----

func TestAResumeIsSentEveryWriteMadeWhileNoWatchStood(t *testing.T) {
	// Each case writes the book, takes the mark of a watch that saw it all,
	// writes on with no watch standing, and names the frames the resumed watch
	// is owed, "-" before a retirement's pointer.
	tests := []struct {
		name  string
		since func(t *testing.T, d *DB, oldest string) []string
	}{
		{name: "nothing", since: func(*testing.T, *DB, string) []string { return nil }},
		{name: "a line updated", since: func(t *testing.T, d *DB, oldest string) []string {
			promptLine(t, d, "w-first-again", "prompt:first")
			return []string{oldest}
		}},
		{name: "a line updated twice is sent once", since: func(t *testing.T, d *DB, oldest string) []string {
			promptLine(t, d, "w-first-again", "prompt:first")
			promptLine(t, d, "w-first-thrice", "prompt:first")
			return []string{oldest}
		}},
		{name: "a line retired", since: func(t *testing.T, d *DB, oldest string) []string {
			healBatch(t, d, 200, 2, nil, retirement("prompt:first", 2))
			return []string{"-" + oldest}
		}},
		{name: "a line written", since: func(t *testing.T, d *DB, _ string) []string {
			return []string{seedBook(t, d, "agent-1", 1)[0].GetValue()}
		}},
		{name: "a line of another book", since: func(t *testing.T, d *DB, _ string) []string {
			seedBook(t, d, "agent-2", 1)
			return nil
		}},
		{name: "a line updated and one written, in first-insert order", since: func(t *testing.T, d *DB, oldest string) []string {
			written := seedBook(t, d, "agent-1", 1)[0].GetValue()
			promptLine(t, d, "w-first-again", "prompt:first")
			return []string{oldest, written}
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange: the oldest line sits far below the newest page.
			d, _ := newStore(t)
			oldest := promptLine(t, d, "w-first", "prompt:first")
			seedBook(t, d, "agent-1", PageSize+5)
			mark := markNow(t, d, "agent-1")
			want := test.since(t, d, oldest)

			// Act
			lines := resumed(t, d, "agent-1", mark)

			// Assert
			var got []string
			for _, line := range lines {
				at := line.Line.GetAt().GetValue()
				if line.Retired {
					at = "-" + at
				}
				got = append(got, at)
			}
			if !slicesEqual(got, want) {
				t.Fatalf("the resumed watch is sent %v, want %v", got, want)
			}
		})
	}
}

func TestAResumeServesNoLinesOnItsPageAndNamesTheNewest(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	mark := markNow(t, d, "agent-1")
	pointers := seedBook(t, d, "agent-1", 2)

	// Act
	opened, err := d.OpenPage(ctx(), "agent-1", Resume(mark))

	// Assert
	if err != nil {
		t.Fatalf("OpenPage: %v", err)
	}
	if len(opened.Page.GetLines()) != 0 || opened.Page.GetFloor() == nil {
		t.Fatalf("page = %v, want no lines at the floor", opened.Page)
	}
	if opened.Newest.GetValue() != pointers[1].GetValue() {
		t.Fatalf("newest = %v, want %q", opened.Newest, pointers[1].GetValue())
	}
}

func TestAVouchedResumeOfABookNothingWasWrittenToPinsAtTheMark(t *testing.T) {
	// Arrange: the watch was opened, and cut, before the book's first row.
	d, _ := newStore(t)
	seedBook(t, d, "agent-1", 1)
	mark := markNow(t, d, "agent-later")

	// Act
	opened, err := d.OpenPage(ctx(), "agent-later", Resume(mark).Vouched())

	// Assert
	if err != nil {
		t.Fatalf("OpenPage: %v", err)
	}
	if want := scalar[uint64](t, d, newestWriteSQL); opened.PinSeq != want {
		t.Fatalf("PinSeq = %d, want the mark's own write %d", opened.PinSeq, want)
	}
}

func TestAMarkOfADatabaseWithNoWriteIsOwedEverythingWrittenSince(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	mark := markNow(t, d, "agent-1")
	seedBook(t, d, "agent-1", 2)

	// Act
	lines := resumed(t, d, "agent-1", mark)

	// Assert
	if len(lines) != 2 {
		t.Fatalf("lines = %d, want both written since", len(lines))
	}
}

// ---- a catch-up that states a mark ----

func TestACatchUpSinceAMarkServesItsPageAndReachesBackToTheMark(t *testing.T) {
	// Arrange: a caller told of everything up to the second line. Then the first
	// is updated and a third written, both before the open, and a fourth after.
	d, _ := newStore(t)
	first := promptLine(t, d, "w-first", "prompt:first")
	known := seedBook(t, d, "agent-1", 1)[0]
	mark := markNow(t, d, "agent-1")
	promptLine(t, d, "w-first-again", "prompt:first")
	third := seedBook(t, d, "agent-1", 1)[0].GetValue()

	// Act
	opened, err := d.OpenPage(ctx(), "agent-1", CatchUpSince(known, mark))
	if err != nil {
		t.Fatalf("OpenPage: %v", err)
	}
	fourth := seedBook(t, d, "agent-1", 1)[0].GetValue()
	lines, err := d.LinesSince(ctx(), "agent-1", opened.ReplayFrom)
	if err != nil {
		t.Fatalf("LinesSince: %v", err)
	}

	// Assert: the page is the catch-up's own, and the replay parts at the open.
	if got := opened.Page.GetLines(); len(got) != 1 || got[0].GetAt().GetValue() != third {
		t.Fatalf("page = %v, want only the line first written since, %q", got, third)
	}
	var held, news []string
	for _, line := range lines {
		if line.Position <= opened.RestatedThrough {
			held = append(held, line.Line.GetAt().GetValue())
		} else {
			news = append(news, line.Line.GetAt().GetValue())
		}
	}
	if !slicesEqual(held, []string{first, third}) || !slicesEqual(news, []string{fourth}) {
		t.Fatalf("held at the open = %v, written after = %v; want %v and %v", held, news, []string{first, third}, []string{fourth})
	}
}

func TestOnlyACatchUpSinceAMarkReachesBackPastItsPin(t *testing.T) {
	tests := []struct {
		name    string
		opening func(known *storev1.StoreItemPointer, mark *storev1.StoreWriteMark) Opening
	}{
		{name: "a repaint", opening: func(*storev1.StoreItemPointer, *storev1.StoreWriteMark) Opening { return Repaint() }},
		{name: "a catch-up", opening: func(known *storev1.StoreItemPointer, _ *storev1.StoreWriteMark) Opening { return CatchUp(known) }},
		{name: "a tail-only", opening: func(*storev1.StoreItemPointer, *storev1.StoreWriteMark) Opening { return TailOnly() }},
		{name: "a resume", opening: func(_ *storev1.StoreItemPointer, mark *storev1.StoreWriteMark) Opening { return Resume(mark) }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			known := seedBook(t, d, "agent-1", 1)[0]
			mark := markNow(t, d, "agent-1")
			seedBook(t, d, "agent-1", 1)

			// Act
			opened, err := d.OpenPage(ctx(), "agent-1", test.opening(known, mark))

			// Assert
			if err != nil {
				t.Fatalf("OpenPage: %v", err)
			}
			if opened.PinSeq == 0 || opened.ReplayFrom != opened.PinSeq || opened.RestatedThrough != 0 {
				t.Fatalf("pin %d, replay from %d, restated through %d; want a replay from the pin that restates nothing",
					opened.PinSeq, opened.ReplayFrom, opened.RestatedThrough)
			}
		})
	}
}

func TestACatchUpSinceAMarkIsRefusedByTheFieldAtFault(t *testing.T) {
	tests := []struct {
		name      string
		opening   func(t *testing.T, d *DB) Opening
		want      error
		wantField string
	}{
		{name: "another book's mark", opening: func(t *testing.T, d *DB) Opening {
			return CatchUpSince(seedBook(t, d, "agent-1", 1)[0], markNow(t, d, "agent-2"))
		}, want: ErrStaleWriteMark, wantField: "updated_since"},
		{name: "a mark this store never minted", opening: func(t *testing.T, d *DB) Opening {
			return CatchUpSince(seedBook(t, d, "agent-1", 1)[0], &storev1.StoreWriteMark{Value: "m"})
		}, want: ErrInvalid, wantField: "updated_since"},
		{name: "a pointer that names no line", opening: func(t *testing.T, d *DB) Opening {
			return CatchUpSince(encodePointer(99), markNow(t, d, "agent-1"))
		}, want: ErrStalePointer, wantField: "known_through"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			seedBook(t, d, "agent-1", 1)
			seedBook(t, d, "agent-2", 1)
			opening := test.opening(t, d)

			// Act
			_, err := d.OpenPage(ctx(), "agent-1", opening)

			// Assert
			if !errors.Is(err, test.want) || RefusalField(err) != test.wantField {
				t.Fatalf("OpenPage error = %v (field %q), want %v naming %s", err, RefusalField(err), test.want, test.wantField)
			}
		})
	}
}

func TestAWrittenLineAndItsReplayNameOneRow(t *testing.T) {
	// Arrange: a watch parts what the book held from what is new by the row, so
	// a live line, a retirement and a replayed one all have to name theirs.
	d, _ := newStore(t)
	seedBook(t, d, "agent-1", 1)
	mark := markNow(t, d, "agent-1")

	// Act
	written := healBatch(t, d, 100, 1, []*storev1.StoreEntry{filePageEntry("w-p", "prompt:p", "agent-1", promptItem("agent-1"), 1)})
	retired := healBatch(t, d, 200, 2, nil, retirement("prompt:p", 2))
	replayed := resumed(t, d, "agent-1", mark)

	// Assert
	want := scalar[int64](t, d, newestRowSQL)
	if len(written.Lines) != 1 || len(retired.Lines) != 1 || len(replayed) != 1 {
		t.Fatalf("lines = %d written, %d retired, %d replayed; want one each", len(written.Lines), len(retired.Lines), len(replayed))
	}
	if written.Lines[0].Position != want || retired.Lines[0].Position != want || replayed[0].Position != want {
		t.Fatalf("rows = %d written, %d retired, %d replayed; want %d",
			written.Lines[0].Position, retired.Lines[0].Position, replayed[0].Position, want)
	}
}

// ---- which marks a database resumes from ----

func TestAMarkOutlivesTheStoreProcessThatMintedIt(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "store.db")
	before := openMarkFile(t, path)
	updated := promptLine(t, before, "w-first", "prompt:first")
	removed := promptLine(t, before, "w-second", "prompt:second")
	seedBook(t, before, "agent-1", 2)
	mark := markNow(t, before, "agent-1")
	closeMarkFile(t, before)
	after := openMarkFile(t, path)
	defer closeMarkFile(t, after)
	promptLine(t, after, "w-first-again", "prompt:first")
	healBatch(t, after, 200, 2, nil, retirement("prompt:second", 2))

	// Act
	lines := resumed(t, after, "agent-1", mark)

	// Assert
	if len(lines) != 2 || lines[0].Line.GetAt().GetValue() != updated || lines[1].Line.GetAt().GetValue() != removed {
		t.Fatalf("lines = %v, want %q updated since and %q retired since", lines, updated, removed)
	}
	if lines[0].Retired || !lines[1].Retired {
		t.Fatalf("retired = %v, %v; want the second alone", lines[0].Retired, lines[1].Retired)
	}
}

func TestAMarkThisDatabaseCannotAccountForIsStale(t *testing.T) {
	tests := []struct {
		name string
		// arrange returns the database asked and the mark it is asked by.
		arrange func(t *testing.T) (*DB, *storev1.StoreWriteMark)
	}{
		{name: "another book's", arrange: func(t *testing.T) (*DB, *storev1.StoreWriteMark) {
			d, _ := newStore(t)
			seedBook(t, d, "agent-1", 1)
			seedBook(t, d, "agent-2", 1)
			return d, markNow(t, d, "agent-2")
		}},
		{name: "past the newest write", arrange: func(t *testing.T) (*DB, *storev1.StoreWriteMark) {
			d, _ := newStore(t)
			seedBook(t, d, "agent-1", 1)
			mark, err := d.WriteMark(ctx(), "agent-1", 99)
			if err != nil {
				t.Fatalf("WriteMark: %v", err)
			}
			return d, mark
		}},
		{name: "of a replaced database, one that has since grown past it and restarted", arrange: func(t *testing.T) (*DB, *storev1.StoreWriteMark) {
			replaced, _ := newStore(t)
			seedBook(t, replaced, "agent-1", 1)
			mark := markNow(t, replaced, "agent-1")
			path := filepath.Join(t.TempDir(), "store.db")
			grown := openMarkFile(t, path)
			seedBook(t, grown, "agent-1", 5)
			closeMarkFile(t, grown)
			d := openMarkFile(t, path)
			t.Cleanup(func() { closeMarkFile(t, d) })
			return d, mark
		}},
		{name: "of writes a restored copy never held, though it has since grown past them", arrange: func(t *testing.T) (*DB, *storev1.StoreWriteMark) {
			dir := t.TempDir()
			original, copied := filepath.Join(dir, "store.db"), filepath.Join(dir, "copy.db")
			d := openMarkFile(t, original)
			seedBook(t, d, "agent-1", 1)
			closeMarkFile(t, d)
			held, err := os.ReadFile(original)
			if err != nil {
				t.Fatalf("reading the database: %v", err)
			}
			if err := os.WriteFile(copied, held, 0o600); err != nil {
				t.Fatalf("copying the database: %v", err)
			}
			d = openMarkFile(t, original)
			seedBook(t, d, "agent-1", 2)
			mark := markNow(t, d, "agent-1")
			closeMarkFile(t, d)
			restored := openMarkFile(t, copied)
			t.Cleanup(func() { closeMarkFile(t, restored) })
			seedBook(t, restored, "agent-1", 5)
			return restored, mark
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, mark := test.arrange(t)

			// Act
			_, err := d.OpenPage(ctx(), "agent-1", Resume(mark))

			// Assert
			if !errors.Is(err, ErrStaleWriteMark) {
				t.Fatalf("OpenPage error = %v, want ErrStaleWriteMark", err)
			}
			if RefusalSite(err) != SiteStaleWriteMark || RefusalField(err) != "written_through" {
				t.Fatalf("site = %q field = %q, want %q naming written_through", RefusalSite(err), RefusalField(err), SiteStaleWriteMark)
			}
		})
	}
}

func TestAStaleMarkIsTracedAndNeverAnError(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	seedBook(t, d, "agent-1", 1)
	seedBook(t, d, "agent-2", 1)

	// Act
	_, err := d.OpenPage(ctx(), "agent-1", Resume(markNow(t, d, "agent-2")))

	// Assert
	if err == nil {
		t.Fatal("OpenPage = nil, want a refusal")
	}
	s.assertTracedRefusal(t, "minted for another book")
}

func TestAMarkThisStoreNeverMintedIsInvalid(t *testing.T) {
	life, witness := strings.Repeat("a", markDigits), strings.Repeat("b", markDigits)
	tests := []struct {
		name  string
		value string
	}{
		{name: "empty", value: ""},
		{name: "an item pointer", value: pointerPrefix + "3"},
		{name: "no ordinal", value: writeMarkPrefix + life + "-" + witness},
		{name: "a short life", value: writeMarkPrefix + "a-" + witness + "-3"},
		{name: "a short witness", value: writeMarkPrefix + life + "-b-3"},
		{name: "an ordinal that is no number", value: writeMarkPrefix + life + "-" + witness + "-!"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			seedBook(t, d, "agent-1", 1)

			// Act
			_, err := d.OpenPage(ctx(), "agent-1", Resume(&storev1.StoreWriteMark{Value: test.value}))

			// Assert
			if !errors.Is(err, ErrInvalid) || RefusalField(err) != "written_through" {
				t.Fatalf("OpenPage error = %v (field %q), want ErrInvalid naming written_through", err, RefusalField(err))
			}
		})
	}
}

// ---- the database failing ----

func TestAMarkIsNotMintedWhenTheDatabaseCannotBeRead(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	if err := d.read.current().Close(); err != nil {
		t.Fatalf("closing the read pool: %v", err)
	}

	// Act
	mark, err := d.WriteMark(ctx(), "agent-1", 1)

	// Assert
	if mark != nil || !errors.Is(err, ErrStorage) {
		t.Fatalf("WriteMark = %v, %v; want no mark and ErrStorage", mark, err)
	}
	s.assertLogged(t, "error", "reading the database's first entry")
}

func TestALifeDoesNotBeginOnADatabaseThatCannotBeRead(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	life := d.marks.id
	if err := d.sql.Close(); err != nil {
		t.Fatalf("closing the write handle: %v", err)
	}

	// Act
	err := d.beginMarkLife(ctx())

	// Assert
	if !errors.Is(err, ErrStorage) || d.marks.id != life {
		t.Fatalf("beginMarkLife = %v with life %q, want ErrStorage and the life left as %q", err, d.marks.id, life)
	}
}
