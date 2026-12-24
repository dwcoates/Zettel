package wsm

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestSidebarViewDefaultsWhenUnset(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	got, err := s.SidebarView(context.Background())

	// Assert
	if err != nil {
		t.Fatalf("SidebarView: %v", err)
	}
	if got != DefaultSidebarView {
		t.Fatalf("view = %+v, want the default %+v", got, DefaultSidebarView)
	}
}

func TestSidebarViewWritesAreReadBack(t *testing.T) {
	tests := []struct {
		name  string
		write func(*store) error
		want  SidebarView
	}{
		{
			name:  "folding the band keeps the other folds",
			write: func(s *store) error { return s.SetMergedSectionFolded(context.Background(), true) },
			want:  SidebarView{MergedFolded: true},
		},
		{
			name: "a second write keeps the first",
			write: func(s *store) error {
				if err := s.SetBacklogFolded(context.Background(), true); err != nil {
					return err
				}
				return s.SetMergedSectionFolded(context.Background(), true)
			},
			want: SidebarView{MergedFolded: true, BacklogFolded: true},
		},
		{
			name:  "showing the backlog keeps the folds",
			write: func(s *store) error { return s.SetShownSection(context.Background(), ShowsBacklog) },
			want:  SidebarView{Shown: ShowsBacklog},
		},
		{
			name:  "showing recently merged",
			write: func(s *store) error { return s.SetShownSection(context.Background(), ShowsRecentlyMerged) },
			want:  SidebarView{Shown: ShowsRecentlyMerged},
		},
		{
			name: "showing open again replaces the shown section",
			write: func(s *store) error {
				if err := s.SetShownSection(context.Background(), ShowsBacklog); err != nil {
					return err
				}
				return s.SetShownSection(context.Background(), ShowsOpen)
			},
			want: SidebarView{},
		},
		{
			name:  "folding the backlog keeps the band",
			write: func(s *store) error { return s.SetBacklogFolded(context.Background(), true) },
			want:  SidebarView{BacklogFolded: true},
		},
		{
			name:  "folding the open section keeps the band and the backlog",
			write: func(s *store) error { return s.SetOpenSectionFolded(context.Background(), true) },
			want:  SidebarView{OpenFolded: true},
		},
		{
			name: "unfolding the open section again replaces its fold",
			write: func(s *store) error {
				if err := s.SetOpenSectionFolded(context.Background(), true); err != nil {
					return err
				}
				return s.SetOpenSectionFolded(context.Background(), false)
			},
			want: SidebarView{},
		},
		{
			name: "unfolding the backlog again replaces its fold",
			write: func(s *store) error {
				if err := s.SetBacklogFolded(context.Background(), true); err != nil {
					return err
				}
				return s.SetBacklogFolded(context.Background(), false)
			},
			want: SidebarView{},
		},
		{
			name: "sizing two bands at once keeps the folds",
			write: func(s *store) error {
				if err := s.SetBacklogFolded(context.Background(), true); err != nil {
					return err
				}
				return s.SetSectionHeights(context.Background(), []SectionHeightChange{
					{Section: BandMerged, Height: SizedHeight(4)},
					{Section: BandBacklog, Height: SizedHeight(0)},
				})
			},
			want: SidebarView{BacklogFolded: true, MergedHeight: SizedHeight(4), BacklogHeight: SizedHeight(0)},
		},
		{
			name: "sizing the recently merged section before anything else mints the view",
			write: func(s *store) error {
				return s.SetSectionHeights(context.Background(), []SectionHeightChange{{Section: BandMerged, Height: SizedHeight(12)}})
			},
			want: SidebarView{MergedHeight: SizedHeight(12)},
		},
		{
			name: "fitting a sized section again replaces its height and keeps the others",
			write: func(s *store) error {
				if err := s.SetSectionHeights(context.Background(), []SectionHeightChange{
					{Section: BandMerged, Height: SizedHeight(2)},
					{Section: BandBacklog, Height: SizedHeight(3)},
				}); err != nil {
					return err
				}
				return s.SetSectionHeights(context.Background(), []SectionHeightChange{{Section: BandMerged, Height: FittedHeight()}})
			},
			want: SidebarView{BacklogHeight: SizedHeight(3)},
		},
		{
			name: "unfolding the band again replaces the fold",
			write: func(s *store) error {
				if err := s.SetMergedSectionFolded(context.Background(), true); err != nil {
					return err
				}
				return s.SetMergedSectionFolded(context.Background(), false)
			},
			want: SidebarView{MergedFolded: false},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)

			// Act
			err := tt.write(s)

			// Assert
			if err != nil {
				t.Fatalf("write: %v", err)
			}
			got, err := s.SidebarView(context.Background())
			if err != nil || got != tt.want {
				t.Fatalf("SidebarView = %+v, %v; want %+v", got, err, tt.want)
			}
			if rows := scalar[int](t, s, `SELECT count(*) FROM sidebar_view`); rows != 1 {
				t.Fatalf("sidebar_view rows = %d, want the one singleton", rows)
			}
		})
	}
}

func TestSidebarViewSurvivesAReopen(t *testing.T) {
	tests := []struct {
		name string
		fold func(context.Context, DB) error
		want SidebarView
	}{
		{name: "the backlog", fold: func(ctx context.Context, s DB) error { return s.SetBacklogFolded(ctx, true) },
			want: SidebarView{BacklogFolded: true}},
		{name: "the open section", fold: func(ctx context.Context, s DB) error { return s.SetOpenSectionFolded(ctx, true) },
			want: SidebarView{OpenFolded: true}},
		{name: "the recently merged band", fold: func(ctx context.Context, s DB) error { return s.SetMergedSectionFolded(ctx, true) },
			want: SidebarView{MergedFolded: true}},
		{name: "the backlog and the open section together", fold: func(ctx context.Context, s DB) error {
			return errors.Join(s.SetBacklogFolded(ctx, true), s.SetOpenSectionFolded(ctx, true))
		}, want: SidebarView{BacklogFolded: true, OpenFolded: true}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "wsm.db")
			first, err := Open(context.Background(), path, WithUnsyncedWrites())
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			if err := tc.fold(context.Background(), first); err != nil {
				t.Fatalf("fold: %v", err)
			}
			if err := first.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}

			// Act
			second, err := Open(context.Background(), path, WithUnsyncedWrites())
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			defer second.Close()
			view, err := second.SidebarView(context.Background())

			// Assert: every section but the folded one is expanded.
			if err != nil || view != tc.want {
				t.Fatalf("view after reopen = %+v, %v; want %+v", view, err, tc.want)
			}
		})
	}
}

// TestTheMigrationAddsTheSidebarView pins the layout-23 step.
func TestTheMigrationAddsTheSidebarView(t *testing.T) {
	// Arrange
	path := layout3Fixture(t)

	// Act
	handle, err := openForward(t, path)
	if err != nil {
		t.Fatalf("Open on a layout-3 database: %v", err)
	}
	defer handle.Close()

	// Assert
	s := handle.(*store)
	if got := scalar[int](t, s, `SELECT count(*) FROM pragma_table_info('tasks') WHERE name = 'folded'`); got != 1 {
		t.Fatalf("tasks.folded columns after the migration = %d, want 1", got)
	}
	if got := scalar[int](t, s, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'sidebar_view'`); got != 1 {
		t.Fatalf("sidebar_view tables after the migration = %d, want 1", got)
	}
}

func TestTheDefaultViewExpandsTheBacklog(t *testing.T) {
	// Arrange, Act, Assert
	if DefaultSidebarView.BacklogFolded {
		t.Fatalf("DefaultSidebarView = %+v, want the backlog expanded", DefaultSidebarView)
	}
}

// TestTheMigrationAddsTheHiddenWorkspaces pins the layout-32 step.
func TestTheMigrationAddsTheHiddenWorkspaces(t *testing.T) {
	// Arrange
	path := layout3Fixture(t)

	// Act
	handle, err := openForward(t, path)
	if err != nil {
		t.Fatalf("Open on a layout-3 database: %v", err)
	}
	defer handle.Close()

	// Assert
	s := handle.(*store)
	for _, column := range []struct{ table, name string }{{"workspaces", "backlogged"}, {"sidebar_view", "backlog_section_folded"}} {
		if got := scalar[int](t, s, `SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, column.table, column.name); got != 1 {
			t.Fatalf("%s.%s columns after the migration = %d, want 1", column.table, column.name, got)
		}
	}
}

func TestTheDefaultViewExpandsTheOpenSection(t *testing.T) {
	// Arrange, Act, Assert
	if DefaultSidebarView.OpenFolded {
		t.Fatalf("DefaultSidebarView = %+v, want the open section expanded", DefaultSidebarView)
	}
}

// TestTheMigrationAddsTheOpenSectionFold pins the layout-46 step.
func TestTheMigrationAddsTheOpenSectionFold(t *testing.T) {
	// Arrange
	path := layout3Fixture(t)

	// Act
	handle, err := openForward(t, path)
	if err != nil {
		t.Fatalf("Open on a layout-3 database: %v", err)
	}
	defer handle.Close()

	// Assert
	s := handle.(*store)
	if got := scalar[int](t, s, `SELECT count(*) FROM pragma_table_info('sidebar_view') WHERE name = 'open_folded'`); got != 1 {
		t.Fatalf("sidebar_view.open_folded columns after the migration = %d, want 1", got)
	}
	view, err := s.SidebarView(context.Background())
	if err != nil {
		t.Fatalf("SidebarView after the migration: %v", err)
	}
	if view.OpenFolded {
		t.Fatalf("SidebarView after the migration = %+v, want the open section expanded", view)
	}
}

// foldedBeforeShowsRows is a view someone had already changed.
var foldedBeforeShowsRows = commonCarry.rows("a view before the shows column", 75, func(_ *testing.T, write rowWriter) {
	write(`INSERT INTO sidebar_view (id, merged_folded, grouping, hidden_folded, open_folded) VALUES (1, 1, 'repository', 1, 1)`)
})

// TestAMigratedViewKeepsItsFoldsWhenTheShowsColumnLands pins that the
// layout-76 step leaves a view someone had already changed as it stood.
func TestAMigratedViewKeepsItsFoldsWhenTheShowsColumnLands(t *testing.T) {
	// Act
	view, err := foldedBeforeShowsRows.open(t).SidebarView(context.Background())

	// Assert
	want := SidebarView{MergedFolded: true, BacklogFolded: true, OpenFolded: true}
	if err != nil || view != want {
		t.Fatalf("SidebarView after the migration = %+v, %v; want %+v", view, err, want)
	}
}

// foldedBeforeMergeQueueRows is a view someone had already changed.
var foldedBeforeMergeQueueRows = orderCarry.rows("a view before the Merge Queue fold", 96, func(_ *testing.T, write rowWriter) {
	write(`INSERT INTO sidebar_view (id, merged_folded, grouping, hidden_folded, open_folded) VALUES (1, 1, 'repository', 1, 0)`)
})

// TestTheMigrationAddsTheMergeQueueSectionFold pins the layout-97 step: a
// view someone had already changed keeps its folds. The column it adds is
// read by nothing since the Merge Queue section was retired.
func TestTheMigrationAddsTheMergeQueueSectionFold(t *testing.T) {
	// Act
	view, err := foldedBeforeMergeQueueRows.open(t).SidebarView(context.Background())

	// Assert
	want := SidebarView{MergedFolded: true, BacklogFolded: true}
	if err != nil || view != want {
		t.Fatalf("SidebarView after the migration = %+v, %v; want %+v", view, err, want)
	}
}

func TestSidebarViewRefusesAStoredHeightOutOfRange(t *testing.T) {
	tests := []struct {
		name  string
		lines int64
	}{{"negative", -1}, {"beyond uint32", 1 << 33}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			if err := s.SetSectionHeights(context.Background(), []SectionHeightChange{{Section: BandBacklog, Height: SizedHeight(1)}}); err != nil {
				t.Fatalf("SetSectionHeights: %v", err)
			}
			if _, err := s.db().Exec(`UPDATE sidebar_view SET backlog_section_lines = ? WHERE id = 1`, tt.lines); err != nil {
				t.Fatalf("corrupt the height: %v", err)
			}

			// Act
			_, err := s.SidebarView(context.Background())

			// Assert
			if err == nil {
				t.Fatalf("SidebarView read a height of %d lines without error", tt.lines)
			}
		})
	}
}

func TestSetSectionHeightsRefusesNoChange(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("SetSectionHeights handed no change did not panic")
		}
	}()

	// Act
	_ = s.SetSectionHeights(context.Background(), nil)
}

func TestSetSectionHeightsRefusesAnUnknownSection(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("SetSectionHeights handed an unknown section did not panic")
		}
	}()

	// Act
	_ = s.SetSectionHeights(context.Background(), []SectionHeightChange{{Section: "open_lines", Height: SizedHeight(1)}})
}

func TestSectionHeightFieldsNamesEachSectionsHeight(t *testing.T) {
	// Arrange
	changes := []SectionHeightChange{
		{Section: BandMerged, Height: SizedHeight(3)},
		{Section: BandBacklog, Height: FittedHeight()},
	}

	// Act
	got := SectionHeightFields(changes)

	// Assert
	if len(got) != 2 || got["merged_lines"] != uint32(3) || got["backlog_section_lines"] != "fitted" {
		t.Fatalf("fields = %v, want the merged section's 3 lines and backlogged fitted", got)
	}
}

func TestAStoredShownSectionNamingNoSectionIsRefused(t *testing.T) {
	// Act
	_, err := shownSectionOf("chats")

	// Assert
	if err == nil || !strings.Contains(err.Error(), `"chats"`) {
		t.Fatalf("shownSectionOf = %v, want an error naming the stored value", err)
	}
}

func TestAShownSectionNoStoreWritesPanicsOnItsColumn(t *testing.T) {
	// Arrange
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("column returned, want a panic for a section no store writes")
		}
	}()

	// Act
	_ = ShownSection(99).column()
}
