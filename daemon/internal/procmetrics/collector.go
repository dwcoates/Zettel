package procmetrics

import (
	"cmp"
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/logging/clock"

	"zettel/logging/causelog"

	"github.com/prometheus/client_golang/prometheus"
)

// Operation is the canonical log operation of every record this package
// writes.
const Operation = "daemon.metrics.process"

// Deps are the collector's collaborators, every one required.
type Deps struct {
	Reader Reader
	// Self is the Resource Manager's own pid (ProcessResources).
	Self int
	// Host answers the processes only the daemon knows, read once per
	// sample: the daemon itself, and the Emacs whose WatchDaemon stream
	// stands, measured with the WebKit processes it is responsible for.
	Peer DaemonPeer
	// SockDir is the directory the daemon's shims listen in.
	SockDir string
	// HolderDir is the directory the shims' vendor holders listen in.
	HolderDir string
	// DiskPath is a path on the volume whose free space is reported (the
	// state root).
	DiskPath string
	// OnBattery answers whether the host runs on battery
	// (cpugov.Host.Power).
	OnBattery func() (bool, error)
	Log       dlog.Logger
}

// HostProcesses are the processes only the daemon knows, each zero when
// there is none: the daemon is down, or no Emacs stream stands.
type HostProcesses struct {
	Daemon int
	Emacs  int
	// Pages names the workspace whose page each web content process holds,
	// by pid: every page view Emacs reported a process for. Nil when the
	// daemon did not answer.
	Pages map[int]string
}

// DaemonPeer answers the daemon's HostProcesses. An unreachable daemon is answered
// as zero processes; the implementation records why. The end of ctx ends the
// ask, answered as zero processes, and is no failure of the daemon's.
type DaemonPeer interface {
	Processes(ctx context.Context) HostProcesses
}

// pidState is what the last sample to measure a process read for it.
type pidState struct {
	group Group
	start int64
	usage Usage
	// exited is a process that exited and awaits its reap: its CPU is
	// counted, and it is in no gauge.
	exited bool
	// unmeasured is a process a later sample still found but did not measure
	// (it left its group, or its usage read failed): kept so that its growth
	// since is counted when it is measured again, or owed when it leaves.
	unmeasured bool
	// unread is a process of a group whose usage no sample could read yet:
	// nothing was counted for it.
	unread bool
	// fds is how many descriptors it held; fdsUnread is set when the kernel
	// refused the list, and fds is then no count.
	fds       int
	fdsUnread bool
}

// lifetime is the CPU a process and every child it reaped had used when it
// was read: what its parent's ChildCPUSeconds grows by at least once it is
// reaped.
func (s pidState) lifetime() float64 {
	return s.usage.CPUSeconds + s.usage.ChildCPUSeconds
}

// totals are a group's monotonic counters.
type totals struct {
	cpu, read, write, energy float64
}

// Collector is the process and host collector.
//
// COUNTERS STAY MONOTONIC ACROSS PROCESS CHURN. A group's CPU, disk and
// energy are not the sum of its live processes' lifetimes (a process exiting
// would make that sum fall, which a rate reads as a reset and a spike).
// Each sample (a scrape, or the daemon's own, Run) adds every process's
// growth since it was last measured, in the group it is in now. A reused pid
// is told from its predecessor by its start time.
//
// ONLY WHAT PREDATES THE COLLECTOR IS NOT COUNTED. A process here at the
// first sample takes a baseline when it is first measured, then or later (an
// Emacs whose stream stood only after it, its WebKit processes), so every
// counter starts from zero. Any other process counts all it has used when it
// is first measured, and a process some samples could not measure counts its
// growth over that gap when it is measured again.
//
// A GROUP'S CPU IS ITS PROCESSES' OWN. What a process's reaped children used
// (Usage.ChildCPUSeconds) is its tools', never its own, so `daemon` is the
// daemon alone. That time is read because a tool that starts and exits
// between two samples is known only from it.
//
// NOTHING IS COUNTED TWICE. A process is measured itself until its parent
// reaps it, and an exited one keeps its group until then. Once it is reaped,
// what was counted for it is owed (ledger) against its parent's
// reaped-children time, which holds it from the same sample on (measurement),
// and only the remainder is new.
//
// WHAT NO PARENT OF OURS REAPED IS ONLY COUNTED UP TO ITS LAST SAMPLE. An
// orphan is reaped by the service manager, and a process killed before it
// reaped its children never shows their time. What was counted for one that
// left in the same sample as its parent is then owed though it was not
// reaped, so as much of that sample's growth is taken for it and not counted.
type Collector struct {
	deps   Deps
	causes causelog.Tracker

	// sampling serializes whole process reads, the scrape's and the
	// daemon's own (Run): two reads folding into the counters out of order
	// would count the growth between them twice. Latest takes only mu, so a
	// popup never waits on a read. It is held by its one slot, so a loop told
	// to stop leaves the wait for another's read (sample).
	sampling chan struct{}

	mu sync.Mutex
	// seen is every process a sample put in a group that is still here.
	seen map[int]pidState
	// owed is what was counted for the children of each process that left
	// while it could not be measured, or since it last was.
	owed map[int]ledger
	// predates is every process here at the first sample and still here;
	// nil before that sample.
	predates presence
	// last is every process here at the last sample, measured or not.
	last presence
	// unreadable is every process the last sample found still here though
	// the kernel said its usage was gone: one that was exiting.
	unreadable map[int]bool
	totals     map[Group]*totals
	// latest is the last sample's per-group footprints, for the rail's memory
	// popups (memorypopup), which read it between samples.
	latest Snapshot
	// sampled is whether any sample has run.
	sampled bool
	// hostBase is each CPU mode's host total at the first host read, so the
	// host's CPU counts from the daemon's start like every other counter
	// here: a counter since the host's boot read as all of the host's
	// history the first time a new run's series was queried.
	hostBase map[string]float64

	cpu, read, write, energy             *prometheus.Desc
	resident, footprint, threads, fds    *prometheus.Desc
	count                                *prometheus.Desc
	hostCPU, hostMemory, hostMemoryTotal *prometheus.Desc
	hostPressure, hostDiskFree           *prometheus.Desc
	hostDiskTotal, hostOnBattery         *prometheus.Desc
	hostOpenFiles, hostOpenFilesLimit    *prometheus.Desc
}

// New builds a collector.
func New(deps Deps) (*Collector, error) {
	if deps.Reader == nil || deps.Self <= 0 || deps.Peer == nil || deps.SockDir == "" || deps.HolderDir == "" || deps.DiskPath == "" || deps.OnBattery == nil || deps.Log == nil {
		return nil, errors.New("procmetrics: a reader, the service's own pid, the host, the socket directory, a disk path, a power source and a logger are required")
	}
	labels := []string{"process", "workspace", "tool"}
	desc := func(name, help string, l []string) *prometheus.Desc { return prometheus.NewDesc(name, help, l, nil) }
	return &Collector{
		deps:            deps,
		sampling:        make(chan struct{}, 1),
		seen:            map[int]pidState{},
		owed:            map[int]ledger{},
		totals:          map[Group]*totals{},
		hostBase:        map[string]float64{},
		cpu:             desc("zettel_process_cpu_seconds_total", "CPU seconds (user and system) a group of Zettel processes used themselves; what children they reaped used is their tools' group's.", labels),
		read:            desc("zettel_process_disk_read_bytes_total", "Bytes a group read from disk since the daemon started.", labels),
		write:           desc("zettel_process_disk_written_bytes_total", "Bytes a group wrote to disk since the daemon started.", labels),
		energy:          desc("zettel_process_energy_joules_total", "Energy the kernel attributes to a group since the daemon started (macOS only: Linux attributes none).", labels),
		resident:        desc("zettel_process_resident_bytes", "Resident memory of a group's live processes.", labels),
		footprint:       desc("zettel_process_footprint_bytes", "Physical footprint (compressed and swapped included) of a group's live processes.", labels),
		threads:         desc("zettel_process_threads", "Threads in a group's live processes.", labels),
		fds:             desc("zettel_process_open_fds", "Open file descriptors in a group's live processes.", labels),
		count:           desc("zettel_process_count", "Live processes in a group.", labels),
		hostCPU:         desc("zettel_host_cpu_seconds_total", "CPU seconds every processor spent in each mode since the daemon started.", []string{"mode"}),
		hostMemory:      desc("zettel_host_memory_bytes", "Physical memory by state.", []string{"state"}),
		hostMemoryTotal: desc("zettel_host_memory_total_bytes", "All physical memory.", nil),
		hostPressure:    desc("zettel_host_memory_pressure", "The kernel's memory pressure level: 1 normal, 2 warning, 4 critical (macOS only).", nil),
		hostDiskFree:    desc("zettel_host_disk_free_bytes", "Free bytes on the volume holding the state root.", nil),
		hostDiskTotal:   desc("zettel_host_disk_total_bytes", "Size of the volume holding the state root.", nil),
		hostOnBattery:   desc("zettel_host_on_battery", "1 while the host runs on battery, 0 on AC.", nil),

		hostOpenFiles:      desc("zettel_host_open_files", "Files every process on the host holds open together.", nil),
		hostOpenFilesLimit: desc("zettel_host_open_files_limit", "Files the kernel lets the host hold open: at the limit every open and accept fails.", nil),
	}, nil
}

// Describe implements prometheus.Collector.
func (c *Collector) Describe(ch chan<- *prometheus.Desc) {
	for _, d := range []*prometheus.Desc{
		c.cpu, c.read, c.write, c.energy, c.resident, c.footprint, c.threads, c.fds, c.count,
		c.hostCPU, c.hostMemory, c.hostMemoryTotal, c.hostPressure, c.hostDiskFree, c.hostDiskTotal, c.hostOnBattery,
		c.hostOpenFiles, c.hostOpenFilesLimit,
	} {
		ch <- d
	}
}

// Collect implements prometheus.Collector. Every read that fails for a
// reason other than a process exiting is recorded once per cause and omits
// only what it would have measured.
func (c *Collector) Collect(ch chan<- prometheus.Metric) {
	c.collectProcesses(ch)
	c.collectHost(ch)
	c.collectPower(ch)
}

// gauges are a group's point-in-time sums.
type gauges struct {
	resident, footprint uint64
	threads, fds, count int
	// fdsUnread is set when the descriptors of any process of the group
	// could not be read: fds is then short, and is not served.
	fdsUnread bool
}

// Snapshot is one sample's physical footprint per group: what the rail's
// memory popups draw.
type Snapshot struct {
	// Footprints holds every group a live process was in, summed. A tools
	// group is one figure here, its Tool left empty.
	Footprints map[Group]uint64
	// Failed is set when the sample could not list the host's processes, so
	// it measured nothing; Footprints is then empty.
	Failed error
}

// Latest answers the latest sample's snapshot, false before the first one.
// The figures are at most SampleEvery old (Run), fresher while the metrics
// store scrapes.
func (c *Collector) Latest() (Snapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest, c.sampled
}

// SampleEvery is how often the daemon samples its processes itself (Run).
const SampleEvery = time.Minute

// Run samples the processes once at once and then every SampleEvery until
// ctx ends, answering ctx.Err(). THE POPUPS' FIGURES ARE THE DAEMON'S OWN:
// they never wait on the metrics store's first scrape, nor go stale while it
// is down or before a successor's target is scraped. One sample is a kernel
// read of the host's process table, the same read every scrape makes.
func (c *Collector) Run(ctx context.Context, clk clock.Clock) error {
	return clock.Repeat(ctx, clk, 0, SampleEvery, func(ctx context.Context) { c.sample(ctx) })
}

func (c *Collector) collectProcesses(ch chan<- prometheus.Metric) {
	// A scrape has no context of its own (prometheus.Collector).
	sums, snapshot, ok := c.sample(context.Background())
	if !ok {
		return
	}
	groups := make([]Group, 0, len(snapshot))
	for g := range snapshot {
		groups = append(groups, g)
	}
	sort.Slice(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		return cmp.Or(cmp.Compare(a.Process, b.Process), cmp.Compare(a.Workspace, b.Workspace), cmp.Compare(a.Tool, b.Tool)) < 0
	})
	measuresEnergy := c.deps.Reader.Platform().MeasuresEnergy
	for _, g := range groups {
		t, s := snapshot[g], sums[g]
		lv := []string{g.Process, g.Workspace, string(g.Tool)}
		ch <- prometheus.MustNewConstMetric(c.cpu, prometheus.CounterValue, t.cpu, lv...)
		ch <- prometheus.MustNewConstMetric(c.read, prometheus.CounterValue, t.read, lv...)
		ch <- prometheus.MustNewConstMetric(c.write, prometheus.CounterValue, t.write, lv...)
		if measuresEnergy {
			ch <- prometheus.MustNewConstMetric(c.energy, prometheus.CounterValue, t.energy, lv...)
		}
		// AN ABSENT EMACS HAS NO GAUGE, and nor do its web pages
		// (absentWhenGone). Its counters stay: they say what was used, and
		// ending them would count all of it again once it is back.
		if s.count == 0 && absentWhenGone[g.Process] {
			continue
		}
		ch <- prometheus.MustNewConstMetric(c.resident, prometheus.GaugeValue, float64(s.resident), lv...)
		ch <- prometheus.MustNewConstMetric(c.footprint, prometheus.GaugeValue, float64(s.footprint), lv...)
		ch <- prometheus.MustNewConstMetric(c.threads, prometheus.GaugeValue, float64(s.threads), lv...)
		if !s.fdsUnread {
			ch <- prometheus.MustNewConstMetric(c.fds, prometheus.GaugeValue, float64(s.fds), lv...)
		}
		ch <- prometheus.MustNewConstMetric(c.count, prometheus.GaugeValue, float64(s.count), lv...)
	}
}

// sample reads every Zettel process once, folds the read into the
// counters and the latest snapshot, and answers each group's gauges and a
// copy of its counters; false when the host's processes could not be listed.
//
// THE END OF CTX ENDS THE SAMPLE, wherever it is, with nothing folded in: a
// service told to stop is never held by another's read, by a daemon that does
// not answer (its bound is a whole boot) or by the rest of the process table
// (2026-12-24, a merge gate: the loop ran past its stop bound).
func (c *Collector) sample(ctx context.Context) (map[Group]gauges, map[Group]totals, bool) {
	select {
	case c.sampling <- struct{}{}:
		defer func() { <-c.sampling }()
	case <-ctx.Done():
		return nil, nil, false
	}
	// The daemon can take long to answer, so it is asked before the listing:
	// the kernel's reads below then stand close together.
	host := c.deps.Peer.Processes(ctx)
	if ctx.Err() != nil {
		return nil, nil, false
	}
	pids, err := c.deps.Reader.PIDs()
	if !c.note("list", err) {
		c.mu.Lock()
		c.latest, c.sampled = Snapshot{Failed: err}, true
		c.mu.Unlock()
		return nil, nil, false
	}
	ids := make(map[int]Identity, len(pids))
	here := make(presence, len(pids))
	var identityErr error
	for _, pid := range pids {
		if ctx.Err() != nil {
			return nil, nil, false
		}
		id, err := c.deps.Reader.Identity(pid)
		switch {
		case err == nil:
			ids[pid] = id
			here[pid] = being{start: id.StartUnixMicros, ppid: id.PPID}
		case !errors.Is(err, ErrGone):
			identityErr = err
			// It is taken for what the last sample found under its pid.
			was, listed := c.last[pid]
			if !listed {
				was = being{start: unknownStart}
			}
			here[pid] = was
		}
	}
	c.note("identity", identityErr)
	classified := classify(c.deps.Reader.Platform(), ids, roots{
		self: c.deps.Self, daemon: host.Daemon, emacs: host.Emacs, known: c.knownGroups(host.Daemon, ids),
		sockDir: c.deps.SockDir, holderDir: c.deps.HolderDir,
	}, c.deps.Reader.Args)
	c.note("argv", errors.Join(classified.errs...))
	c.noteUnknownWebKit(classified.unknownWebKit)

	m := measure(ctx, c.deps.Reader, ids, classified.groups, c.ungrouped(classified.groups, here), c.unreadable)
	if ctx.Err() != nil {
		return nil, nil, false
	}
	c.note("usage", m.err)
	c.note("descriptors", m.fdsErr)
	for pid := range m.gone {
		delete(here, pid)
	}
	c.unreadable = m.unreadable

	c.mu.Lock()
	sums := c.account(m, here)
	footprints := make(map[Group]uint64, len(sums))
	for g, s := range sums {
		footprints[Group{Process: g.Process, Workspace: g.Workspace}] += s.footprint
	}
	c.latest, c.sampled = Snapshot{Footprints: footprints}, true
	snapshot := make(map[Group]totals, len(c.totals))
	for g, t := range c.totals {
		snapshot[g] = *t
	}
	c.mu.Unlock()
	return sums, snapshot, true
}

// being is one process here: when it started and what its parent was.
type being struct {
	start int64
	ppid  int
}

// presence is the processes here at one sample, by pid.
type presence map[int]being

// unknownStart is a process here whose identity no sample could read: it is
// alive, but its start is unknown.
const unknownStart = -1

// holds answers whether the process pid started at start is here. An unknown
// start, on either side, counts as the same process, so a failed identity
// read never takes one for gone, nor counts a lifetime again.
func (p presence) holds(pid int, start int64) bool {
	at, ok := p[pid]
	return ok && (at.start == start || at.start == unknownStart || start == unknownStart)
}

// knownGroups answers the group of every process measured before that the
// process table no longer tells: an exited one, whose argv is gone, keeps its
// group until it is reaped, and a daemon that still runs though another now
// answers as the daemon is an outgoing one. While no daemon answers, none is
// known to have been replaced. Called with c.sampling held.
func (c *Collector) knownGroups(daemon int, ids map[int]Identity) map[int]Group {
	known := map[int]Group{}
	for pid, was := range c.seen {
		id, listed := ids[pid]
		if !listed || id.StartUnixMicros != was.start {
			continue
		}
		wasDaemon := was.group.Process == ProcessDaemon || was.group.Process == ProcessDaemonOutgoing
		switch {
		case wasDaemon && daemon != 0 && pid != daemon:
			known[pid] = Group{Process: ProcessDaemonOutgoing}
		case id.Exited:
			known[pid] = was.group
		}
	}
	return known
}

// ungrouped answers the processes an earlier sample put in a group and this
// one puts in none though they were listed: its identity was refused, its
// parent left while the identities were read, or the daemon does not answer.
// Called with c.sampling held.
func (c *Collector) ungrouped(groups map[int]Group, here presence) []Identity {
	var out []Identity
	for pid, was := range c.seen {
		if _, grouped := groups[pid]; !grouped && here.holds(pid, was.start) {
			out = append(out, Identity{PID: pid, PPID: here[pid].ppid, StartUnixMicros: was.start})
		}
	}
	return out
}

// account folds one sample's measured processes into the counters and answers
// each group's gauges; here is every process still here. A group keeps its
// counters after its last process leaves (its gauges read zero, or are absent:
// absentWhenGone), so a workspace's shim restarting continues one series.
// Called with c.mu held.
func (c *Collector) account(m measurement, here presence) map[Group]gauges {
	c.agePredates(here)
	c.oweLeavers(here)
	sums := map[Group]gauges{}
	for pid, now := range m.live {
		t := c.total(now.group)
		prev, known := c.seen[pid]
		known = known && !prev.unread && prev.start == now.start
		if !known {
			// It counts from nothing used.
			prev = pidState{}
		}
		if known || !c.predates.holds(pid, now.start) {
			t.cpu += nonNegative(now.usage.CPUSeconds - prev.usage.CPUSeconds)
			t.read += nonNegative(float64(now.usage.DiskReadBytes) - float64(prev.usage.DiskReadBytes))
			t.write += nonNegative(float64(now.usage.DiskWriteBytes) - float64(prev.usage.DiskWriteBytes))
			t.energy += nonNegative(now.usage.EnergyJoules - prev.usage.EnergyJoules)
			reaped := now.usage.ChildCPUSeconds - prev.usage.ChildCPUSeconds
			for group, seconds := range c.owed[pid].settle(reaped, unsampledOf(now.group)) {
				c.total(group).cpu += seconds
			}
		}
		// A baseline holds what was reaped before it, so either way nothing
		// is owed any more.
		delete(c.owed, pid)
		s := sums[now.group]
		if !now.exited {
			s.resident += now.usage.ResidentBytes
			s.footprint += now.usage.FootprintBytes
			s.threads += now.usage.Threads
			s.fds += now.fds
			s.fdsUnread = s.fdsUnread || now.fdsUnread
			s.count++
		}
		sums[now.group] = s
	}
	c.seen = c.withUnmeasured(m, here)
	c.last = here
	return sums
}

// agePredates drops from predates every process that left, and takes all of
// here at the first sample. Called with c.mu held.
func (c *Collector) agePredates(here presence) {
	if c.predates == nil {
		c.predates = make(presence, len(here))
		for pid, b := range here {
			c.predates[pid] = b
		}
		return
	}
	for pid, was := range c.predates {
		switch {
		case !here.holds(pid, was.start):
			delete(c.predates, pid)
		case was.start == unknownStart:
			c.predates[pid] = here[pid]
		}
	}
}

// total answers group's counters, made at its first use. Called with c.mu
// held.
func (c *Collector) total(group Group) *totals {
	t := c.totals[group]
	if t == nil {
		t = &totals{}
		c.totals[group] = t
	}
	return t
}

// withUnmeasured answers the measured processes and, beside them, every other
// one still here that this sample or an earlier one put in a group. Called
// with c.mu held.
func (c *Collector) withUnmeasured(m measurement, here presence) map[int]pidState {
	live := m.live
	for pid, prev := range c.seen {
		if _, measured := live[pid]; measured || !here.holds(pid, prev.start) {
			continue
		}
		prev.unmeasured = true
		live[pid] = prev
	}
	for pid, group := range m.groups {
		if _, seen := live[pid]; !seen && !m.gone[pid] {
			live[pid] = pidState{group: group, start: m.ids[pid].StartUnixMicros, unmeasured: true, unread: true}
		}
	}
	return live
}

// oweLeavers records what was counted for every process that has left since
// the last sample against the parent that reaped it, each in the group it is
// reaped as, and drops the ledger of every parent that has itself left.
//
// A PARENT THAT LEFT TOO PASSES ITS CHILDREN ON: what was counted for a whole
// tree that ended between two samples is owed by the nearest ancestor still
// here. Who that is comes from the last listing and not from what was
// measured, so a parent no sample could measure yet still owes. The service
// manager is owed its orphans, and as it is never measured, that is never
// settled. Called with c.mu held.
func (c *Collector) oweLeavers(here presence) {
	left := func(pid int) bool {
		was, listed := c.last[pid]
		return listed && !here.holds(pid, was.start)
	}
	owed := make(map[int]ledger, len(c.owed))
	for pid, l := range c.owed {
		if !left(pid) {
			owed[pid] = l
		}
	}
	for pid := range c.last {
		if !left(pid) {
			continue
		}
		was, measured := c.seen[pid]
		if !measured && len(c.owed[pid]) == 0 {
			continue
		}
		parent := c.last[pid].ppid
		// Every step leads to a process that left; the bound ends a loop of
		// parents a reused pid can close.
		for steps := 0; left(parent) && steps < len(c.last); steps++ {
			parent = c.last[parent].ppid
		}
		if _, still := here[parent]; !still || left(parent) {
			continue
		}
		if owed[parent] == nil {
			owed[parent] = ledger{}
		}
		if measured {
			owed[parent].owe(reapedAs(was.group), was.lifetime())
		}
		for group, seconds := range c.owed[pid] {
			owed[parent].owe(group, seconds)
		}
	}
	c.owed = owed
}

func nonNegative(v float64) float64 {
	if v < 0 {
		return 0
	}
	return v
}

func (c *Collector) collectHost(ch chan<- prometheus.Metric) {
	h, err := c.deps.Reader.Host(c.deps.DiskPath)
	if !c.note("host", err) {
		return
	}
	for _, mode := range sortedKeys(h.CPUSeconds) {
		ch <- prometheus.MustNewConstMetric(c.hostCPU, prometheus.CounterValue, c.hostCPUSinceStart(mode, h.CPUSeconds[mode]), mode)
	}
	for _, state := range sortedKeys(h.MemoryBytes) {
		ch <- prometheus.MustNewConstMetric(c.hostMemory, prometheus.GaugeValue, float64(h.MemoryBytes[state]), state)
	}
	ch <- prometheus.MustNewConstMetric(c.hostMemoryTotal, prometheus.GaugeValue, float64(h.MemoryTotalBytes))
	if c.deps.Reader.Platform().MeasuresMemoryPressure {
		ch <- prometheus.MustNewConstMetric(c.hostPressure, prometheus.GaugeValue, float64(h.MemoryPressure))
	}
	ch <- prometheus.MustNewConstMetric(c.hostDiskFree, prometheus.GaugeValue, float64(h.DiskFreeBytes))
	ch <- prometheus.MustNewConstMetric(c.hostDiskTotal, prometheus.GaugeValue, float64(h.DiskTotalBytes))
	ch <- prometheus.MustNewConstMetric(c.hostOpenFiles, prometheus.GaugeValue, float64(h.OpenFiles))
	ch <- prometheus.MustNewConstMetric(c.hostOpenFilesLimit, prometheus.GaugeValue, float64(h.OpenFilesLimit))
}

// hostCPUSinceStart answers mode's host CPU seconds since the first host read
// that carried the mode.
func (c *Collector) hostCPUSinceStart(mode string, total float64) float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	base, ok := c.hostBase[mode]
	if !ok {
		c.hostBase[mode] = total
		return 0
	}
	return nonNegative(total - base)
}

func (c *Collector) collectPower(ch chan<- prometheus.Metric) {
	battery, err := c.deps.OnBattery()
	if !c.note("power", err) {
		return
	}
	v := 0.0
	if battery {
		v = 1
	}
	ch <- prometheus.MustNewConstMetric(c.hostOnBattery, prometheus.GaugeValue, v)
}

// note records a step's failure once per cause and its recovery once,
// answering whether the step succeeded.
func (c *Collector) note(step string, err error) bool {
	return c.causes.Note(step, err, func(cause string) {
		c.deps.Log.Error(Operation, "a process metrics read failed; what it measures is omitted until it succeeds", dlog.Context{"step": step, "error": cause})
	}, func() {
		c.deps.Log.Info(Operation, "a process metrics read succeeds again", dlog.Context{"step": step})
	})
}

// noteUnknownWebKit records, once per set of names, Emacs's WebKit processes
// whose role no WebKit group names: they are measured nowhere until the
// closed set (webkitRoles) names their role.
func (c *Collector) noteUnknownWebKit(names []string) {
	const step = "webkit_role"
	if len(names) == 0 {
		if c.causes.Succeeded(step) {
			c.deps.Log.Info(Operation, "every WebKit process of Emacs's is in a WebKit group again", dlog.Context{"step": step})
		}
		return
	}
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	if c.causes.Failed(step, strings.Join(sorted, ",")) {
		c.deps.Log.Error(Operation, "a WebKit process of Emacs's has a role no WebKit group names; it is measured in no group", dlog.Context{
			"step": step, "names": sorted,
		})
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
