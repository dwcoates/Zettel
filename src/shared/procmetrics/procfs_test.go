package procmetrics

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A /proc fixture: the reader parses files, so a tree of them is the whole
// kernel it needs.

const fixtureBoot = 1_700_000_000

// fixtureProc is one process's files in a fixture tree.
type fixtureProc struct {
	pid     int
	stat    string
	status  string
	io      string
	cmdline string
	exe     string // "" for none: a kernel thread, or a hidden executable
	fds     int
}

// liveStat is a running process's stat: ppid 1, utime 150 and stime 50
// ticks, its reaped children's cutime 30 and cstime 20, started 300 ticks
// after boot.
const liveStat = "42 (node) S 1 42 42 0 -1 4194304 0 0 0 0 150 50 30 20 20 0 7 0 300 0 0"

const liveStatus = "Name:\tnode\nThreads:\t7\nVmRSS:\t  2048 kB\nRssAnon:\t  1024 kB\nVmSwap:\t   512 kB\n"

const liveIO = "rchar: 9\nwchar: 9\nread_bytes: 4096\nwrite_bytes: 8192\n"

func newFixture(t *testing.T, procs ...fixtureProc) procfs {
	t.Helper()
	root := t.TempDir()
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(root, "stat"), "cpu  1 2 3 4\nbtime "+strconv.Itoa(fixtureBoot)+"\nprocesses 9\n")
	write(filepath.Join(root, "meminfo"), "MemTotal:  16384 kB\nMemFree:  1024 kB\nMemAvailable: 8192 kB\nBuffers:  256 kB\nCached:  4096 kB\nActive:  2048 kB\nInactive:  3072 kB\n")
	write(filepath.Join(root, "sys", "fs", "file-nr"), "9216\t16\t65536\n")
	write(filepath.Join(root, "uptime"), "11.50 40.00\n")
	write(filepath.Join(root, "self"), "") // a non-numeric entry, which is no process
	for _, p := range procs {
		dir := filepath.Join(root, strconv.Itoa(p.pid))
		write(filepath.Join(dir, "stat"), p.stat)
		write(filepath.Join(dir, "status"), p.status)
		write(filepath.Join(dir, "io"), p.io)
		write(filepath.Join(dir, "cmdline"), p.cmdline)
		if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
			t.Fatal(err)
		}
		for i := range p.fds {
			write(filepath.Join(dir, "fd", strconv.Itoa(i)), "")
		}
		if p.exe != "" {
			if err := os.Symlink(p.exe, filepath.Join(dir, "exe")); err != nil {
				t.Fatal(err)
			}
		}
	}
	return newProcfs(root)
}

func liveProc() fixtureProc {
	return fixtureProc{pid: 42, stat: liveStat, status: liveStatus, io: liveIO,
		cmdline: "node\x00main.js\x00--listen\x00/s/ws.sock\x00", exe: "/usr/bin/node", fds: 3}
}

func TestProcfsListsEveryNumericEntry(t *testing.T) {
	// Arrange
	p := newFixture(t, liveProc(), fixtureProc{pid: 7, stat: liveStat})

	// Act
	pids, err := p.PIDs()

	// Assert
	if err != nil || len(pids) != 2 || !(pids[0] == 7 && pids[1] == 42 || pids[0] == 42 && pids[1] == 7) {
		t.Fatalf("PIDs = (%v, %v), want 7 and 42", pids, err)
	}
}

func TestProcfsListingAMissingTreeIsAnError(t *testing.T) {
	// Act
	_, err := newProcfs(filepath.Join(t.TempDir(), "absent")).PIDs()

	// Assert
	if err == nil || errors.Is(err, ErrGone) {
		t.Fatalf("PIDs = %v, want an error that is not ErrGone", err)
	}
}

func TestProcfsIdentity(t *testing.T) {
	tests := []struct {
		name     string
		proc     fixtureProc
		wantName string
	}{
		{name: "the executable's base name names the process", proc: liveProc(), wantName: "node"},
		{
			name:     "a long executable name is whole, unlike stat's command",
			proc:     fixtureProc{pid: 42, stat: strings.Replace(liveStat, "(node)", "(shim-claude-sid)", 1), exe: "/home/u/zettel-home/bin/shim-claude-sidecar"},
			wantName: "shim-claude-sidecar",
		},
		{
			name:     "a replaced executable is named without the deleted mark",
			proc:     fixtureProc{pid: 42, stat: liveStat, exe: "/usr/bin/shim-store (deleted)"},
			wantName: "shim-store",
		},
		{
			name:     "with no executable the command names the process",
			proc:     fixtureProc{pid: 42, stat: strings.Replace(liveStat, "(node)", "(systemd)", 1)},
			wantName: "systemd",
		},
		{
			name:     "a command holding parentheses and spaces is read whole",
			proc:     fixtureProc{pid: 42, stat: strings.Replace(liveStat, "(node)", "(a) b (c)", 1)},
			wantName: "a) b (c",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			p := newFixture(t, tt.proc)

			// Act
			id, err := p.Identity(42)

			// Assert
			want := Identity{PID: 42, PPID: 1, Name: tt.wantName, StartUnixMicros: fixtureBoot*1e6 + 3e6}
			if err != nil || id != want {
				t.Fatalf("Identity = (%+v, %v), want %+v", id, err, want)
			}
		})
	}
}

func TestProcfsAwakeAgeIsTheUptimeSinceTheStart(t *testing.T) {
	// Arrange: started 3s after a boot 11.5s ago.
	p := newFixture(t, liveProc())
	before := time.Now()

	// Act
	age, readAt, err := p.AwakeAge(42)

	// Assert
	if err != nil || age != 8500*time.Millisecond {
		t.Fatalf("AwakeAge = (%v, %v), want 8.5s", age, err)
	}
	if readAt.Before(before) || readAt.After(time.Now()) {
		t.Fatalf("read at %v, want an instant of the call", readAt)
	}
}

func TestProcfsAwakeAgeRefusesAnUptimeItCannotRead(t *testing.T) {
	tests := []struct {
		name   string
		uptime string // "" for no file
	}{{"no uptime", ""}, {"a malformed uptime", "soon\n"}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			p := newFixture(t, liveProc())
			path := filepath.Join(p.tree.Root(), "uptime")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if tt.uptime != "" {
				if err := os.WriteFile(path, []byte(tt.uptime), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			// Act
			_, _, err := p.AwakeAge(42)

			// Assert
			if err == nil || errors.Is(err, ErrGone) {
				t.Fatalf("AwakeAge = %v, want an error that is not ErrGone", err)
			}
		})
	}
}

func TestProcfsUsage(t *testing.T) {
	// Arrange
	p := newFixture(t, liveProc())

	// Act
	u, err := p.Usage(42)

	// Assert
	want := Usage{CPUSeconds: 2, ChildCPUSeconds: 0.5, ResidentBytes: 2048 << 10, FootprintBytes: 1536 << 10, DiskReadBytes: 4096, DiskWriteBytes: 8192, Threads: 7}
	if err != nil || u != want {
		t.Fatalf("Usage = (%+v, %v), want %+v", u, err, want)
	}
}

func TestProcfsOpenFDs(t *testing.T) {
	// Arrange
	p := newFixture(t, liveProc())

	// Act
	fds, err := p.OpenFDs(42)
	_, goneErr := p.OpenFDs(43)

	// Assert
	if err != nil || fds != 3 {
		t.Fatalf("OpenFDs = (%d, %v), want 3", fds, err)
	}
	if !errors.Is(goneErr, ErrGone) {
		t.Fatalf("OpenFDs of a process that does not exist = %v, want ErrGone", goneErr)
	}
}

func TestProcfsReadsAZombiesFinalCPU(t *testing.T) {
	// Arrange: a zombie's status has no memory lines left.
	p := newFixture(t, fixtureProc{pid: 42, stat: strings.Replace(liveStat, ") S ", ") Z ", 1), status: "Name:\tnode\nThreads:\t1\n"})

	// Act
	id, idErr := p.Identity(42)
	u, err := p.Usage(42)

	// Assert
	if idErr != nil || !id.Exited || id.PPID != 1 {
		t.Fatalf("Identity = (%+v, %v), want an exited process with its parent", id, idErr)
	}
	if want := (Usage{CPUSeconds: 2, ChildCPUSeconds: 0.5}); err != nil || u != want {
		t.Fatalf("Usage = (%+v, %v), want only its CPU, %+v", u, err, want)
	}
}

func TestProcfsAnswersGoneForAProcessThatDoesNotExist(t *testing.T) {
	// Arrange
	p := newFixture(t)

	// Act
	_, identityErr := p.Identity(42)
	_, usageErr := p.Usage(42)
	_, argsErr := p.Args(42)
	_, _, ageErr := p.AwakeAge(42)

	// Assert
	if !errors.Is(identityErr, ErrGone) || !errors.Is(usageErr, ErrGone) || !errors.Is(argsErr, ErrGone) || !errors.Is(ageErr, ErrGone) {
		t.Fatalf("Identity = %v, Usage = %v, Args = %v, AwakeAge = %v, want ErrGone from all four", identityErr, usageErr, argsErr, ageErr)
	}
}

func TestProcfsRefusesMalformedFiles(t *testing.T) {
	tests := []struct {
		name string
		proc fixtureProc
		read func(procfs) error
		want string
	}{
		{
			name: "a stat with no command",
			proc: fixtureProc{pid: 42, stat: "42 node S 1"},
			read: func(p procfs) error { _, err := p.Identity(42); return err },
			want: "no command name",
		},
		{
			name: "a stat cut short",
			proc: fixtureProc{pid: 42, stat: "42 (node) S 1 42"},
			read: func(p procfs) error { _, err := p.Identity(42); return err },
			want: "has no field 22",
		},
		{
			name: "a stat cut short of its start",
			proc: fixtureProc{pid: 42, stat: "42 (node) S 1 42"},
			read: func(p procfs) error { _, _, err := p.AwakeAge(42); return err },
			want: "has no field 22",
		},
		{
			name: "a stat field that is no number",
			proc: fixtureProc{pid: 42, stat: strings.Replace(liveStat, " 150 ", " x ", 1)},
			read: func(p procfs) error { _, err := p.Usage(42); return err },
			want: "stat field 14",
		},
		{
			name: "a status with no resident size",
			proc: fixtureProc{pid: 42, stat: liveStat, status: "Threads:\t7\n", io: liveIO},
			read: func(p procfs) error { _, err := p.Usage(42); return err },
			want: "no VmRSS field",
		},
		{
			name: "an io with no bytes written",
			proc: fixtureProc{pid: 42, stat: liveStat, status: liveStatus, io: "read_bytes: 1\n"},
			read: func(p procfs) error { _, err := p.Usage(42); return err },
			want: "names no write_bytes",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			p := newFixture(t, tt.proc)

			// Act
			err := tt.read(p)

			// Assert
			if err == nil || errors.Is(err, ErrGone) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("read = %v, want an error naming %q", err, tt.want)
			}
		})
	}
}

func TestProcfsIdentityRefusesAHostStatWithNoBootTime(t *testing.T) {
	// Arrange
	p := newFixture(t, liveProc())
	if err := os.WriteFile(filepath.Join(p.tree.Root(), "stat"), []byte("cpu 1 2 3 4\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := p.Identity(42)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "no btime") {
		t.Fatalf("Identity = %v, want the missing btime named", err)
	}
}

func TestProcfsArgs(t *testing.T) {
	tests := []struct {
		name    string
		cmdline string
		want    []string
	}{
		{name: "argv split on its NULs", cmdline: "node\x00main.js\x00--listen\x00/s/ws.sock\x00", want: []string{"node", "main.js", "--listen", "/s/ws.sock"}},
		{name: "an empty argument kept", cmdline: "a\x00\x00b\x00", want: []string{"a", "", "b"}},
		{name: "a kernel thread has no argv", cmdline: "", want: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			p := newFixture(t, fixtureProc{pid: 42, stat: liveStat, cmdline: tt.cmdline})

			// Act
			args, err := p.Args(42)

			// Assert
			if err != nil || !reflect.DeepEqual(args, tt.want) {
				t.Fatalf("Args = (%q, %v), want %q", args, err, tt.want)
			}
		})
	}
}

func TestProcfsMemory(t *testing.T) {
	// Arrange
	p := newFixture(t)

	// Act
	states, total, err := p.Memory()

	// Assert
	want := map[string]uint64{"free": 1024 << 10, "active": 2048 << 10, "inactive": 3072 << 10, "buffers": 256 << 10, "cached": 4096 << 10}
	if err != nil || total != 16384<<10 || !reflect.DeepEqual(states, want) {
		t.Fatalf("Memory = (%v, %d, %v), want %v and %d", states, total, err, want, 16384<<10)
	}
}

func TestProcfsMemoryRefusesAMeminfoMissingAState(t *testing.T) {
	// Arrange
	p := newFixture(t)
	if err := os.WriteFile(filepath.Join(p.tree.Root(), "meminfo"), []byte("MemTotal: 1 kB\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, _, err := p.Memory()

	// Assert
	if err == nil || !strings.Contains(err.Error(), "meminfo") {
		t.Fatalf("Memory = %v, want a meminfo error", err)
	}
}

func TestProcfsOpenFiles(t *testing.T) {
	// Arrange
	p := newFixture(t)

	// Act
	open, limit, err := p.OpenFiles()

	// Assert
	if err != nil || open != 9200 || limit != 65536 {
		t.Fatalf("OpenFiles = (%d, %d, %v), want 9200 of 65536", open, limit, err)
	}
}

func TestProcfsOpenFilesRefusesAFileItCannotRead(t *testing.T) {
	for name, content := range map[string]string{
		"two fields":   "9216 0\n",
		"not a number": "9216 0 many\n",
		"empty":        "",
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			p := newFixture(t)
			if err := os.WriteFile(filepath.Join(p.tree.Root(), "sys", "fs", "file-nr"), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}

			// Act
			_, _, err := p.OpenFiles()

			// Assert
			if err == nil || !strings.Contains(err.Error(), "file-nr") {
				t.Fatalf("OpenFiles = %v, want an error naming file-nr", err)
			}
		})
	}
}

func TestProcfsOpenFilesMissingIsAnError(t *testing.T) {
	// Arrange
	p := newProcfs(t.TempDir())

	// Act
	_, _, err := p.OpenFiles()

	// Assert
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("OpenFiles = %v, want the missing file", err)
	}
}
