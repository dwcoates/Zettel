package procmetrics

import (
	"path/filepath"
	"strings"

	"zettel/daemon/internal/restarttiming"
)

// Tool is what a tool process is: the `tool` label of a tools group's series,
// a closed set.
type Tool string

// The tools.
const (
	// ToolTests is a test run and everything it runs, whatever program: the
	// runner, the builds of its test binaries, the daemons its tests start.
	ToolTests Tool = "tests"
	// ToolBuilds is a build and everything it runs: a deploy's build steps,
	// the go command, npm, a compiler or a linker.
	ToolBuilds Tool = "builds"
	// ToolGit is git and everything it runs, its hooks included.
	ToolGit Tool = "git"
	// ToolOther is a tool that was read and is none of the above.
	ToolOther Tool = "other"
	// ToolUnsampled is CPU of children that started and exited between two
	// samples, known only from their parent's reaped-children time, or of one
	// first read after it exited, when the argv that would tell a script from
	// another is gone: which program used it is not known.
	ToolUnsampled Tool = "unsampled"
)

// testScripts and buildScripts are the scripts that start a test run and a
// build.
var (
	testScripts  = map[string]bool{"test-all.sh": true, "safe-test-run.sh": true}
	buildScripts = map[string]bool{"build-frontend.sh": true, "build.sh": true}
)

// testRunner is the test runner's binary.
const testRunner = "testrun"

// buildPrograms are the programs that start a build, by process name: the
// compilers and linkers run below one, and belong to it.
var buildPrograms = map[string]bool{
	"go":  true,
	"npm": true, "esbuild": true, "make": true, "buf": true,
	"swift": true, "swift-build": true, "swiftc": true, "xcodebuild": true,
}

// buildNodeScripts are the build programs that run as node: npm says so in
// its process title ("npm ci"), the others by the script node runs.
var buildNodeScripts = map[string]bool{"npm": true, "npm-cli.js": true, "npx-cli.js": true, "vite": true, "vite.js": true, "tsc": true, "esbuild": true}

// scriptRunners are the programs that run a script, or that exec what runs
// one, whose argv names it.
var scriptRunners = map[string]bool{"bash": true, "sh": true, "zsh": true, "env": true, "nice": true}

// toolOf answers what a tool started by a process that is no test run, build
// or git is. The argv is read only for a program that runs others' scripts.
func toolOf(id Identity, argv func(int) []string) Tool {
	namedByArgv := id.Name == nodeName || scriptRunners[id.Name]
	switch {
	case id.Exited && namedByArgv:
		return ToolUnsampled
	case id.Name == testRunner:
		return ToolTests
	case buildPrograms[id.Name]:
		return ToolBuilds
	case id.Name == "git" || strings.HasPrefix(id.Name, "git-"):
		return ToolGit
	case id.Name == nodeName:
		for _, arg := range firstTwo(argv(id.PID)) {
			program, _, _ := strings.Cut(arg, " ")
			if buildNodeScripts[filepath.Base(program)] {
				return ToolBuilds
			}
		}
	case scriptRunners[id.Name]:
		for _, arg := range argv(id.PID) {
			switch script := filepath.Base(arg); {
			case testScripts[script]:
				return ToolTests
			case buildScripts[script]:
				return ToolBuilds
			}
		}
	}
	return ToolOther
}

func firstTwo(args []string) []string { return args[:min(len(args), 2)] }

// toolsOf answers the group of the tools a process of group runs, their Tool
// left for toolOfChild.
func toolsOf(group Group) Group {
	return Group{Process: restarttiming.ToolsOf(group.Process), Workspace: group.Workspace}
}

// toolOfChild answers what a child of a process of parent's group is: what
// its parent is, when that is a test run, a build or git, so the whole tree
// below one belongs to it; otherwise what own reads of it. The test service
// runs nothing but test runs.
//
// THE SHIMS' TOOLS ARE NOT SPLIT: they are already one group per workspace,
// so a split would multiply every one of their series, and most of them are
// the vendor CLI.
func toolOfChild(parent Group, own func() Tool) Tool {
	switch {
	case restarttiming.ToolsOf(parent.Process) == ProcessShimTools:
		return ""
	case parent.Process == ProcessTests:
		return ToolTests
	case parent.Tool == ToolTests, parent.Tool == ToolBuilds, parent.Tool == ToolGit:
		return parent.Tool
	default:
		return own()
	}
}

// unsampledOf answers the group the CPU of a child no sample saw goes to,
// for a parent of group.
func unsampledOf(group Group) Group {
	out := toolsOf(group)
	out.Tool = toolOfChild(group, func() Tool { return ToolUnsampled })
	return out
}

// reapedAs answers the group a process of group's CPU is in once its parent
// has reaped it: its own when that is a tools group, and otherwise its tools',
// since a reaped shim's time holds its children's too and no longer tells the
// two apart.
func reapedAs(group Group) Group {
	if restarttiming.ToolsOf(group.Process) == group.Process {
		return group
	}
	return unsampledOf(group)
}
