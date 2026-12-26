package proctable

import (
	"errors"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeMarked scripts a scan's kernel; argsRead counts each environment read.
type fakeMarked struct {
	pids     []int
	listErr  error
	records  map[int]procRecord
	recErr   map[int]error
	args     map[int][]byte
	argsErr  map[int]error
	cpu      map[int][2]float64
	cpuErr   map[int]error
	argsRead map[int]int
}

func (f *fakeMarked) scanner() *Marked {
	f.argsRead = map[int]int{}
	return &Marked{Name: "MARK", UID: 501, Now: time.Now, k: markedKernel{
		listPids: func() ([]int, error) { return f.pids, f.listErr },
		record: func(pid int) (procRecord, error) {
			if err := f.recErr[pid]; err != nil {
				return procRecord{}, err
			}
			r, ok := f.records[pid]
			if !ok {
				return procRecord{}, syscall.ESRCH
			}
			return r, nil
		},
		args: procargs2Args(func(pid int) ([]byte, error) {
			f.argsRead[pid]++
			if err := f.argsErr[pid]; err != nil {
				return nil, err
			}
			return f.args[pid], nil
		}),
		rusage: func(pid int) (float64, float64, error) {
			if err := f.cpuErr[pid]; err != nil {
				return 0, 0, err
			}
			c := f.cpu[pid]
			return c[0], c[1], nil
		},
	}}
}

func TestMarkedScanAnswersThisUsersMarkedProcessesAndTheirCPU(t *testing.T) {
	// Arrange
	start := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	f := &fakeMarked{
		pids: []int{0, 10, 11, 12, 13, 14, 15, 16},
		records: map[int]procRecord{
			10: {Ppid: 1, UID: 501, Start: start},
			11: {Ppid: 10, UID: 501, Start: start},
			12: {Ppid: 10, UID: 0, Start: start},
			14: {Ppid: 10, UID: 501, Start: start},
			15: {Ppid: 10, UID: 501, Start: start},
			16: {Ppid: 10, UID: 501, Start: start},
		},
		recErr: map[int]error{13: syscall.EPERM},
		args: map[int][]byte{
			10: procArgsBuf(1, "/bin/sh", "sh", "MARK=7"),
			11: procArgsBuf(1, "/bin/sh", "sh", "MARKED=1"),
			12: procArgsBuf(1, "/bin/sh", "sh", "MARK=7"),
			15: procArgsBuf(1, "/bin/sh", "sh", "MARK=7"),
			16: procArgsBuf(1, "/bin/sh", "sh", "MARK="),
		},
		argsErr: map[int]error{14: syscall.EIO},
		cpu:     map[int][2]float64{10: {1.5, 2}, 16: {0.25, 0}},
		cpuErr:  map[int]error{15: syscall.ESRCH},
	}

	// Act
	got, err := f.scanner().Scan()

	// Assert: 0 skipped, 11 named another variable, 12 another user's, 13
	// unreadable, 14 mid-exec, 15 gone before its CPU was read.
	if err != nil {
		t.Fatal(err)
	}
	want := []Usage{
		{Pid: 10, Ppid: 1, Start: start, Mark: "7", Program: "sh", Own: 1.5, Children: 2},
		{Pid: 16, Ppid: 10, Start: start, Mark: "", Program: "sh", Own: 0.25},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Scan() =\n%+v\nwant\n%+v", got, want)
	}
}

func TestMarkedScanReadsAParentsCPUBeforeItsChilds(t *testing.T) {
	// Arrange: the kernel lists the child first, and the parent reaps it the
	// moment the scan has read either one's CPU.
	start := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	f := &fakeMarked{
		pids: []int{20, 10},
		records: map[int]procRecord{
			10: {Ppid: 1, UID: 501, Start: start},
			20: {Ppid: 10, UID: 501, Start: start.Add(time.Second)},
		},
		args: map[int][]byte{
			10: procArgsBuf(1, "/bin/sh", "sh", "MARK=7"),
			20: procArgsBuf(1, "/bin/sh", "sh", "MARK=7"),
		},
		cpu:    map[int][2]float64{10: {1, 0}, 20: {2, 0}},
		cpuErr: map[int]error{},
	}
	m := f.scanner()
	read := m.k.rusage
	m.k.rusage = func(pid int) (float64, float64, error) {
		own, children, err := read(pid)
		f.cpu[10], f.cpuErr[20] = [2]float64{1, 2}, syscall.ESRCH
		return own, children, err
	}

	// Act
	got, err := m.Scan()

	// Assert: the child's 2 seconds are not answered under both.
	want := []Usage{{Pid: 10, Ppid: 1, Start: start, Mark: "7", Program: "sh", Own: 1}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Scan() = %+v, %v; want %+v", got, err, want)
	}
}

func TestMarkedScanAnswersEachProcessesMarkValueFromItsOneRead(t *testing.T) {
	// Arrange: two trees carry the mark with different values.
	start := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	f := &fakeMarked{
		pids:    []int{10, 20},
		records: map[int]procRecord{10: {UID: 501, Start: start}, 20: {UID: 501, Start: start}},
		args: map[int][]byte{
			10: procArgsBuf(1, "/bin/sh", "sh", "MARK=run1/unitA"),
			20: procArgsBuf(1, "/bin/sh", "sh", "MARK=run1/unitB"),
		},
		cpu: map[int][2]float64{10: {1, 0}, 20: {2, 0}},
	}
	m := f.scanner()
	if _, err := m.Scan(); err != nil {
		t.Fatal(err)
	}

	// Act: the second scan answers the values it remembered.
	got, err := m.Scan()

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	marks := map[int]string{}
	for _, u := range got {
		marks[u.Pid] = u.Mark
	}
	if want := map[int]string{10: "run1/unitA", 20: "run1/unitB"}; !reflect.DeepEqual(marks, want) {
		t.Fatalf("marks = %v, want %v", marks, want)
	}
	if f.argsRead[10] != 1 || f.argsRead[20] != 1 {
		t.Fatalf("environments read %v; want each once", f.argsRead)
	}
}

func TestMarkedScanNamesEachProcessesProgramByItsArgvZero(t *testing.T) {
	start := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		args []byte
		want string
	}{
		{"a path names its base", procArgsBuf(1, "/tmp/bin/zettel", "/tmp/bin/zettel", "MARK=u"), "zettel"},
		{"a bare name is itself", procArgsBuf(1, "/bin/sh", "sh", "MARK=u"), "sh"},
		{"an empty argv names none", procArgsBuf(0, "/bin/sh", "MARK=u"), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := &fakeMarked{
				pids:    []int{10},
				records: map[int]procRecord{10: {UID: 501, Start: start}},
				args:    map[int][]byte{10: tc.args},
				cpu:     map[int][2]float64{10: {1, 0}},
			}

			// Act
			got, err := f.scanner().Scan()

			// Assert
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 1 || got[0].Program != tc.want || got[0].Mark != "u" {
				t.Fatalf("Scan() = %+v; want one process of program %q marked u", got, tc.want)
			}
		})
	}
}

func TestMarkedScanReadsAProcessesEnvironmentOnce(t *testing.T) {
	// Arrange
	start := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	f := &fakeMarked{
		pids:    []int{10},
		records: map[int]procRecord{10: {UID: 501, Start: start}},
		args:    map[int][]byte{10: procArgsBuf(1, "/bin/sh", "sh", "MARK=1")},
		cpu:     map[int][2]float64{10: {1, 0}},
	}
	m := f.scanner()

	// Act
	for range 3 {
		if _, err := m.Scan(); err != nil {
			t.Fatal(err)
		}
	}

	// Assert
	if f.argsRead[10] != 1 {
		t.Fatalf("the environment was read %d times; want once", f.argsRead[10])
	}
}

func TestMarkedScanReadsAgainAProcessThatReusedAPid(t *testing.T) {
	// Arrange: pid 10 is marked, then a new process takes its pid unmarked.
	f := &fakeMarked{
		pids:    []int{10},
		records: map[int]procRecord{10: {UID: 501, Start: time.Unix(100, 0)}},
		args:    map[int][]byte{10: procArgsBuf(1, "/bin/sh", "sh", "MARK=1")},
		cpu:     map[int][2]float64{10: {1, 0}},
	}
	m := f.scanner()
	if got, err := m.Scan(); err != nil || len(got) != 1 {
		t.Fatalf("first Scan() = %v, %v; want pid 10", got, err)
	}
	f.records[10] = procRecord{UID: 501, Start: time.Unix(200, 0)}
	f.args[10] = procArgsBuf(1, "/bin/sh", "sh", "OTHER=1")

	// Act
	got, err := m.Scan()

	// Assert
	if err != nil || len(got) != 0 {
		t.Fatalf("Scan() = %v, %v; want the new, unmarked process skipped", got, err)
	}
}

func TestMarkedScanReadsAgainAnEnvironmentThatWasUnreadable(t *testing.T) {
	// Arrange: mid-exec on the first scan, readable on the second.
	start := time.Unix(100, 0)
	f := &fakeMarked{
		pids:    []int{10},
		records: map[int]procRecord{10: {UID: 501, Start: start}},
		argsErr: map[int]error{10: syscall.EIO},
		cpu:     map[int][2]float64{10: {1, 0}},
	}
	m := f.scanner()
	if _, err := m.Scan(); err != nil {
		t.Fatal(err)
	}
	f.argsErr = nil
	f.args = map[int][]byte{10: procArgsBuf(1, "/bin/sh", "sh", "MARK=1")}

	// Act
	got, err := m.Scan()

	// Assert
	if err != nil || len(got) != 1 || f.argsRead[10] != 2 {
		t.Fatalf("Scan() = %v, %v after %d reads; want pid 10 marked on the second read", got, err, f.argsRead[10])
	}
}

func TestMarkedScanFailures(t *testing.T) {
	boom := errors.New("boom")
	marked := map[int][]byte{7: procArgsBuf(1, "/bin/sh", "sh", "MARK=1")}
	mine := map[int]procRecord{7: {UID: 501}}
	cases := []struct {
		name string
		f    *fakeMarked
		want string
	}{
		{name: "the pid list fails", f: &fakeMarked{listErr: boom}, want: "list the processes: boom"},
		{name: "a record fails", f: &fakeMarked{pids: []int{7}, recErr: map[int]error{7: boom}}, want: "read pid 7's record: boom"},
		{name: "an environment fails", f: &fakeMarked{pids: []int{7}, records: mine, argsErr: map[int]error{7: boom}}, want: "read pid 7's environment: sysctl kern.procargs2: boom"},
		{name: "an environment is malformed", f: &fakeMarked{pids: []int{7}, records: mine, args: map[int][]byte{7: {1}}}, want: "read pid 7's environment: kern.procargs2: 1 bytes"},
		{name: "a CPU read fails", f: &fakeMarked{pids: []int{7}, records: mine, args: marked, cpuErr: map[int]error{7: boom}}, want: "read pid 7's CPU: boom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err := tc.f.scanner().Scan()

			// Assert
			if err == nil || got != nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Scan() = %v, %v; want error %q and nothing scanned", got, err, tc.want)
			}
		})
	}
}

func TestMarkedScanKeepsAnUnmarkedAnswerOnlyOnceAProcessHasSettled(t *testing.T) {
	// Arrange: a process first seen between its fork and its exec shows its
	// parent's environment, then its own.
	start := time.Unix(100, 0)
	tests := []struct {
		name string
		// age is how old the process is at the first scan.
		age       time.Duration
		wantFound int
		wantReads int
	}{
		{name: "a young process is read again and found", age: time.Millisecond, wantFound: 1, wantReads: 2},
		{name: "one just short of settled is too", age: markSettle - time.Nanosecond, wantFound: 1, wantReads: 2},
		{name: "a settled process's answer stands", age: markSettle, wantFound: 0, wantReads: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeMarked{
				pids:    []int{10},
				records: map[int]procRecord{10: {UID: 501, Start: start}},
				args:    map[int][]byte{10: procArgsBuf(1, "/bin/testrun", "testrun", "OTHER=1")},
				cpu:     map[int][2]float64{10: {1, 0}},
			}
			m := f.scanner()
			m.Now = func() time.Time { return start.Add(tc.age) }
			if got, err := m.Scan(); err != nil || len(got) != 0 {
				t.Fatalf("first Scan() = %v, %v; want nothing marked yet", got, err)
			}
			f.args[10] = procArgsBuf(1, "/bin/sh", "sh", "MARK=1")

			// Act
			got, err := m.Scan()

			// Assert
			if err != nil || len(got) != tc.wantFound || f.argsRead[10] != tc.wantReads {
				t.Fatalf("Scan() = %v, %v after %d reads; want %d found after %d", got, err, f.argsRead[10], tc.wantFound, tc.wantReads)
			}
		})
	}
}

func TestMarkedScanAnswersEachMarkedProcessesTag(t *testing.T) {
	start := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name    string
		tagName string
		env     []string
		want    string
	}{
		{name: "the tag beside the mark", tagName: "TAG", env: []string{"MARK=7", "TAG=7/a"}, want: "7/a"},
		{name: "the tag before the mark", tagName: "TAG", env: []string{"TAG=7/a", "MARK=7"}, want: "7/a"},
		{name: "a marked process with no tag", tagName: "TAG", env: []string{"MARK=7"}},
		{name: "a scan that names no tag", env: []string{"MARK=7", "TAG=7/a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			f := &fakeMarked{
				pids:    []int{10},
				records: map[int]procRecord{10: {UID: 501, Start: start}},
				args:    map[int][]byte{10: procArgsBuf(1, "/bin/sh", append([]string{"sh"}, tc.env...)...)},
				cpu:     map[int][2]float64{10: {1, 0}},
			}
			m := f.scanner()
			m.TagName = tc.tagName

			// Act: the second scan answers what the first remembered.
			for range 2 {
				got, err := m.Scan()

				// Assert
				if err != nil || len(got) != 1 || got[0].Mark != "7" || got[0].Tag != tc.want {
					t.Fatalf("Scan() = %+v, %v; want one process marked 7 and tagged %q", got, err, tc.want)
				}
			}
		})
	}
}
