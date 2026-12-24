package kernelevent

import (
	"testing"

	"golang.org/x/sys/unix"
)

func TestEventsOfNamesWhatEachRecordReports(t *testing.T) {
	const file, dir, dropped = 1, 2, 3
	cases := []struct {
		name string
		rec  inotifyRecord
		// want is the Names of each registration reported.
		want map[int32]bool
		// ended is whether the file's registration is the kernel's no more.
		ended bool
	}{
		{name: "a plain write moves no name", rec: inotifyRecord{wd: file, mask: unix.IN_MODIFY}, want: map[int32]bool{file: false}},
		{name: "a file opened for writing closed, which ends its lock", rec: inotifyRecord{wd: file, mask: unix.IN_CLOSE_WRITE}, want: map[int32]bool{file: false}},
		{name: "a file whose times were set", rec: inotifyRecord{wd: file, mask: unix.IN_ATTRIB}, want: map[int32]bool{file: true}},
		{name: "a file renamed", rec: inotifyRecord{wd: file, mask: unix.IN_MOVE_SELF}, want: map[int32]bool{file: true}},
		{name: "an entry made in a directory", rec: inotifyRecord{wd: dir, mask: unix.IN_CREATE}, want: map[int32]bool{dir: true}},
		{name: "reports dropped may be of anything", rec: inotifyRecord{wd: -1, mask: unix.IN_Q_OVERFLOW}, want: map[int32]bool{file: true, dir: true}},
		{name: "a watch the kernel ended", rec: inotifyRecord{wd: file, mask: unix.IN_IGNORED}, want: map[int32]bool{file: true}, ended: true},
		{name: "a report from before its watch was dropped", rec: inotifyRecord{wd: dropped, mask: unix.IN_MODIFY}, want: map[int32]bool{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			w := &Watch{fd: -1, regs: map[int32]*Registration{file: {wd: file, adds: 1}, dir: {wd: dir, dir: true, adds: 1}}}

			// Act
			events, err := w.eventsOf([]report{tc.rec})

			// Assert
			if err != nil {
				t.Fatalf("eventsOf = %v", err)
			}
			if len(events) != len(tc.want) {
				t.Fatalf("eventsOf = %v, want %v", events, tc.want)
			}
			for _, ev := range events {
				if names, ok := tc.want[ev.Reg.wd]; !ok || names != ev.Names {
					t.Fatalf("eventsOf reported watch %d with Names %v, want %v", ev.Reg.wd, ev.Names, tc.want)
				}
			}
			if _, held := w.regs[file]; held == tc.ended {
				t.Fatalf("the file's registration is held: %v, want %v", held, !tc.ended)
			}
		})
	}
}
