package procmetrics

import (
	"errors"
	"path/filepath"
	"sort"
	"strings"

	"zettel/daemon/internal/restarttiming"
)

// The process label's values, spelled once in restarttiming, whose resource
// windows name the groups they watch by them.
const (
	ProcessDaemon         = restarttiming.ProcessDaemon
	ProcessDaemonTools    = restarttiming.ProcessDaemonTools
	ProcessDaemonOutgoing = restarttiming.ProcessDaemonOutgoing
	ProcessStore          = restarttiming.ProcessStore
	ProcessSidecar        = restarttiming.ProcessSidecar
	ProcessPersistentWifi = restarttiming.ProcessPersistentWifi
	ProcessWatcher        = restarttiming.ProcessWatcher
	ProcessChessboard     = restarttiming.ProcessChessboard
	ProcessNewsDigest     = restarttiming.ProcessNewsDigest
	ProcessResources      = restarttiming.ProcessResources
	ProcessLogin          = restarttiming.ProcessLogin
	ProcessTests          = restarttiming.ProcessTests
	ProcessLearn          = restarttiming.ProcessLearn
	ProcessLauncher       = restarttiming.ProcessLauncher
	ProcessMetricsStore   = restarttiming.ProcessMetricsStore
	ProcessSocketHolders  = restarttiming.ProcessSocketHolders
	ProcessShim           = restarttiming.ProcessShim
	ProcessShimTools      = restarttiming.ProcessShimTools
	ProcessEmacs          = restarttiming.ProcessEmacs
	// The WebKit processes Emacs is responsible for, by role.
	ProcessWebKitWebContent = restarttiming.ProcessWebKitWebContent
	ProcessWebKitNetworking = restarttiming.ProcessWebKitNetworking
	ProcessWebKitGPU        = restarttiming.ProcessWebKitGPU
)

// webkitRoles maps a WebKit process's role to its group. It is the closed
// set of WebKit groups: a role not named here is no group at all
// (classification.unknownWebKit). Each Platform names its own processes'
// roles (Platform.WebKitRole).
var webkitRoles = map[string]string{
	"WebContent": ProcessWebKitWebContent,
	"Networking": ProcessWebKitNetworking,
	"GPU":        ProcessWebKitGPU,
}

// absentWhenGone are the groups whose gauges have no series while no process of
// theirs is measured: Emacs and the WebKit processes it is responsible for. A
// zero there read as an Emacs with no memory and no files, when what was true
// is that none was measured. Every group of Zettel's own processes reads zero
// instead, since one of those gone is a fact about Zettel.
var absentWhenGone = map[string]bool{
	ProcessEmacs:            true,
	ProcessWebKitWebContent: true,
	ProcessWebKitNetworking: true,
	ProcessWebKitGPU:        true,
}

// serviceNames maps the process name of every service the platform's service
// manager runs to its group. It is a service only when that manager is its
// parent: one a test started is not Zettel's own. The Resource Manager is not
// here: it is this process, known by its pid.
var serviceNames = map[string]string{
	"shim-store":          ProcessStore,
	"shim-claude-sidecar": ProcessSidecar,
	"zettel-wifi":         ProcessPersistentWifi,
	"zettel-watcher":      ProcessWatcher,
	"zettel-chessboard":   ProcessChessboard,
	"zettel-newsdigest":   ProcessNewsDigest,
	"zettel-login":        ProcessLogin,
	"zettel-tests":        ProcessTests,
	"learn":               ProcessLearn,
	"sockethold":          ProcessSocketHolders,
	// Zettel.app's executable; the daemon's own is "zettel".
	"Zettel": ProcessLauncher,
	// Homebrew's name, and the publisher's in its Linux release.
	"victoria-metrics":      ProcessMetricsStore,
	"victoria-metrics-prod": ProcessMetricsStore,
}

const (
	nodeName = "node"
	// holderName is the vendor holder's binary (deploy.VendorHolderBinary
	// names the same one).
	holderName = "vendor-holder"
)

// Group is a set of processes measured together. Workspace is set for a
// shim and its tools only, and Tool for every tools group but the shims'
// (toolOfChild).
type Group struct {
	Process   string
	Workspace string
	Tool      Tool
}

// roots are what classify is told of the processes it cannot tell from the
// process table alone.
type roots struct {
	// self is the Resource Manager, daemon the daemon (0 while it is down),
	// and emacs the Emacs whose stream stands (0 for none).
	self, daemon, emacs int
	// known are the groups of processes measured before that the process
	// table no longer tells (Collector.knownGroups).
	known map[int]Group
	// sockDir is the directory the daemon's shims listen in, and holderDir
	// the one their vendor holders listen in.
	sockDir, holderDir string
}

// classification is one scrape's answer: each Zettel process's group, the
// argv reads that failed for a reason other than the process exiting, and the
// names of Emacs's WebKit processes whose role webkitRoles does not name,
// which are measured in no group.
type classification struct {
	groups        map[int]Group
	errs          []error
	unknownWebKit []string
}

// classify sorts the host's processes into Zettel's groups (see the package
// comment for the rules); platform is the rules of the kernel the identities
// came from.
func classify(platform Platform, ids map[int]Identity, r roots, args func(int) ([]string, error)) classification {
	out := classification{groups: map[int]Group{}}
	// AN EMACS THAT HAS EXITED IS NOBODY: its stream's end has not been
	// observed yet, and a pid it no longer holds names no process of ours.
	emacs := r.emacs
	if id, listed := ids[emacs]; !listed || id.Exited {
		emacs = 0
	}
	argv := func(pid int) []string {
		a, err := args(pid)
		if err != nil {
			if !errors.Is(err, ErrGone) {
				out.errs = append(out.errs, err)
			}
			return nil
		}
		return a
	}
	children := map[int][]int{}
	pids := make([]int, 0, len(ids))
	for pid, id := range ids {
		pids = append(pids, pid)
		children[id.PPID] = append(children[id.PPID], pid)
	}
	sort.Ints(pids)
	c := claims{groups: out.groups, children: children, ids: ids, argv: argv, unnamed: map[int]bool{}}
	var found []int
	for _, pid := range pids {
		id := ids[pid]
		role, webkit := platform.WebKitRole(ids, id, emacs)
		service := serviceNames[id.Name]
		known, isKnown := r.known[pid]
		switch {
		case pid == r.self:
			out.groups[pid] = Group{Process: ProcessResources}
		case r.daemon != 0 && pid == r.daemon:
			out.groups[pid] = Group{Process: ProcessDaemon}
		case isKnown:
			out.groups[pid] = known
		case emacs != 0 && pid == emacs:
			out.groups[pid] = Group{Process: ProcessEmacs}
		case service != "" && platform.ServiceParent(ids, id.PPID):
			out.groups[pid] = Group{Process: service}
		case emacs != 0 && webkit:
			group, ok := webkitRoles[role]
			if !ok {
				out.unknownWebKit = append(out.unknownWebKit, id.Name)
				c.unnamed[pid] = true
				continue
			}
			out.groups[pid] = Group{Process: group}
		case id.Name == nodeName || id.Name == holderName:
			a := argv(pid)
			if ws, ok := shimWorkspace(a, r.sockDir); ok {
				out.groups[pid] = Group{Process: ProcessShim, Workspace: ws}
			} else if ws, ok := socketWorkspace(a, "--socket", r.holderDir, ""); ok {
				out.groups[pid] = Group{Process: ProcessShimTools, Workspace: ws}
			}
		}
		if _, classified := out.groups[pid]; classified {
			found = append(found, pid)
		}
	}
	// EVERY OTHER DESCENDANT IS A TOOL OF ITS NEAREST ANCESTOR found above:
	// a shim the daemon spawned keeps its own tools, whichever is claimed
	// first, because no claim descends into a classified process.
	for _, pid := range found {
		c.descendantsOf(pid)
	}
	return out
}

// claims puts descendants in their ancestors' tools groups.
type claims struct {
	groups   map[int]Group
	children map[int][]int
	ids      map[int]Identity
	argv     func(int) []string
	// unnamed are the WebKit processes whose role no group names: they and
	// what they run are measured in no group, so none is claimed.
	unnamed map[int]bool
}

// descendantsOf puts every unclassified descendant of parent in the group of
// its tools, without descending into an already classified one (a shim under
// the daemon).
func (c claims) descendantsOf(parent int) {
	for _, child := range c.children[parent] {
		if _, classified := c.groups[child]; classified || c.unnamed[child] {
			continue
		}
		group := toolsOf(c.groups[parent])
		group.Tool = toolOfChild(c.groups[parent], func() Tool { return toolOf(c.ids[child], c.argv) })
		c.groups[child] = group
		c.descendantsOf(child)
	}
}

// shimWorkspace answers the workspace a shim's argv serves: the name of the
// socket it listens on in sockDir, `<workspace>[.nN].sock`.
func shimWorkspace(argv []string, sockDir string) (string, bool) {
	return socketWorkspace(argv, "--listen", sockDir, ".sock")
}

// socketWorkspace answers the workspace that the socket argv names under flag
// belongs to, when that socket is in dir and named with suffix: the socket's
// name up to its first dot.
func socketWorkspace(argv []string, flag, dir, suffix string) (string, bool) {
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] != flag {
			continue
		}
		socket := argv[i+1]
		if filepath.Dir(socket) != filepath.Clean(dir) || !strings.HasSuffix(socket, suffix) {
			return "", false
		}
		ws, _, _ := strings.Cut(filepath.Base(socket), ".")
		return ws, ws != ""
	}
	return "", false
}
