package procmetrics

import (
	"context"
	"errors"
	"math"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/logging/clock/clocktest"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// fakeReader is a scripted kernel: identities, argvs and usages, any of
// which a test can change between scrapes or make fail.
type fakeReader struct {
	mu       sync.Mutex
	ids      map[int]Identity
	argv     map[int][]string
	usage    map[int]Usage
	pidsErr  error
	usageErr map[int]error
	// fds is what each pid holds open, zero for a pid it does not name, and
	// fdsErr fails a pid's descriptor read.
	fds    map[int]int
	fdsErr map[int]error
	// identityErr fails a pid's identity read.
	identityErr map[int]error
	// order is every pid whose usage was read, in turn.
	order []int
	// onUsage runs as a pid's usage is read, before it answers: a process
	// exiting, or its pid being reused, between the listing and the read.
	onUsage map[int]func(f *fakeReader)
	// onIdentity is the same for its identity.
	onIdentity map[int]func(f *fakeReader)
	host       Host
	hostErr    error
	// platform is the kernel's rules, Darwin unless a test sets them.
	platform *Platform
}

func (f *fakeReader) Platform() Platform {
	if f.platform == nil {
		return Darwin
	}
	return *f.platform
}

func (f *fakeReader) PIDs() ([]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pidsErr != nil {
		return nil, f.pidsErr
	}
	out := make([]int, 0, len(f.ids))
	for pid := range f.ids {
		out = append(out, pid)
	}
	slices.Sort(out)
	return out, nil
}

func (f *fakeReader) Identity(pid int) (Identity, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if hook := f.onIdentity[pid]; hook != nil {
		hook(f)
	}
	if err := f.identityErr[pid]; err != nil {
		return Identity{}, err
	}
	id, ok := f.ids[pid]
	if !ok {
		return Identity{}, ErrGone
	}
	return id, nil
}

func (f *fakeReader) Args(pid int) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.argv[pid]
	if !ok {
		return nil, ErrGone
	}
	return a, nil
}

func (f *fakeReader) Usage(pid int) (Usage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, pid)
	if hook := f.onUsage[pid]; hook != nil {
		hook(f)
	}
	if err := f.usageErr[pid]; err != nil {
		return Usage{}, err
	}
	u, ok := f.usage[pid]
	if !ok {
		return Usage{}, ErrGone
	}
	return u, nil
}

func (f *fakeReader) OpenFDs(pid int) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fds[pid], f.fdsErr[pid]
}

func (f *fakeReader) Host(string) (Host, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.host, f.hostErr
}

func (f *fakeReader) setUsage(pid int, u Usage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.usage[pid] = u
}

func (f *fakeReader) addProcess(id Identity, u Usage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids[id.PID] = id
	f.usage[id.PID] = u
}

func (f *fakeReader) removeProcess(pid int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.ids, pid)
	delete(f.usage, pid)
}

// exitProcess leaves pid exited and unreaped, its usage final.
func (f *fakeReader) exitProcess(pid int, final Usage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := f.ids[pid]
	id.Exited = true
	f.ids[pid] = id
	f.usage[pid] = final
	delete(f.argv, pid)
}

// newWorld is a daemon with one shim (pid 30) running one tool (pid 40).
func newWorld() *fakeReader {
	return &fakeReader{
		ids: map[int]Identity{
			testEmacs: {PID: testEmacs, PPID: 1, Name: "Emacs", Responsible: testEmacs, StartUnixMicros: 1},
			testSelf:  {PID: testSelf, PPID: 1, Name: "zettel", Responsible: testEmacs, StartUnixMicros: 2},
			30:        {PID: 30, PPID: testSelf, Name: "node", Responsible: testEmacs, StartUnixMicros: 3},
			40:        {PID: 40, PPID: 30, Name: "claude", Responsible: testEmacs, StartUnixMicros: 4},
		},
		argv: map[int][]string{30: {"node", "main.js", "--listen", "/state/sock/ws1.sock"}},
		usage: map[int]Usage{
			testEmacs: {CPUSeconds: 1000, ResidentBytes: 500},
			testSelf:  {CPUSeconds: 10, ResidentBytes: 100, Threads: 20},
			30:        {CPUSeconds: 5, ResidentBytes: 50, DiskWriteBytes: 1000, EnergyJoules: 2},
			40:        {CPUSeconds: 7, ResidentBytes: 70},
		},
		fds:      map[int]int{testSelf: 30},
		usageErr: map[int]error{},
		host: Host{
			CPUSeconds:       map[string]float64{"user": 1, "idle": 9},
			MemoryBytes:      map[string]uint64{"wired": 4},
			MemoryTotalBytes: 16, MemoryPressure: 1, DiskFreeBytes: 3, DiskTotalBytes: 10,
			OpenFiles: 20, OpenFilesLimit: 60,
		},
	}
}

type harness struct {
	reader  *fakeReader
	log     *dlog.TestLogger
	reg     *prometheus.Registry
	battery bool
	powErr  error
	// host is the daemon's answer, standing testSelf and testEmacs.
	host *fakeHost
	// collector is the collector under test, for its Latest snapshot.
	collector *Collector
}

func newHarness(t *testing.T, reader *fakeReader) *harness {
	t.Helper()
	h := &harness{reader: reader, log: dlog.NewTestLogger(), reg: prometheus.NewRegistry()}
	h.host = &fakeHost{processes: HostProcesses{Daemon: testSelf, Emacs: testEmacs}}
	c, err := New(Deps{
		Reader: reader, Self: testService, Peer: h.host, SockDir: testSock, HolderDir: testHolders, DiskPath: "/state",
		OnBattery: func() (bool, error) { return h.battery, h.powErr },
		Log:       h.log,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h.reg.MustRegister(c)
	h.collector = c
	return h
}

// fakeHost is the daemon's answer of its own pid and the standing Emacs.
type fakeHost struct {
	processes HostProcesses
	// asked runs as the daemon is asked, before it answers.
	asked func(ctx context.Context)
}

func (f *fakeHost) Processes(ctx context.Context) HostProcesses {
	if f.asked != nil {
		f.asked(ctx)
	}
	return f.processes
}

// scrape gathers once and answers value lookups by name and label pairs.
func (h *harness) scrape(t *testing.T) func(name string, labels ...string) (float64, bool) {
	t.Helper()
	families, err := h.reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	return func(name string, labels ...string) (float64, bool) {
		for _, f := range families {
			if f.GetName() != name {
				continue
			}
			for _, m := range f.GetMetric() {
				if matches(m, labels) {
					switch {
					case m.GetCounter() != nil:
						return m.GetCounter().GetValue(), true
					default:
						return m.GetGauge().GetValue(), true
					}
				}
			}
		}
		return 0, false
	}
}

func matches(m *dto.Metric, pairs []string) bool {
	got := map[string]string{}
	for _, l := range m.GetLabel() {
		got[l.GetName()] = l.GetValue()
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		if got[pairs[i]] != pairs[i+1] {
			return false
		}
	}
	return true
}

func mustValue(t *testing.T, get func(string, ...string) (float64, bool), want float64, name string, labels ...string) {
	t.Helper()
	got, ok := get(name, labels...)
	if !ok || got != want {
		t.Fatalf("%s%v = (%v, present %v), want %v", name, labels, got, ok, want)
	}
}

// processGauges are the metrics that say what a group holds now.
var processGauges = []string{
	"zettel_process_resident_bytes", "zettel_process_footprint_bytes", "zettel_process_threads",
	"zettel_process_open_fds", "zettel_process_count",
}

// mustBeAbsent asserts that none of NAMES has a series with LABELS.
func mustBeAbsent(t *testing.T, get func(string, ...string) (float64, bool), names []string, labels ...string) {
	t.Helper()
	for _, name := range names {
		if got, ok := get(name, labels...); ok {
			t.Fatalf("%s%v = %v, want no series", name, labels, got)
		}
	}
}

func shimTools() []string { return []string{"process", ProcessShimTools, "workspace", "ws1"} }
func shim() []string      { return []string{"process", ProcessShim, "workspace", "ws1"} }

func TestTheFirstScrapeTakesTheBaselineAndCountsNothing(t *testing.T) {
	// Arrange
	h := newHarness(t, newWorld())

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 0, "zettel_process_cpu_seconds_total", "process", ProcessEmacs)
	mustValue(t, get, 0, "zettel_process_cpu_seconds_total", shim()...)
	mustValue(t, get, 500, "zettel_process_resident_bytes", "process", ProcessEmacs)
	mustValue(t, get, 70, "zettel_process_resident_bytes", shimTools()...)
	mustValue(t, get, 1, "zettel_process_count", shimTools()...)
	mustValue(t, get, 20, "zettel_process_threads", "process", ProcessDaemon)
	mustValue(t, get, 30, "zettel_process_open_fds", "process", ProcessDaemon)
}

func TestALiveProcessAddsItsGrowth(t *testing.T) {
	// Arrange
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.setUsage(30, Usage{CPUSeconds: 8, DiskWriteBytes: 1500, EnergyJoules: 2.5})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 3, "zettel_process_cpu_seconds_total", shim()...)
	mustValue(t, get, 500, "zettel_process_disk_written_bytes_total", shim()...)
	mustValue(t, get, 0.5, "zettel_process_energy_joules_total", shim()...)
}

func TestAProcessNewToItsGroupAddsAllItUsed(t *testing.T) {
	// Arrange
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 41, PPID: 30, Name: "bash", StartUnixMicros: 9}, Usage{CPUSeconds: 4, ResidentBytes: 30})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 4, "zettel_process_cpu_seconds_total", shimTools()...)
	mustValue(t, get, 100, "zettel_process_resident_bytes", shimTools()...)
	mustValue(t, get, 2, "zettel_process_count", shimTools()...)
}

func TestAProcessThatPredatesTheCollectorTakesItsBaselineWhenItJoinsAGroup(t *testing.T) {
	webContent := Identity{PID: 20, PPID: 1, Name: "com.apple.WebKit.WebContent", Responsible: testEmacs, StartUnixMicros: 5}
	tests := []struct {
		name string
		// before arranges the world before the first scrape, after before
		// the second; the third scrape measures.
		before, after func(t *testing.T, h *harness)
		group         []string
	}{
		{
			name:   "an Emacs the daemon answered only after the last sample",
			before: func(_ *testing.T, h *harness) { h.host.processes.Emacs = 0 },
			after:  func(_ *testing.T, h *harness) { h.host.processes.Emacs = testEmacs },
			group:  []string{"process", ProcessEmacs},
		},
		{
			name: "a WebKit process of an Emacs the daemon answered only after the last sample",
			before: func(_ *testing.T, h *harness) {
				h.reader.addProcess(webContent, Usage{CPUSeconds: 900})
				h.host.processes.Emacs = 0
			},
			after: func(_ *testing.T, h *harness) { h.host.processes.Emacs = testEmacs },
			group: []string{"process", ProcessWebKitWebContent},
		},
		{
			name:   "an Emacs the daemon answered again",
			before: func(*testing.T, *harness) {},
			after: func(t *testing.T, h *harness) {
				h.host.processes.Emacs = 0
				h.scrape(t)
				h.host.processes.Emacs = testEmacs
			},
			group: []string{"process", ProcessEmacs},
		},
		{
			name: "a process whose usage read failed",
			before: func(_ *testing.T, h *harness) {
				h.reader.usageErr[testEmacs] = errors.New("proc_pid_rusage: operation not permitted")
			},
			after: func(_ *testing.T, h *harness) { delete(h.reader.usageErr, testEmacs) },
			group: []string{"process", ProcessEmacs},
		},
		{
			name: "a process whose identity read failed",
			before: func(_ *testing.T, h *harness) {
				h.reader.identityErr = map[int]error{testEmacs: errors.New("proc_pidinfo: operation not permitted")}
			},
			after: func(_ *testing.T, h *harness) { h.reader.identityErr = nil },
			group: []string{"process", ProcessEmacs},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, newWorld())
			tt.before(t, h)
			h.scrape(t)
			tt.after(t, h)
			h.scrape(t)
			h.reader.setUsage(testEmacs, Usage{CPUSeconds: 1004})
			h.reader.setUsage(webContent.PID, Usage{CPUSeconds: 904})

			// Act
			get := h.scrape(t)

			// Assert: only the 4s since it joined, none of its lifetime.
			mustValue(t, get, 4, "zettel_process_cpu_seconds_total", tt.group...)
		})
	}
}

func TestAProcessMovingToAnotherGroupCarriesOnlyItsGrowth(t *testing.T) {
	// Arrange: a daemon tool (41) is adopted under the shim.
	h := newHarness(t, newWorld())
	h.reader.addProcess(Identity{PID: 41, PPID: testSelf, Name: "bash", StartUnixMicros: 9}, Usage{CPUSeconds: 50})
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 41, PPID: 30, Name: "bash", StartUnixMicros: 9}, Usage{CPUSeconds: 53})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 3, "zettel_process_cpu_seconds_total", shimTools()...)
	mustValue(t, get, 0, "zettel_process_cpu_seconds_total", "process", ProcessDaemonTools)
}

func TestAReusedPidIsANewProcess(t *testing.T) {
	// Arrange
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 40, PPID: 30, Name: "bash", StartUnixMicros: 99}, Usage{CPUSeconds: 2})

	// Act
	get := h.scrape(t)

	// Assert: the reused pid's 2s are all new, not 2-7 clamped to zero.
	mustValue(t, get, 2, "zettel_process_cpu_seconds_total", shimTools()...)
}

func TestAnExitedProcessKeepsItsGroupsCounterAndLeavesItsGauges(t *testing.T) {
	// Arrange
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.setUsage(40, Usage{CPUSeconds: 9, ResidentBytes: 70})
	h.scrape(t)
	h.reader.removeProcess(40)

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 2, "zettel_process_cpu_seconds_total", shimTools()...)
	mustValue(t, get, 0, "zettel_process_resident_bytes", shimTools()...)
	mustValue(t, get, 0, "zettel_process_count", shimTools()...)
}

func TestAChildExitingBetweenScrapesCountsThroughItsParent(t *testing.T) {
	// Arrange: the tool (40) runs and reaps a child the scrapes never see.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.setUsage(40, Usage{CPUSeconds: 7, ChildCPUSeconds: 3})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 3, "zettel_process_cpu_seconds_total", shimTools()...)
}

func TestASampledChildIsNotCountedAgainWhenItsParentReapsIt(t *testing.T) {
	// Arrange: a child (41) of the tool is sampled at 4s, runs to 5s and
	// exits, and the tool's child time grows by its whole 5s.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 41, PPID: 40, Name: "bash", StartUnixMicros: 9}, Usage{CPUSeconds: 4})
	h.scrape(t)
	h.reader.removeProcess(41)
	h.reader.setUsage(40, Usage{CPUSeconds: 7, ChildCPUSeconds: 5})

	// Act
	get := h.scrape(t)

	// Assert: the 4s counted at 41's own sample, then only its last 1s.
	mustValue(t, get, 5, "zettel_process_cpu_seconds_total", shimTools()...)
}

func TestAnExitedChildIsMeasuredItselfUntilItsReap(t *testing.T) {
	// Arrange: the child (41) is sampled at 4s, exits at 6s, and is reaped
	// only after the next scrape.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 41, PPID: 40, Name: "bash", StartUnixMicros: 9}, Usage{CPUSeconds: 4, ResidentBytes: 30})
	h.scrape(t)
	h.reader.exitProcess(41, Usage{CPUSeconds: 6, ResidentBytes: 30})
	exited := h.scrape(t)
	h.reader.removeProcess(41)
	h.reader.setUsage(40, Usage{CPUSeconds: 7, ChildCPUSeconds: 6})

	// Act
	reaped := h.scrape(t)

	// Assert: its last 2s count at once, the reap adds nothing, and an
	// exited process is in no gauge.
	mustValue(t, exited, 6, cpuSeries, shimTools()...)
	mustValue(t, exited, 1, "zettel_process_count", shimTools()...)
	mustValue(t, exited, 70, "zettel_process_resident_bytes", shimTools()...)
	mustValue(t, reaped, 6, cpuSeries, shimTools()...)
}

func TestAChildWhoseParentLeftOwesNothingToItsPidsNextHolder(t *testing.T) {
	// Arrange: the tool (40) and its sampled child (41) both leave, and pid
	// 40 is reused by a process that has reaped children of its own.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 41, PPID: 40, Name: "bash", StartUnixMicros: 9}, Usage{CPUSeconds: 4})
	h.scrape(t)
	h.reader.removeProcess(41)
	h.reader.addProcess(Identity{PID: 40, PPID: 30, Name: "bash", StartUnixMicros: 99}, Usage{CPUSeconds: 1, ChildCPUSeconds: 2})

	// Act
	get := h.scrape(t)

	// Assert: 4s for 41, then the new holder's whole 3s.
	mustValue(t, get, 7, "zettel_process_cpu_seconds_total", shimTools()...)
}

func TestTheHostAndItsPowerAreServed(t *testing.T) {
	// Arrange
	h := newHarness(t, newWorld())
	h.battery = true

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 0, "zettel_host_cpu_seconds_total", "mode", "idle")
	mustValue(t, get, 4, "zettel_host_memory_bytes", "state", "wired")
	mustValue(t, get, 16, "zettel_host_memory_total_bytes")
	mustValue(t, get, 1, "zettel_host_memory_pressure")
	mustValue(t, get, 3, "zettel_host_disk_free_bytes")
	mustValue(t, get, 10, "zettel_host_disk_total_bytes")
	mustValue(t, get, 20, "zettel_host_open_files")
	mustValue(t, get, 60, "zettel_host_open_files_limit")
	mustValue(t, get, 1, "zettel_host_on_battery")
}

func TestAPlatformThatMeasuresNoEnergyOrPressureServesNeitherSeries(t *testing.T) {
	// Arrange
	reader := newWorld()
	linux := Linux
	reader.platform = &linux
	h := newHarness(t, reader)

	// Act
	get := h.scrape(t)

	// Assert
	if _, ok := get("zettel_process_energy_joules_total", shim()...); ok {
		t.Fatal("the energy series is served on a platform that measures no energy")
	}
	if _, ok := get("zettel_host_memory_pressure"); ok {
		t.Fatal("the pressure series is served on a platform with no pressure level")
	}
	mustValue(t, get, 0, "zettel_process_cpu_seconds_total", shim()...)
	mustValue(t, get, 16, "zettel_host_memory_total_bytes")
}

func TestTheHostsCPUCountsFromTheDaemonsFirstRead(t *testing.T) {
	// Arrange: the host has run 9 idle seconds before the daemon's first read.
	reader := newWorld()
	h := newHarness(t, reader)
	h.scrape(t)
	reader.mu.Lock()
	reader.host.CPUSeconds = map[string]float64{"user": 3, "idle": 14, "system": 2}
	reader.mu.Unlock()

	// Act
	get := h.scrape(t)

	// Assert: each mode counts its growth since then, a mode first seen now
	// starting from zero.
	mustValue(t, get, 5, "zettel_host_cpu_seconds_total", "mode", "idle")
	mustValue(t, get, 2, "zettel_host_cpu_seconds_total", "mode", "user")
	mustValue(t, get, 0, "zettel_host_cpu_seconds_total", "mode", "system")
}

func errorRecords(log *dlog.TestLogger) []dlog.Record {
	var out []dlog.Record
	for _, r := range log.Records() {
		if r.Level == "error" {
			out = append(out, r)
		}
	}
	return out
}

func TestAFailedListingOmitsTheProcessesOnceAndKeepsTheHost(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.pidsErr = errors.New("proc_listallpids: operation not permitted")
	h := newHarness(t, reader)

	// Act
	h.scrape(t)
	get := h.scrape(t)

	// Assert
	if _, ok := get("zettel_process_cpu_seconds_total", "process", ProcessDaemon); ok {
		t.Fatalf("a failed listing still served process series")
	}
	mustValue(t, get, 16, "zettel_host_memory_total_bytes")
	errs := errorRecords(h.log)
	if len(errs) != 1 || errs[0].Operation != Operation || errs[0].Context["step"] != "list" ||
		!strings.Contains(errs[0].Context["error"].(string), "operation not permitted") {
		t.Fatalf("error records = %+v, want one list failure across two scrapes", errs)
	}
}

func TestARecoveredListingIsRecorded(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.pidsErr = errors.New("proc_listallpids: operation not permitted")
	h := newHarness(t, reader)
	h.scrape(t)
	reader.mu.Lock()
	reader.pidsErr = nil
	reader.mu.Unlock()

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 1, "zettel_process_count", "process", ProcessDaemon)
	var recovered bool
	for _, r := range h.log.Records() {
		if r.Level == "info" && r.Context["step"] == "list" {
			recovered = true
		}
	}
	if !recovered {
		t.Fatalf("no recovery record in %+v", h.log.Records())
	}
}

func TestAnUnknownWebKitRoleIsRecordedOnceAndItsRecoveryToo(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.ids[20] = Identity{PID: 20, PPID: 1, Name: "com.apple.WebKit.Model", Responsible: testEmacs, StartUnixMicros: 5}
	reader.usage[20] = Usage{CPUSeconds: 1}
	h := newHarness(t, reader)

	// Act
	h.scrape(t)
	get := h.scrape(t)
	reader.mu.Lock()
	delete(reader.ids, 20)
	reader.mu.Unlock()
	h.scrape(t)

	// Assert
	if _, ok := get("zettel_process_count", "process", "webkit_model"); ok {
		t.Fatalf("an unknown WebKit role became a group")
	}
	errs := errorRecords(h.log)
	if len(errs) != 1 || errs[0].Context["step"] != "webkit_role" {
		t.Fatalf("error records = %+v, want one webkit_role record across two scrapes", errs)
	}
	var recovered bool
	for _, r := range h.log.Records() {
		if r.Level == "info" && r.Context["step"] == "webkit_role" {
			recovered = true
		}
	}
	if !recovered {
		t.Fatalf("no recovery record in %+v", h.log.Records())
	}
}

func TestAFailedUsageReadIsRecordedAndAGoneProcessIsNot(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.usageErr[40] = errors.New("proc_pid_rusage: operation not permitted")
	reader.usageErr[30] = ErrGone
	h := newHarness(t, reader)

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 1, "zettel_process_count", "process", ProcessDaemon)
	errs := errorRecords(h.log)
	if len(errs) != 1 || errs[0].Context["step"] != "usage" {
		t.Fatalf("error records = %+v, want only the usage failure", errs)
	}
}

func TestAGroupsDescriptorsAreTheSumOfItsProcesses(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.addProcess(Identity{PID: 41, PPID: 30, Name: "bash", Responsible: testEmacs, StartUnixMicros: 5}, Usage{CPUSeconds: 1})
	reader.fds = map[int]int{30: 7, 40: 5, 41: 6}
	h := newHarness(t, reader)

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 11, "zettel_process_open_fds", shimTools()...)
	mustValue(t, get, 7, "zettel_process_open_fds", shim()...)
}

func TestARefusedDescriptorReadOmitsOnlyItsGroupsDescriptors(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.fds = map[int]int{30: 7}
	reader.fdsErr = map[int]error{40: errors.New("cannot allocate memory")}
	h := newHarness(t, reader)

	// Act
	get := h.scrape(t)

	// Assert
	if got, ok := get("zettel_process_open_fds", shimTools()...); ok {
		t.Fatalf("the tools' descriptors are served as %v though one process's could not be read", got)
	}
	mustValue(t, get, 7, "zettel_process_open_fds", shim()...)
	mustValue(t, get, 70, "zettel_process_resident_bytes", shimTools()...)
	mustValue(t, get, 1, "zettel_process_count", shimTools()...)
	errs := errorRecords(h.log)
	if len(errs) != 1 || errs[0].Context["step"] != "descriptors" {
		t.Fatalf("error records = %+v, want only the descriptors failure", errs)
	}
}

func TestAProcessGoneBeforeItsDescriptorsAreReadIsNoFailure(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.fdsErr = map[int]error{40: ErrGone}
	h := newHarness(t, reader)

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 0, "zettel_process_open_fds", shimTools()...)
	if errs := errorRecords(h.log); len(errs) != 0 {
		t.Fatalf("error records = %+v, want none for a process that exited", errs)
	}
}

func TestAProcessExitingAsItsDescriptorsAreReadIsNoFailure(t *testing.T) {
	// Arrange: the kernel refuses the list of a process mid-exit.
	reader := newWorld()
	reader.fdsErr = map[int]error{40: errors.New("operation not permitted")}
	reader.onUsage = map[int]func(f *fakeReader){40: func(f *fakeReader) {
		id := f.ids[40]
		id.Exited = true
		f.ids[40] = id
	}}
	h := newHarness(t, reader)

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 0, "zettel_process_open_fds", shimTools()...)
	if errs := errorRecords(h.log); len(errs) != 0 {
		t.Fatalf("error records = %+v, want none for a process that is exiting", errs)
	}
}

func TestAFailedHostOrPowerReadOmitsOnlyItsOwnSeries(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.hostErr = errors.New("host_statistics answered 5")
	h := newHarness(t, reader)
	h.powErr = errors.New("IOPSCopyPowerSourcesInfo answered nothing")

	// Act
	get := h.scrape(t)

	// Assert
	if _, ok := get("zettel_host_memory_total_bytes"); ok {
		t.Fatalf("a failed host read still served host series")
	}
	if _, ok := get("zettel_host_on_battery"); ok {
		t.Fatalf("a failed power read still served the battery series")
	}
	mustValue(t, get, 1, "zettel_process_count", "process", ProcessDaemon)
	steps := map[any]bool{}
	for _, r := range errorRecords(h.log) {
		steps[r.Context["step"]] = true
	}
	if !steps["host"] || !steps["power"] || len(steps) != 2 {
		t.Fatalf("failed steps = %v, want host and power", steps)
	}
}

func TestNewRefusesMissingDeps(t *testing.T) {
	// Act
	_, err := New(Deps{Reader: newWorld(), Self: testSelf})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "are required") {
		t.Fatalf("New = %v, want the missing deps refused", err)
	}
}

func TestAProcessGoneDuringItsUsageReadIsNoFailure(t *testing.T) {
	tests := []struct {
		name   string
		during func(f *fakeReader)
	}{
		{name: "it exited", during: func(f *fakeReader) { delete(f.ids, 40) }},
		{name: "its pid was reused", during: func(f *fakeReader) {
			id := f.ids[40]
			id.StartUnixMicros++
			f.ids[40] = id
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the read answers EPERM, as a process mid-exit can.
			reader := newWorld()
			reader.usageErr[40] = errors.New("proc_pid_rusage: operation not permitted")
			reader.onUsage = map[int]func(f *fakeReader){40: tt.during}
			h := newHarness(t, reader)

			// Act
			h.scrape(t)

			// Assert
			if errs := errorRecords(h.log); len(errs) != 0 {
				t.Fatalf("error records = %+v, want none for a process gone during its read", errs)
			}
		})
	}
}

func TestNoSnapshotStandsBeforeTheFirstScrape(t *testing.T) {
	// Arrange
	h := newHarness(t, newWorld())

	// Act
	_, sampled := h.collector.Latest()

	// Assert
	if sampled {
		t.Fatalf("Latest answered a snapshot before any scrape")
	}
}

func TestTheSnapshotSumsEachGroupsFootprint(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.setUsage(30, Usage{FootprintBytes: 300})
	reader.setUsage(testSelf, Usage{FootprintBytes: 900})
	h := newHarness(t, reader)

	// Act
	h.scrape(t)
	snap, sampled := h.collector.Latest()

	// Assert
	shim := Group{Process: ProcessShim, Workspace: "ws1"}
	daemon := Group{Process: ProcessDaemon}
	if !sampled || snap.Failed != nil || snap.Footprints[shim] != 300 || snap.Footprints[daemon] != 900 {
		t.Fatalf("snapshot = %+v (sampled %v), want the shim at 300 and the daemon at 900", snap, sampled)
	}
}

func TestAFailedListingLeavesAFailedSnapshot(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.pidsErr = errors.New("proc_listallpids: operation not permitted")
	h := newHarness(t, reader)

	// Act
	h.scrape(t)
	snap, sampled := h.collector.Latest()

	// Assert
	if !sampled || snap.Failed == nil || len(snap.Footprints) != 0 {
		t.Fatalf("snapshot = %+v (sampled %v), want a failed one measuring nothing", snap, sampled)
	}
}

// running is a collector's Run on a fake clock, stopped by stop.
type running struct {
	clk  *clocktest.Fake
	stop func() error
}

func startRun(t *testing.T, h *harness) running {
	t.Helper()
	clk := clocktest.NewFake(t, time.Unix(1_800_000_000, 0))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- h.collector.Run(ctx, clk) }()
	return running{clk: clk, stop: func() error {
		cancel()
		return <-done
	}}
}

// tick answers the wait the run stands at, which must be WANT, and waits for
// the sample it starts to end (the run's next wait).
func (r running) tick(t *testing.T, want time.Duration) {
	t.Helper()
	if got := r.clk.NextAsked(); got != want {
		t.Fatalf("Run waited %v, want %v", got, want)
	}
	r.clk.Advance(want)
	if got := r.clk.NextAsked(); got != SampleEvery {
		t.Fatalf("Run then waited %v, want %v", got, SampleEvery)
	}
}

func TestRunSamplesAtOnceWithoutAScrape(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.setUsage(testSelf, Usage{FootprintBytes: 900})
	h := newHarness(t, reader)
	r := startRun(t, h)

	// Act
	if got := r.clk.NextAsked(); got != 0 {
		t.Fatalf("Run first waited %v, want no wait", got)
	}
	if got := r.clk.NextAsked(); got != SampleEvery {
		t.Fatalf("Run then waited %v, want %v", got, SampleEvery)
	}
	snap, sampled := h.collector.Latest()

	// Assert
	if !sampled || snap.Footprints[Group{Process: ProcessDaemon}] != 900 {
		t.Fatalf("snapshot = %+v (sampled %v), want the daemon at 900 before any scrape", snap, sampled)
	}
	if err := r.stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled once stopped", err)
	}
}

func TestRunSamplesAgainEveryMinute(t *testing.T) {
	// Arrange
	reader := newWorld()
	h := newHarness(t, reader)
	r := startRun(t, h)
	r.tick(t, 0)
	reader.setUsage(testSelf, Usage{FootprintBytes: 1200})

	// Act
	r.clk.Advance(SampleEvery)
	if got := r.clk.NextAsked(); got != SampleEvery {
		t.Fatalf("Run then waited %v, want %v", got, SampleEvery)
	}
	snap, _ := h.collector.Latest()

	// Assert
	if got := snap.Footprints[Group{Process: ProcessDaemon}]; got != 1200 {
		t.Fatalf("daemon footprint = %d after the minute's sample, want 1200", got)
	}
	if err := r.stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled once stopped", err)
	}
}

func TestASampleBetweenScrapesCountsEachGrowthOnce(t *testing.T) {
	// Arrange
	reader := newWorld()
	h := newHarness(t, reader)
	r := startRun(t, h)
	r.tick(t, 0)
	h.scrape(t)
	reader.setUsage(30, Usage{CPUSeconds: 8})
	r.clk.Advance(SampleEvery)
	if got := r.clk.NextAsked(); got != SampleEvery {
		t.Fatalf("Run then waited %v, want %v once the sample between the scrapes ended", got, SampleEvery)
	}
	reader.setUsage(30, Usage{CPUSeconds: 10})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 5, "zettel_process_cpu_seconds_total", shim()...)
	if err := r.stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled once stopped", err)
	}
}

func TestRunsFailedListingLeavesAFailedSnapshotAndIsRecorded(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.pidsErr = errors.New("proc_listallpids: operation not permitted")
	h := newHarness(t, reader)
	r := startRun(t, h)

	// Act
	r.tick(t, 0)
	snap, sampled := h.collector.Latest()

	// Assert
	if !sampled || snap.Failed == nil || len(snap.Footprints) != 0 {
		t.Fatalf("snapshot = %+v (sampled %v), want a failed one measuring nothing", snap, sampled)
	}
	errs := errorRecords(h.log)
	if len(errs) != 1 || errs[0].Operation != Operation || errs[0].Context["step"] != "list" {
		t.Fatalf("error records = %+v, want one list failure", errs)
	}
	if err := r.stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run = %v, want context.Canceled once stopped", err)
	}
}

// A sample ends with its context wherever it is, with nothing folded in: the
// snapshot stays the one before it, and nothing is recorded as a failure.
func TestASampleEndsWithItsContext(t *testing.T) {
	tests := []struct {
		name string
		// arrange places the end of the context.
		arrange func(h *harness, reader *fakeReader, stop func())
	}{
		{name: "behind another's sample", arrange: func(h *harness, _ *fakeReader, stop func()) {
			h.collector.sampling <- struct{}{}
			stop()
		}},
		{name: "in the ask of a daemon that does not answer", arrange: func(h *harness, _ *fakeReader, stop func()) {
			h.host.asked = func(ctx context.Context) { stop(); <-ctx.Done() }
		}},
		{name: "among the usage reads", arrange: func(_ *harness, reader *fakeReader, stop func()) {
			reader.onUsage = map[int]func(*fakeReader){}
			for pid := range reader.ids {
				reader.onUsage[pid] = func(*fakeReader) { stop() }
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			reader := newWorld()
			reader.setUsage(testSelf, Usage{FootprintBytes: 900})
			h := newHarness(t, reader)
			h.collector.sample(context.Background())
			reader.setUsage(testSelf, Usage{FootprintBytes: 1200})
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			tt.arrange(h, reader, stop)

			// Act
			_, _, ok := h.collector.sample(ctx)

			// Assert
			snap, _ := h.collector.Latest()
			if got := snap.Footprints[Group{Process: ProcessDaemon}]; ok || got != 900 {
				t.Fatalf("sample ok = %v with the daemon at %d, want none and the 900 of the sample before", ok, got)
			}
			if errs := errorRecords(h.log); len(errs) != 0 {
				t.Fatalf("error records = %+v, want none for a sample given up", errs)
			}
		})
	}
}

func TestTheEmacsGroupLeavesWhenTheDaemonStatesNone(t *testing.T) {
	// Arrange
	h := newHarness(t, newWorld())
	h.scrape(t)

	// Act
	h.host.processes.Emacs = 0
	get := h.scrape(t)

	// Assert: the group keeps its counters, and has no gauge at all: a zero
	// would read as an Emacs that holds no memory.
	mustValue(t, get, 0, "zettel_process_cpu_seconds_total", "process", ProcessEmacs)
	mustBeAbsent(t, get, processGauges, "process", ProcessEmacs)
}

func TestTheWebKitGroupsLeaveWithTheirEmacs(t *testing.T) {
	// Arrange
	reader := newWorld()
	groups := map[string]string{
		"WebContent": ProcessWebKitWebContent, "Networking": ProcessWebKitNetworking, "GPU": ProcessWebKitGPU,
	}
	pid := 20
	for role := range groups {
		reader.ids[pid] = Identity{PID: pid, PPID: 1, Name: "com.apple.WebKit." + role, Responsible: testEmacs, StartUnixMicros: int64(pid)}
		reader.usage[pid] = Usage{ResidentBytes: 90}
		pid++
	}
	h := newHarness(t, reader)
	present := h.scrape(t)

	// Act
	h.host.processes.Emacs = 0
	get := h.scrape(t)

	// Assert
	for _, group := range groups {
		mustValue(t, present, 90, "zettel_process_resident_bytes", "process", group)
		mustValue(t, get, 0, "zettel_process_cpu_seconds_total", "process", group)
		mustBeAbsent(t, get, processGauges, "process", group)
	}
}

func TestAZettelGroupWithNoProcessLeftStillReadsZero(t *testing.T) {
	// Arrange
	reader := newWorld()
	h := newHarness(t, reader)
	h.scrape(t)
	delete(reader.ids, 40)

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 0, "zettel_process_resident_bytes", shimTools()...)
	mustValue(t, get, 0, "zettel_process_count", shimTools()...)
}

func TestTheServiceAndItsToolsAreMeasuredApart(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.ids[testService] = Identity{PID: testService, PPID: 1, Name: "zettel-resources", StartUnixMicros: 9}
	reader.ids[testService+1] = Identity{PID: testService + 1, PPID: testService, Name: "git", StartUnixMicros: 10}
	reader.usage[testService] = Usage{ResidentBytes: 70}
	reader.usage[testService+1] = Usage{ResidentBytes: 30}
	h := newHarness(t, reader)

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 70, "zettel_process_resident_bytes", "process", ProcessResources)
	mustValue(t, get, 30, "zettel_process_resident_bytes", "process", "resources_tools", "tool", "git")
}

func TestADaemonThatIsDownIsNoGroup(t *testing.T) {
	// Arrange
	h := newHarness(t, newWorld())
	h.host.processes.Daemon = 0

	// Act
	get := h.scrape(t)

	// Assert: the daemon's process is no group, and the shim it runs keeps
	// its own.
	if got, ok := get("zettel_process_count", "process", ProcessDaemon); ok && got != 0 {
		t.Fatalf("the daemon group counts %v processes with no daemon stated", got)
	}
	mustValue(t, get, 1, "zettel_process_count", shim()...)
}

const cpuSeries = "zettel_process_cpu_seconds_total"

func daemonOnly() []string { return []string{"process", ProcessDaemon} }
func daemonTools(tool Tool) []string {
	return []string{"process", ProcessDaemonTools, "tool", string(tool)}
}

// total sums a series over every label set matching pairs.
func (h *harness) total(t *testing.T, name string, pairs ...string) float64 {
	t.Helper()
	families, err := h.reg.Gather()
	if err != nil {
		t.Fatalf("Gather: %v", err)
	}
	sum := 0.0
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			if matches(m, pairs) {
				sum += m.GetCounter().GetValue()
			}
		}
	}
	return sum
}

// startTestRun adds a test run (pid 60) under the daemon and scrapes it at 4s
// of its own.
func startTestRun(t *testing.T, h *harness) {
	t.Helper()
	h.reader.argv[60] = []string{"bash", "/w/bin/test-all.sh"}
	h.reader.addProcess(Identity{PID: 60, PPID: testSelf, Name: "bash", StartUnixMicros: 60}, Usage{CPUSeconds: 4})
	h.scrape(t)
}

func TestTheDaemonsReapedChildrenAreItsToolsNeverItself(t *testing.T) {
	// Arrange: a child no scrape saw ran for 3s, and the daemon for 1s.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 11, ChildCPUSeconds: 3})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 1, cpuSeries, daemonOnly()...)
	mustValue(t, get, 3, cpuSeries, daemonTools(ToolUnsampled)...)
}

func TestAShimsReapedChildrenAreItsWorkspacesTools(t *testing.T) {
	// Arrange
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.setUsage(30, Usage{CPUSeconds: 6, ChildCPUSeconds: 2})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 1, cpuSeries, shim()...)
	mustValue(t, get, 2, cpuSeries, append(shimTools(), "tool", "")...)
}

func TestANewServiceCountsWhatItAlreadyReapedAsItsTools(t *testing.T) {
	// Arrange
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 16, PPID: 1, Name: "zettel-watcher", StartUnixMicros: 16}, Usage{CPUSeconds: 1, ChildCPUSeconds: 2})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 1, cpuSeries, "process", ProcessWatcher)
	mustValue(t, get, 2, cpuSeries, "process", "watcher_tools", "tool", "unsampled")
}

func TestASampledTestRunsLastStretchIsTheTestRuns(t *testing.T) {
	// Arrange: the run is sampled at 4s, ends at 9s and is reaped.
	h := newHarness(t, newWorld())
	h.scrape(t)
	startTestRun(t, h)
	h.reader.removeProcess(60)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 9})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 9, cpuSeries, daemonTools(ToolTests)...)
	mustValue(t, get, 0, cpuSeries, daemonOnly()...)
	if got, ok := get(cpuSeries, daemonTools(ToolUnsampled)...); ok {
		t.Fatalf("%v s of the test run were counted as unsampled", got)
	}
}

func TestATestRunsUnsampledGrandchildIsTheTestRuns(t *testing.T) {
	// Arrange: the run reaps a child of its own no scrape saw.
	h := newHarness(t, newWorld())
	h.scrape(t)
	startTestRun(t, h)
	h.reader.setUsage(60, Usage{CPUSeconds: 4, ChildCPUSeconds: 6})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 10, cpuSeries, daemonTools(ToolTests)...)
}

func TestATreeThatEndsBetweenTwoScrapesIsCountedOnce(t *testing.T) {
	// Arrange: the run (4s) and its git (7s) are both sampled, then the run
	// reaps git at 8s, ends at 5s of its own, and the daemon reaps it.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 61, PPID: 60, Name: "git", StartUnixMicros: 61}, Usage{CPUSeconds: 7})
	startTestRun(t, h)
	h.reader.removeProcess(60)
	h.reader.removeProcess(61)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 13})

	// Act
	h.scrape(t)

	// Assert: 13s in all, every one of them the test run's.
	if got := h.total(t, cpuSeries, daemonTools(ToolTests)...); got != 13 {
		t.Fatalf("the test run used %v s, want 13", got)
	}
	if got := h.total(t, cpuSeries, "process", ProcessDaemonTools); got != 13 {
		t.Fatalf("the daemon's tools used %v s, want 13", got)
	}
}

func TestWhatAnEndedParentWasStillOwedPassesToItsOwnParent(t *testing.T) {
	// Arrange: git (7s) is reaped while the run cannot be read, and the run
	// ends before it can be, so only the daemon's time shows both.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 61, PPID: 60, Name: "git", StartUnixMicros: 61}, Usage{CPUSeconds: 7})
	startTestRun(t, h)
	h.reader.removeProcess(61)
	h.reader.usageErr[60] = errors.New("proc_pid_rusage: operation not permitted")
	h.scrape(t)
	delete(h.reader.usageErr, 60)
	h.reader.removeProcess(60)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 11})

	// Act
	h.scrape(t)

	// Assert
	if got := h.total(t, cpuSeries, "process", ProcessDaemonTools); got != 11 {
		t.Fatalf("the daemon's tools used %v s, want 11", got)
	}
}

func TestAnOrphanOwesNothingToTheParentThatNeverReapsIt(t *testing.T) {
	// Arrange: the run ends and is reaped while its child lives on under
	// launchd, and exits later.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 61, PPID: 60, Name: "sleep", StartUnixMicros: 61}, Usage{CPUSeconds: 50})
	startTestRun(t, h)
	h.reader.removeProcess(60)
	h.reader.addProcess(Identity{PID: 61, PPID: 1, Name: "sleep", StartUnixMicros: 61}, Usage{CPUSeconds: 50})
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 4})
	h.scrape(t)
	h.reader.removeProcess(61)
	h.scrape(t)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 7})

	// Act
	get := h.scrape(t)

	// Assert: the 3s the daemon reaped since are not swallowed by the 50.
	mustValue(t, get, 54, cpuSeries, daemonTools(ToolTests)...)
	mustValue(t, get, 3, cpuSeries, daemonTools(ToolUnsampled)...)
}

func TestAProcessWhoseUsageReadFailedOnceIsStillOwedWhenItEnds(t *testing.T) {
	// Arrange: the run is counted at 4s, cannot be read once, then ends.
	h := newHarness(t, newWorld())
	h.scrape(t)
	startTestRun(t, h)
	h.reader.usageErr[60] = errors.New("proc_pid_rusage: operation not permitted")
	h.scrape(t)
	delete(h.reader.usageErr, 60)
	h.reader.removeProcess(60)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 5})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 5, cpuSeries, daemonTools(ToolTests)...)
}

func TestAReusedPidOwesItsPredecessorToTheParentAndCountsAfresh(t *testing.T) {
	// Arrange: the run (4s) ends, is reaped, and git takes its pid.
	h := newHarness(t, newWorld())
	h.scrape(t)
	startTestRun(t, h)
	h.reader.addProcess(Identity{PID: 60, PPID: testSelf, Name: "git", StartUnixMicros: 99}, Usage{CPUSeconds: 2})
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 4})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 4, cpuSeries, daemonTools(ToolTests)...)
	mustValue(t, get, 2, cpuSeries, daemonTools(ToolGit)...)
}

func TestAChildReapedDuringTheSampleIsCountedOnce(t *testing.T) {
	// Arrange: the daemon reaps the run just after its own usage is read.
	h := newHarness(t, newWorld())
	h.scrape(t)
	startTestRun(t, h)
	h.reader.onUsage = map[int]func(f *fakeReader){60: func(f *fakeReader) {
		delete(f.ids, 60)
		delete(f.usage, 60)
		f.usage[testSelf] = Usage{CPUSeconds: 10, ChildCPUSeconds: 4}
	}}
	h.scrape(t)

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 4, cpuSeries, daemonTools(ToolTests)...)
	if got, ok := get(cpuSeries, daemonTools(ToolUnsampled)...); ok {
		t.Fatalf("%v s of the test run were counted again as unsampled", got)
	}
}

func TestAParentIsReadBeforeItsChildren(t *testing.T) {
	// Arrange
	reader := newWorld()
	h := newHarness(t, reader)

	// Act
	h.scrape(t)

	// Assert
	at := map[int]int{}
	for i, pid := range reader.order {
		at[pid] = i
	}
	if !(at[testSelf] < at[30] && at[30] < at[40]) {
		t.Fatalf("usages were read in the order %v, want the daemon, its shim, then the shim's tool", reader.order)
	}
}

func TestADaemonItsSuccessorReplacedIsMeasuredUntilItExits(t *testing.T) {
	// Arrange: pid 600 takes over while the old daemon drains.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 600, PPID: 1, Name: "zettel", StartUnixMicros: 600}, Usage{CPUSeconds: 1})
	h.host.processes.Daemon = 600
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 12})
	h.scrape(t)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 15})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 1, cpuSeries, daemonOnly()...)
	mustValue(t, get, 5, cpuSeries, "process", ProcessDaemonOutgoing)
	mustValue(t, get, 1, "zettel_process_count", daemonOnly()...)
}

func TestAPidTheOldDaemonLeftIsNoOutgoingDaemon(t *testing.T) {
	// Arrange: the old daemon exits and another program takes its pid.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 600, PPID: 1, Name: "zettel", StartUnixMicros: 600}, Usage{CPUSeconds: 1})
	h.reader.addProcess(Identity{PID: testSelf, PPID: 1, Name: "vim", StartUnixMicros: 700}, Usage{CPUSeconds: 1})
	h.host.processes.Daemon = 600

	// Act
	get := h.scrape(t)

	// Assert
	if got, ok := get("zettel_process_count", "process", ProcessDaemonOutgoing); ok {
		t.Fatalf("the reused pid is counted as %v outgoing daemons", got)
	}
}

func TestTheSnapshotSumsAToolsGroupOverItsTools(t *testing.T) {
	// Arrange
	reader := newWorld()
	reader.addProcess(Identity{PID: 70, PPID: testSelf, Name: "git", StartUnixMicros: 70}, Usage{FootprintBytes: 5})
	reader.addProcess(Identity{PID: 71, PPID: testSelf, Name: "go", StartUnixMicros: 71}, Usage{FootprintBytes: 7})
	h := newHarness(t, reader)

	// Act
	h.scrape(t)
	snap, _ := h.collector.Latest()

	// Assert
	if got := snap.Footprints[Group{Process: ProcessDaemonTools}]; got != 12 {
		t.Fatalf("the daemon's tools hold %d, want 12 in one group: %+v", got, snap.Footprints)
	}
}

func TestATreeAwaitingItsReapIsNotPaidByOtherChildren(t *testing.T) {
	// Arrange: a killed test run (4s) and its git (7s) are gone from the
	// table but for the run, which the daemon has yet to reap, while the
	// daemon reaps 20s of children no scrape saw.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 61, PPID: 60, Name: "git", StartUnixMicros: 61}, Usage{CPUSeconds: 7})
	startTestRun(t, h)
	h.reader.removeProcess(61)
	h.reader.exitProcess(60, Usage{CPUSeconds: 4, ChildCPUSeconds: 7})
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 20})
	h.scrape(t)
	h.reader.removeProcess(60)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 31})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 11, cpuSeries, daemonTools(ToolTests)...)
	mustValue(t, get, 20, cpuSeries, daemonTools(ToolUnsampled)...)
}

func TestAnExitedTestRunKeepsItsKind(t *testing.T) {
	// Arrange: its argv, which alone names it, is gone once it exits.
	h := newHarness(t, newWorld())
	h.scrape(t)
	startTestRun(t, h)
	h.reader.exitProcess(60, Usage{CPUSeconds: 9})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 9, cpuSeries, daemonTools(ToolTests)...)
	mustValue(t, get, 0, "zettel_process_count", daemonTools(ToolTests)...)
}

func TestAWrappersTestRunTakesItsOwnLastStretch(t *testing.T) {
	// Arrange: a script (70) that used next to nothing runs a test run (71),
	// and both end between two scrapes.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 70, PPID: testSelf, Name: "gh", StartUnixMicros: 70}, Usage{})
	h.reader.addProcess(Identity{PID: 71, PPID: 70, Name: "testrun", StartUnixMicros: 71}, Usage{CPUSeconds: 4})
	h.scrape(t)
	h.reader.removeProcess(70)
	h.reader.removeProcess(71)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 9})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 9, cpuSeries, daemonTools(ToolTests)...)
	mustValue(t, get, 0, cpuSeries, daemonTools(ToolOther)...)
}

func TestAShimTheDaemonReapsNeverGainsItsChildrensTime(t *testing.T) {
	// Arrange: a shim is counted at 6s, then ends having reaped 35s of tools.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.argv[31] = []string{"node", "main.js", "--listen", "/state/sock/ws2.sock"}
	h.reader.addProcess(Identity{PID: 31, PPID: testSelf, Name: "node", StartUnixMicros: 31}, Usage{CPUSeconds: 6})
	h.scrape(t)
	h.reader.removeProcess(31)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 41})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 6, cpuSeries, "process", ProcessShim, "workspace", "ws2")
	mustValue(t, get, 35, cpuSeries, "process", ProcessShimTools, "workspace", "ws2")
}

func TestGrowthAcrossAGapIsCounted(t *testing.T) {
	tests := []struct {
		name string
		// gap makes one scrape unable to measure the daemon, and end undoes
		// it.
		gap, end func(h *harness)
	}{
		{
			name: "its usage read failed",
			gap: func(h *harness) {
				h.reader.usageErr[testSelf] = errors.New("proc_pid_rusage: operation not permitted")
			},
			end: func(h *harness) { delete(h.reader.usageErr, testSelf) },
		},
		{
			name: "the daemon did not answer",
			gap:  func(h *harness) { h.host.processes.Daemon = 0 },
			end:  func(h *harness) { h.host.processes.Daemon = testSelf },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: over the gap the daemon uses 2s and reaps the test
			// run (4s counted, 5s in all).
			h := newHarness(t, newWorld())
			h.scrape(t)
			startTestRun(t, h)
			tt.gap(h)
			h.reader.removeProcess(60)
			h.reader.setUsage(testSelf, Usage{CPUSeconds: 12, ChildCPUSeconds: 5})
			h.scrape(t)
			tt.end(h)

			// Act
			get := h.scrape(t)

			// Assert
			mustValue(t, get, 2, cpuSeries, daemonOnly()...)
			mustValue(t, get, 5, cpuSeries, daemonTools(ToolTests)...)
		})
	}
}

func TestAProcessStartedSinceTheFirstSampleCountsItsWholeLifetime(t *testing.T) {
	// Arrange: a successor daemon is listed one scrape before it answers.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.host.processes.Daemon = 0
	h.reader.addProcess(Identity{PID: 600, PPID: 1, Name: "zettel", StartUnixMicros: 600}, Usage{CPUSeconds: 3})
	h.scrape(t)
	h.host.processes.Daemon = 600

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 3, cpuSeries, daemonOnly()...)
}

func TestAPidOfAProcessThatPredatedTheCollectorCountsAfresh(t *testing.T) {
	// Arrange: an unmeasured process of the first sample leaves, and a new
	// service takes its pid.
	h := newHarness(t, newWorld())
	h.reader.addProcess(Identity{PID: 16, PPID: 1, Name: "vim", StartUnixMicros: 5}, Usage{CPUSeconds: 100})
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 16, PPID: 1, Name: "zettel-watcher", StartUnixMicros: 16}, Usage{CPUSeconds: 2})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 2, cpuSeries, "process", ProcessWatcher)
}

func TestAReplacedDaemonStaysOutgoingWhileNoDaemonAnswers(t *testing.T) {
	// Arrange: pid 600 took over, then stops answering for one scrape in
	// which both daemons use 1s.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 600, PPID: 1, Name: "zettel", StartUnixMicros: 600}, Usage{CPUSeconds: 1})
	h.host.processes.Daemon = 600
	h.scrape(t)
	h.host.processes.Daemon = 0
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 11})
	h.reader.setUsage(600, Usage{CPUSeconds: 2})
	h.scrape(t)
	h.host.processes.Daemon = 600

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 2, cpuSeries, daemonOnly()...)
	mustValue(t, get, 1, cpuSeries, "process", ProcessDaemonOutgoing)
}

func TestParentsThatNameEachOtherOweNobody(t *testing.T) {
	// Arrange: two shims, each listed as the other's parent, end together.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.argv[70] = []string{"node", "main.js", "--listen", "/state/sock/ws7.sock"}
	h.reader.argv[71] = []string{"node", "main.js", "--listen", "/state/sock/ws7.sock"}
	h.reader.addProcess(Identity{PID: 70, PPID: 71, Name: "node", StartUnixMicros: 70}, Usage{CPUSeconds: 1})
	h.reader.addProcess(Identity{PID: 71, PPID: 70, Name: "node", StartUnixMicros: 71}, Usage{CPUSeconds: 2})
	h.scrape(t)
	h.reader.removeProcess(70)
	h.reader.removeProcess(71)

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 3, cpuSeries, "process", ProcessShim, "workspace", "ws7")
	if len(h.collector.owed) != 0 {
		t.Fatalf("owed = %v, want nothing", h.collector.owed)
	}
}

func TestAChildReapedBeforeItsParentWasFirstMeasuredIsCountedOnce(t *testing.T) {
	denied := errors.New("proc_pid_rusage: operation not permitted")
	// Each case starts a new test run (60) that cannot be measured, with a
	// go (61) counted at 20s that it reaps.
	start := func(h *harness) {
		h.reader.usageErr[60] = denied
		h.reader.addProcess(Identity{PID: 60, PPID: testSelf, Name: "testrun", StartUnixMicros: 60}, Usage{CPUSeconds: 1})
		h.reader.addProcess(Identity{PID: 61, PPID: 60, Name: "go", StartUnixMicros: 61}, Usage{CPUSeconds: 20})
	}
	tests := []struct {
		name  string
		after func(h *harness)
	}{
		{name: "the parent is then measured", after: func(h *harness) {
			delete(h.reader.usageErr, 60)
			h.reader.removeProcess(61)
			h.reader.setUsage(60, Usage{CPUSeconds: 1, ChildCPUSeconds: 20})
		}},
		{name: "the parent is reaped too", after: func(h *harness) {
			h.reader.removeProcess(61)
			h.reader.removeProcess(60)
			h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 21})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t, newWorld())
			h.scrape(t)
			start(h)
			h.scrape(t)
			tt.after(h)

			// Act
			get := h.scrape(t)

			// Assert
			mustValue(t, get, 21, cpuSeries, daemonTools(ToolTests)...)
			if got := h.total(t, cpuSeries, "process", ProcessDaemonTools); got != 21 {
				t.Fatalf("the daemon's tools used %v s, want 21", got)
			}
		})
	}
}

func TestAShimReapedBeforeItsDaemonAnsweredIsCountedOnce(t *testing.T) {
	// Arrange: a new daemon (600) is listed and has not answered; its shim
	// is counted at 6s and reaped before it does.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.host.processes.Daemon = 0
	h.reader.argv[31] = []string{"node", "main.js", "--listen", "/state/sock/ws2.sock"}
	h.reader.addProcess(Identity{PID: 600, PPID: 1, Name: "zettel", StartUnixMicros: 600}, Usage{CPUSeconds: 1})
	h.reader.addProcess(Identity{PID: 31, PPID: 600, Name: "node", StartUnixMicros: 601}, Usage{CPUSeconds: 6})
	h.scrape(t)
	h.reader.removeProcess(31)
	h.reader.setUsage(600, Usage{CPUSeconds: 1, ChildCPUSeconds: 6})
	h.host.processes.Daemon = 600

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 6, cpuSeries, "process", ProcessShim, "workspace", "ws2")
	if got := h.total(t, cpuSeries, "process", ProcessDaemonTools); got != 0 {
		t.Fatalf("the daemon's tools used %v s, want none", got)
	}
}

func TestAChildReapedWhileTheIdentitiesAreReadIsCountedOnce(t *testing.T) {
	// Arrange: git (59, 7s) is identified, then it and its run (60, 4s) are
	// reaped before the run is, so git is in no group of that sample.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 59, PPID: 60, Name: "git", StartUnixMicros: 61}, Usage{CPUSeconds: 7})
	startTestRun(t, h)
	h.reader.onIdentity = map[int]func(f *fakeReader){60: func(f *fakeReader) {
		for _, pid := range []int{59, 60} {
			delete(f.ids, pid)
			delete(f.usage, pid)
		}
		f.usage[testSelf] = Usage{CPUSeconds: 10, ChildCPUSeconds: 11}
	}}
	h.scrape(t)

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 11, cpuSeries, daemonTools(ToolTests)...)
	if got := h.total(t, cpuSeries, "process", ProcessDaemonTools); got != 11 {
		t.Fatalf("the daemon's tools used %v s, want 11", got)
	}
}

func TestAParentThatPredatesTheCollectorOwesNothingOnceItHasItsBaseline(t *testing.T) {
	// Arrange: the daemon answers only after its child (60, 4s) was counted
	// and reaped, so its baseline holds that child.
	h := newHarness(t, newWorld())
	h.host.processes.Daemon = 0
	h.scrape(t)
	h.reader.argv[31] = []string{"node", "main.js", "--listen", "/state/sock/ws2.sock"}
	h.reader.addProcess(Identity{PID: 31, PPID: testSelf, Name: "node", StartUnixMicros: 31}, Usage{CPUSeconds: 6})
	h.scrape(t)
	h.reader.removeProcess(31)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 6})
	h.host.processes.Daemon = testSelf
	h.scrape(t)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 9})

	// Act
	get := h.scrape(t)

	// Assert
	mustValue(t, get, 0, cpuSeries, daemonOnly()...)
	mustValue(t, get, 3, cpuSeries, daemonTools(ToolUnsampled)...)
}

func TestAChildItsKilledParentNeverReapedIsTakenOffThatSamplesGrowth(t *testing.T) {
	// Arrange: the documented limit. A killed run (10s) leaves with the go
	// (50s) it never reaped, while the daemon reaps the run and 25s of
	// children no scrape saw.
	h := newHarness(t, newWorld())
	h.scrape(t)
	h.reader.addProcess(Identity{PID: 60, PPID: testSelf, Name: "testrun", StartUnixMicros: 60}, Usage{CPUSeconds: 10})
	h.reader.addProcess(Identity{PID: 61, PPID: 60, Name: "go", StartUnixMicros: 61}, Usage{CPUSeconds: 50})
	h.scrape(t)
	h.reader.removeProcess(60)
	h.reader.removeProcess(61)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 35})
	h.scrape(t)
	h.reader.setUsage(testSelf, Usage{CPUSeconds: 10, ChildCPUSeconds: 38})

	// Act
	get := h.scrape(t)

	// Assert: the 25s are taken for the go's; the next sample counts whole.
	mustValue(t, get, 60, cpuSeries, daemonTools(ToolTests)...)
	mustValue(t, get, 3, cpuSeries, daemonTools(ToolUnsampled)...)
}

// simKernel is a kernel that moves between any two reads: the daemon's tree
// forks, works, exits and is reaped, and its CPU is known exactly. No process
// exits before it reaped its children, so nothing is orphaned.
type simKernel struct {
	*fakeReader
	rand *rand.Rand
	// moving is whether reads move the kernel; failing whether they fail.
	moving, failing bool
	next            int
	// used is all the CPU the tree used since the start.
	used float64
}

func (k *simKernel) move() {
	if !k.moving {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	pids := make([]int, 0, len(k.ids))
	for pid := range k.ids {
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	pid := pids[k.rand.Intn(len(pids))]
	id := k.ids[pid]
	parentsAnother := slices.ContainsFunc(pids, func(p int) bool { return k.ids[p].PPID == pid })
	switch {
	case id.Exited:
		reap(k.fakeReader, id.PPID, pid)
	case k.rand.Intn(3) == 0 && len(pids) < 12:
		k.next++
		k.ids[k.next] = Identity{PID: k.next, PPID: pid, Name: []string{"git", "go", "gh", "testrun"}[k.rand.Intn(4)], StartUnixMicros: int64(k.next)}
		k.usage[k.next] = Usage{}
	case k.rand.Intn(2) == 0 && !parentsAnother && pid != testSelf:
		id.Exited = true
		k.ids[pid] = id
	default:
		u, seconds := k.usage[pid], float64(1+k.rand.Intn(9))
		u.CPUSeconds += seconds
		k.usage[pid] = u
		k.used += seconds
	}
}

func (k *simKernel) fails() bool { return k.failing && k.rand.Intn(10) == 0 }

func (k *simKernel) Identity(pid int) (Identity, error) {
	k.move()
	id, err := k.fakeReader.Identity(pid)
	if err == nil && k.fails() {
		// Only a process that is there is refused.
		return Identity{}, errors.New("proc_pidinfo: operation not permitted")
	}
	return id, err
}

func (k *simKernel) Usage(pid int) (Usage, error) {
	k.move()
	if k.fails() {
		return Usage{}, errors.New("proc_pid_rusage: operation not permitted")
	}
	return k.fakeReader.Usage(pid)
}

func TestEveryScheduleCountsEachSecondOnce(t *testing.T) {
	for _, tt := range []struct {
		name            string
		failing, silent bool
	}{
		{name: "every read succeeds"},
		{name: "reads fail", failing: true},
		{name: "the daemon answers only at times", silent: true},
		{name: "reads fail and the daemon answers only at times", failing: true, silent: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for seed := range int64(150) {
				// Arrange: a baseline taken while nothing moves.
				k := &simKernel{fakeReader: newWorld(), rand: rand.New(rand.NewSource(seed)), next: 1000}
				k.ids = map[int]Identity{testSelf: {PID: testSelf, PPID: 1, Name: "zettel", StartUnixMicros: 2}}
				host := &fakeHost{processes: HostProcesses{Daemon: testSelf}}
				c, err := New(Deps{
					Reader: k, Self: testService, Peer: host, SockDir: testSock, HolderDir: testHolders, DiskPath: "/state",
					OnBattery: func() (bool, error) { return false, nil }, Log: dlog.NewTestLogger(),
				})
				if err != nil {
					t.Fatalf("New: %v", err)
				}
				c.sample(context.Background())

				// Act: samples of a moving kernel, then one of a still one.
				for range 20 {
					k.moving = true
					for range k.rand.Intn(20) {
						k.move()
					}
					k.failing = tt.failing
					if tt.silent && k.rand.Intn(3) == 0 {
						host.processes.Daemon = 0
					}
					c.sample(context.Background())
					host.processes.Daemon = testSelf
				}
				k.moving, k.failing = false, false
				_, counted, _ := c.sample(context.Background())

				// Assert
				sum := 0.0
				for _, group := range counted {
					sum += group.cpu
				}
				if math.Abs(sum-k.used) > 1e-6 {
					t.Fatalf("seed %d counted %v s of the %v used: %+v", seed, sum, k.used, counted)
				}
				if own := k.usage[testSelf].CPUSeconds - 10; math.Abs(counted[Group{Process: ProcessDaemon}].cpu-own) > 1e-6 {
					t.Fatalf("seed %d counted %v s for the daemon, which used %v", seed, counted[Group{Process: ProcessDaemon}].cpu, own)
				}
			}
		})
	}
}
