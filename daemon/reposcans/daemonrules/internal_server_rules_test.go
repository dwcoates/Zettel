package daemonrules

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"zettel/daemon/reposcans/internal/repofiles"

	"zettel/daemon/reposcans/internal/sourcescan"
)

// internalServerDir is the package these rules hold, under the daemon module's root.
const internalServerDir = "internal/server"

// TestTheUserRequesterIsSpelledOnce keeps every server test asking as the user
// through userRequester: a second spelling (runtests_test.go's user() was one)
// is a copy to drift.
func TestTheUserRequesterIsSpelledOnce(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange
	names, err := repofiles.Glob("*_test.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}

	// Act
	var offenders []string
	for _, name := range names {
		source, err := repofiles.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if name != "agentapi_helpers_test.go" && strings.Contains(string(source), "WorkspaceRequester_User{") {
			offenders = append(offenders, name)
		}
	}

	// Assert
	if len(offenders) != 0 {
		t.Fatalf("%v spell the user requester by hand; use userRequester", offenders)
	}
}

// TestInterruptAnswersEverySuccessThroughInterruptSucceeded pins that no
// Interrupt site hand-builds its success answer.
func TestInterruptAnswersEverySuccessThroughInterruptSucceeded(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	src, err := repofiles.ReadFile("answers.go")
	if err != nil {
		t.Fatalf("read answers.go: %v", err)
	}

	// Act.
	sites := strings.Count(string(src), "InterruptResponse_Success{")

	// Assert.
	if sites != 1 {
		t.Fatalf("answers.go builds InterruptResponse_Success at %d sites, want only interruptSucceeded", sites)
	}
}

// TestNoTestHandBuildsTheSurfacesDeps fails a test that spells its own Deps
// literal instead of stripping the harness's complete set: a hand-built set
// passes or fails on New's check ORDER rather than on the dependency it names.
func TestNoTestHandBuildsTheSurfacesDeps(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	handBuilt := regexp.MustCompile(`(:= |New\()Deps\{[^}]`)
	files, err := repofiles.Glob("*_test.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	var offenders []string

	// Act.
	for _, file := range files {
		if file == "fakes_test.go" {
			continue
		}
		raw, err := repofiles.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if handBuilt.MatchString(string(raw)) {
			offenders = append(offenders, file)
		}
	}

	// Assert.
	if len(offenders) != 0 {
		t.Fatalf("hand-built Deps literals in %v; strip the harness's set with withoutDep", offenders)
	}
}

// pairedSinks is one place a test wires one logger as both the daemon-wide and
// the workspace sink of its surfaces: the function it is in, and where.
type pairedSinks struct{ in, at string }

// sinkPairsIn answers every place file pairs one logger as both sinks: a
// fakeSurfaces literal keying global and workspace to one value, or a statement
// list that gives both fields of one target one value. A sink set through a
// fakeSurfaces assertion counts as a pair too: it is half of one whose other
// half is set under another name, where no statement list shows both.
func sinkPairsIn(fset *token.FileSet, file *ast.File) []pairedSinks {
	var pairs []pairedSinks
	for _, decl := range file.Decls {
		in := ""
		if fn, ok := decl.(*ast.FuncDecl); ok {
			in = fn.Name.Name
		}
		found := func(at token.Pos) {
			pairs = append(pairs, pairedSinks{in: in, at: fset.Position(at).String()})
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CompositeLit:
				if literalSinks(n).paired() {
					found(n.Pos())
				}
			case *ast.BlockStmt:
				eachAssignedPair(n.List, found)
			case *ast.CaseClause:
				eachAssignedPair(n.Body, found)
			case *ast.CommClause:
				eachAssignedPair(n.Body, found)
			}
			return true
		})
	}
	return pairs
}

// surfaceSinks is the logger each sink of one surfaces was given, as written,
// keyed by the sink's field name.
type surfaceSinks map[string]string

// give records that the sink named field was given value. A value made in place
// (a call, a literal) is recorded as none, since it is a logger of its own.
func (s surfaceSinks) give(field string, value ast.Expr) {
	if field != "global" && field != "workspace" {
		return
	}
	written := ""
	switch value := value.(type) {
	case *ast.Ident, *ast.SelectorExpr:
		if written = types.ExprString(value); written == "nil" {
			written = ""
		}
	}
	s[field] = written
}

func (s surfaceSinks) paired() bool {
	return s["global"] != "" && s["global"] == s["workspace"]
}

// literalSinks is what a fakeSurfaces literal, or the address of one, gives its
// sinks: none for any other expression.
func literalSinks(expr ast.Expr) surfaceSinks {
	sinks := surfaceSinks{}
	if address, ok := expr.(*ast.UnaryExpr); ok {
		expr = address.X
	}
	lit, ok := expr.(*ast.CompositeLit)
	if !ok {
		return sinks
	}
	if typ, ok := lit.Type.(*ast.Ident); !ok || typ.Name != "fakeSurfaces" {
		return sinks
	}
	for _, elt := range lit.Elts {
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			sinks.give(types.ExprString(kv.Key), kv.Value)
		}
	}
	return sinks
}

// eachAssignedPair hands found every assignment of stmts that completes a pair:
// one leaving both sinks of its target on one logger, counting the literal the
// target was assigned from, or one setting a sink through a fakeSurfaces
// assertion.
func eachAssignedPair(stmts []ast.Stmt, found func(token.Pos)) {
	targets := map[string]surfaceSinks{}
	for _, stmt := range stmts {
		assign, ok := stmt.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) != len(assign.Rhs) {
			continue
		}
		for i, lhs := range assign.Lhs {
			targets[types.ExprString(lhs)] = literalSinks(assign.Rhs[i])
			field, ok := lhs.(*ast.SelectorExpr)
			if !ok || (field.Sel.Name != "global" && field.Sel.Name != "workspace") {
				continue
			}
			if assertsFakeSurfaces(field.X) {
				found(assign.Pos())
				continue
			}
			target := types.ExprString(field.X)
			if targets[target] == nil {
				targets[target] = surfaceSinks{}
			}
			targets[target].give(field.Sel.Name, assign.Rhs[i])
			if targets[target].paired() {
				found(assign.Pos())
			}
		}
	}
}

// assertsFakeSurfaces answers whether expr is a value asserted to be a
// *fakeSurfaces, as an option reaching into the surfaces its harness has.
func assertsFakeSurfaces(expr ast.Expr) bool {
	assertion, ok := expr.(*ast.TypeAssertExpr)
	return ok && assertion.Type != nil && types.ExprString(assertion.Type) == "*fakeSurfaces"
}

// TestOneLoggerIsPairedAsBothSinksOnlyBySurfacesInto keeps every server test
// wiring one logger into both sinks through surfacesInto (logsInto for a
// harness). It wants surfacesInto's own pairing found, so a renamed field
// fails here rather than leaving the rule to match nothing.
func TestOneLoggerIsPairedAsBothSinksOnlyBySurfacesInto(t *testing.T) {
	// Arrange
	var shared int
	var byHand []string

	// Act
	sourcescan.EachSourceIn(t, filepath.Join(sourcescan.DaemonRoot(t), internalServerDir), true, func(fset *token.FileSet, file *ast.File) {
		for _, pair := range sinkPairsIn(fset, file) {
			if pair.in == "surfacesInto" {
				shared++
				continue
			}
			byHand = append(byHand, pair.at)
		}
	})

	// Assert
	if len(byHand) != 0 {
		t.Errorf("one logger paired as both sinks by hand at %v; use logsInto or surfacesInto", byHand)
	}
	if shared != 1 {
		t.Errorf("surfacesInto pairs its logger at %d places, want 1", shared)
	}
}

func TestSinkPairsIn(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{name: "a literal in an option", body: "_ = func(d *Deps) { d.Log = &fakeSurfaces{global: log, workspace: log} }", want: 1},
		{name: "a logger that is a field", body: "_ = &fakeSurfaces{global: f.log, workspace: f.log}", want: 1},
		{name: "the fields assigned in turn", body: "h.Surfaces.workspace = log\nh.Surfaces.global = log", want: 1},
		{name: "the fields assigned together", body: "h.Surfaces.workspace, h.Surfaces.global = log, log", want: 1},
		{name: "a literal's one sink completed by an assignment", body: "s := &fakeSurfaces{global: log}\ns.workspace = log", want: 1},
		{name: "the fields assigned in a switch case", body: "switch {\ncase on:\ns.workspace, s.global = log, log\n}", want: 1},
		{name: "the fields assigned in a select case", body: "select {\ncase <-c:\ns.workspace, s.global = log, log\n}", want: 1},
		{name: "one sink set through an assertion and the other by its field", body: "h := newHarness(t, func(d *Deps) { d.Log.(*fakeSurfaces).global = log })\nh.Surfaces.workspace = log", want: 1},
		{name: "two loggers in a literal", body: "_ = &fakeSurfaces{global: other, workspace: log}"},
		{name: "two loggers each made by a call", body: "_ = &fakeSurfaces{global: dlog.NewTestLogger(), workspace: dlog.NewTestLogger()}"},
		{name: "two loggers each made by a literal", body: "_ = &fakeSurfaces{global: &recordingLogger{}, workspace: &recordingLogger{}}"},
		{name: "two loggers assigned", body: "h.Surfaces.workspace, h.Surfaces.global = log, other"},
		{name: "one sink in a literal", body: "_ = &fakeSurfaces{global: log}"},
		{name: "one sink assigned", body: "h.Surfaces.workspace = log"},
		{name: "both sinks cleared", body: "h.Surfaces.workspace, h.Surfaces.global = nil, nil"},
		{name: "one sink each of two surfaces", body: "a.workspace = log\nb.global = log"},
		{name: "one sink each of two surfaces held in turn", body: "s := &fakeSurfaces{global: log}\ns = &fakeSurfaces{}\ns.workspace = log"},
		{name: "one sink in each of two closures", body: "func() { h.Surfaces.workspace = log }()\nfunc() { h.Surfaces.global = log }()"},
		{name: "a sink field set through another type's assertion", body: "d.Log.(*otherSurfaces).global = log"},
		{name: "both sinks from one call", body: "s.workspace, s.global = loggers()"},
		{name: "another type's fields of the same names", body: "_ = scope{global: on, workspace: on}"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "x_test.go", "package server\nfunc f() {\n"+tt.body+"\n}", parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}

			// Act
			pairs := sinkPairsIn(fset, file)

			// Assert
			if len(pairs) != tt.want {
				t.Fatalf("pairs = %v, want %d", pairs, tt.want)
			}
			for _, pair := range pairs {
				if pair.in != "f" || !strings.HasPrefix(pair.at, "x_test.go:") {
					t.Fatalf("pair = %+v, want it placed in f of x_test.go", pair)
				}
			}
		})
	}
}

func TestEveryBackgroundCreateIsStartedByStartBackgroundCreate(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Act: the package's own production sources.
	sites := sourcescan.Sites(t, internalServerDir, "s.runBackgroundCreate(")

	// Assert: the one goroutine that runs a create detached lives in
	// startBackgroundCreate, so no op-carrying create can run it apart.
	if !slices.Equal(sites, []string{"workspaces.go"}) {
		t.Fatalf("runBackgroundCreate called from %v, want only startBackgroundCreate in workspaces.go", sites)
	}
}

// TestEveryWrapperAnswersABoundaryFailureThroughTheOneHelper fails a wrapper
// that hand-rolls its own answer instead of sharing boundaryFailure.
func TestEveryWrapperAnswersABoundaryFailureThroughTheOneHelper(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	raw, err := repofiles.ReadFile("requestlog_server.go")
	if err != nil {
		t.Fatalf("read requestlog_server.go: %v", err)
	}
	source := string(raw)

	// Act.
	// A WRAPPER HAS TWO BOUNDARY STEPS: the forward to the daemon serving the
	// workspace (forwardTarget), then its own request's begin, and each one's
	// failure is a boundary failure.
	begins := strings.Count(source, "s.server.beginRequest(")
	forwards := strings.Count(source, "s.server.forwardTarget(")
	shared := strings.Count(source, "boundaryFailure(err)")

	// Assert.
	if begins == 0 || forwards != begins || begins+forwards != shared {
		t.Fatalf("%d wrappers call beginRequest, %d call forwardTarget, and %d answer through boundaryFailure; every boundary step of every wrapper must share the helper", begins, forwards, shared)
	}
	if strings.Contains(source, "connect.CodeInternal") {
		t.Fatal("a wrapper spells its own internal error instead of calling boundaryFailure")
	}
}

func TestEveryEditorPushGoesThroughPushToEditors(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange / Act: only queuePush writes an Emacs stream's addressed queue.
	writes := sourcescan.Sites(t, internalServerDir, "elisp.put(")
	queues := sourcescan.Sites(t, internalServerDir, "s.queuePush(")

	// Assert: a push to the editors is queued by pushToEditors alone. The
	// others address the one stream they hold: attachEditor's two to a stream
	// just attached, and a relay's push crossing from the daemon it relays to.
	if want := []string{"deploy.go"}; !slices.Equal(writes, want) {
		t.Fatalf("Emacs addressed queues are written in %v, want %v (queuePush)", writes, want)
	}
	if want := []string{"deploy.go", "editorrelay.go", "editorrelay.go", "editorrelay.go"}; !slices.Equal(queues, want) {
		t.Fatalf("queuePush call sites = %v, want %v (pushToEditors, attachEditor's two, the relay's crossing push)", queues, want)
	}
}

func TestNoPushToEveryEditorSpellsItsOwnFilter(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Act
	sites := sourcescan.Count(t, internalServerDir, "func(*daemonWatcher) bool { return true }")

	// Assert
	if sites != 0 {
		t.Fatalf("%d push sites spell the every-editor filter inline, want 0: use everyEditor", sites)
	}
}

func TestEveryReloadElispFrameIsBuiltByReloadElispPush(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange / Act: every production site that builds a reload_elisp frame.
	sites := sourcescan.Sites(t, internalServerDir, "WatchDaemonResponse_ReloadElisp{")

	// Assert: reloadElispPush's own, in deploy.go, and no other.
	if strings.Join(sites, ",") != "deploy.go" {
		t.Fatalf("reload_elisp frames built at %v, want only reloadElispPush's in deploy.go; use reloadElispPush", sites)
	}
}

func TestEveryAsyncRunIsBuiltByNewDetachedRun(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Act: the package's own production sources.
	n := sourcescan.Count(t, internalServerDir, "merge.DetachedRun{")

	// Assert: the async run is read off a request in merge.NewDetachedRun
	// alone, so this ingress cannot read it apart from the other.
	if n != 0 {
		t.Fatalf("%d hand-built merge.DetachedRun literals, want every run built by merge.NewDetachedRun", n)
	}
}

// TestEveryClientOnlyStandingTopicGoesThroughOneShape pins that the
// WatchDaemon loop takes each standing topic only one kind of client is told
// (the Emacs-only faults and persistent wifi, the webview-only news digest)
// through standingPush rather than a hand-rolled case of its own.
func TestEveryClientOnlyStandingTopicGoesThroughOneShape(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	src, err := repofiles.ReadFile("streams.go")
	if err != nil {
		t.Fatalf("read streams.go: %v", err)
	}

	// Act.
	calls := strings.Count(string(src), "standingPush(s.log,")
	handRolled := strings.Count(string(src), `"a publisher raised an empty fault set`) +
		strings.Count(string(src), `"a publisher raised an empty persistent-wifi`) +
		strings.Count(string(src), `"a publisher raised an empty news digest`)

	// Assert.
	if calls != 3 || handRolled != 0 {
		t.Fatalf("standingPush call sites = %d (want 3), hand-rolled empty-value records = %d (want 0)", calls, handRolled)
	}
}

// EVERY REF CRITERION RESOLVES THROUGH registeredRef: a handler that resolves
// created_by, parent, caller or login.of_workspace by hand fails here.
func TestFindWorkspacesResolvesEveryWorkspaceRefThroughRegisteredRef(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange
	src, err := repofiles.ReadFile("findworkspaces.go")
	if err != nil {
		t.Fatalf("read the handler: %v", err)
	}

	// Act
	calls := strings.Count(string(src), "registeredRef(byID, ref)")
	byHand := strings.Count(string(src), "byID[ids.WorkspaceID(ref.GetId())]")

	// Assert
	if calls != 4 || byHand != 1 {
		t.Fatalf("registeredRef calls = %d, hand lookups = %d; want all four refs through the helper and its own one lookup", calls, byHand)
	}
}

// TestOnlyPipeStreamCarriesAStreamFromAnotherDaemon keeps every stream carried
// from another daemon on pipeStream, so a forwarded stream and a relayed page
// subscription cannot come to state their target's acceptance differently.
func TestOnlyPipeStreamCarriesAStreamFromAnotherDaemon(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Act
	sites := sourcescan.Sites(t, internalServerDir, ".CallServerStream(")

	// Assert
	if len(sites) != 1 || sites[0] != "forward.go" {
		t.Fatalf("a server stream is opened at another daemon from %v, want only pipeStream in forward.go", sites)
	}
}

func TestAgentSentPromptIsTheOneAgentSentRequest(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Act
	sites := sourcescan.Sites(t, internalServerDir, "Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_AGENT_SENT")

	// Assert
	if len(sites) != 1 || sites[0] != "gather.go" {
		t.Fatalf("an agent-sent SubmitPrompt request is built at %v, want only agentSentPrompt in gather.go", sites)
	}
}

// TestHostReadsAreRecordedThroughOneHelper pins that every host read failure
// in host.go goes through logHostStreamRead: a hand-rolled cancelled-context
// branch beside it is the drift the helper exists to prevent.
func TestHostReadsAreRecordedThroughOneHelper(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	src, err := repofiles.ReadFile("host.go")
	if err != nil {
		t.Fatalf("read host.go: %v", err)
	}

	// Act.
	branches := strings.Count(string(src), "ctxend.Is(")

	// Assert.
	if branches != 1 {
		t.Fatalf("host.go tests ctxend.Is %d times, want once, inside logHostStreamRead", branches)
	}
}

// TestEveryMinimumLevelArmIsSpelledOnlyInTheOneTable fails a second
// hand-kept mapping of the minimum level's arms in the server
// (logscli_test.go holds the CLI to none).
func TestEveryMinimumLevelArmIsSpelledOnlyInTheOneTable(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange
	src, err := repofiles.ReadFile("listlogsites.go")
	if err != nil {
		t.Fatalf("read listlogsites.go: %v", err)
	}

	// Act
	got := strings.Count(string(src), "ListLogSitesMinimumLevel_")

	// Assert
	if got != 4 {
		t.Fatalf("listlogsites.go spells a minimum level arm %d times, want 4, each once in logSitesMinimums", got)
	}
}

// TestPageTestsSubscribeThroughTheHelper keeps every subscription a test
// expects to be accepted on subscribePage, so the accepted path is spelled
// once: a hand-rolled SubscribePage that fails the test on its error is a
// second copy of the helper.
func TestPageTestsSubscribeThroughTheHelper(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange
	helperDef := regexp.MustCompile(`(?s)\nfunc subscribePage\(.*?\n\}\n`)
	handRolled := regexp.MustCompile(`if _, err := h\.Client\.SubscribePage\(ctx, connect\.NewRequest\([^;]*?\)\); err != nil \{\n\s*t\.Fatalf`)
	names, err := repofiles.Glob("*_test.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}

	// Act
	var offenders []string
	for _, name := range names {
		source, err := repofiles.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		// The helper's own body is the one spelling the rule allows.
		if handRolled.Match(helperDef.ReplaceAll(source, nil)) {
			offenders = append(offenders, name)
		}
	}

	// Assert
	if len(offenders) != 0 {
		t.Fatalf("%v subscribe a page by hand; use subscribePage", offenders)
	}
}

func TestEveryRefListIsResolvedThroughResolveAllNaming(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange: a loop over refs calling resolveRegisteredNaming is
	// resolveAllNaming written again.
	handRolled := regexp.MustCompile(`for _, ref := range [^\n]*\n[^\n]*resolveRegisteredNaming\(`)
	var offenders []string

	// Act.
	for _, file := range sourcescan.Production(t, internalServerDir) {
		if handRolled.Match(file.Source) && file.Name != "workspaces.go" {
			offenders = append(offenders, file.Name)
		}
	}
	occurrences := 0
	for _, file := range sourcescan.Production(t, internalServerDir) {
		occurrences += len(handRolled.FindAll(file.Source, -1))
	}

	// Assert: the one loop left is resolveAllNaming's own.
	if len(offenders) != 0 || occurrences != 1 {
		t.Fatalf("hand-rolled ref loops in %v (%d in all), want only resolveAllNaming's", offenders, occurrences)
	}
}

// TestNoAccessorHandRollsPerWorkspace pins that every server method answering
// a *publish.Topic or *publish.Events for a workspace is a bare call of
// perWorkspace, so no accessor reimplements the lock-and-mint by hand.
func TestNoAccessorHandRollsPerWorkspace(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	fset := sourcescan.Files()
	checked := 0

	// Act and Assert.
	for _, f := range sourcescan.Production(t, internalServerDir) {
		name, src := f.Name, f.Source
		file, err := f.Parse()
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil || fn.Type.Results == nil || len(fn.Type.Results.List) != 1 {
				continue
			}
			result := string(src[fset.Position(fn.Type.Results.Pos()).Offset:fset.Position(fn.Type.Results.End()).Offset])
			params := fn.Type.Params.List
			if !strings.HasPrefix(result, "*publish.") || len(params) != 1 ||
				string(src[fset.Position(params[0].Type.Pos()).Offset:fset.Position(params[0].Type.End()).Offset]) != "ids.WorkspaceID" {
				continue
			}
			checked++
			body := string(src[fset.Position(fn.Body.Lbrace).Offset+1 : fset.Position(fn.Body.Rbrace).Offset])
			if !strings.HasPrefix(strings.TrimSpace(body), "return perWorkspace(s, s.") || len(fn.Body.List) != 1 {
				t.Errorf("%s: %s hand-rolls a per-workspace accessor; call perWorkspace", name, fn.Name.Name)
			}
		}
	}
	if checked == 0 {
		t.Fatal("the scan found no per-workspace accessor, so it checks nothing")
	}
}

// THE CARD VERBS SHARE ONE PROLOGUE (askRow): a handler that decodes its row by
// hand drifts from the others' refusals, so the source is held to the helper.
func TestEveryCardVerbDecodesItsRowThroughAskRow(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	raw, err := repofiles.ReadFile("answers.go")
	if err != nil {
		t.Fatalf("read answers.go: %v", err)
	}
	src := string(raw)

	// Act / Assert: each card verb calls askRow, and askIDFrom is called only
	// by askRow and by interruptRow, whose refusal arm is the target's own.
	for _, rpc := range []string{"AnswerPermission", "AnswerQuestion", "UpdateQuestionDraft"} {
		body := funcBody(t, src, "func (s *server) "+rpc+"(")
		if !strings.Contains(body, "s.askRow(") || strings.Contains(body, "askIDFrom(") {
			t.Errorf("%s does not decode its row through askRow", rpc)
		}
	}
	if n := strings.Count(src, ":= askIDFrom(rpc"); n != 2 {
		t.Errorf("askIDFrom is called %d times, want 2 (askRow and interruptRow)", n)
	}
}

// funcBody answers the text of the top-level function starting at header, up
// to the next top-level declaration.
func funcBody(t *testing.T, src, header string) string {
	t.Helper()
	start := strings.Index(src, header)
	if start < 0 {
		t.Fatalf("no %q in the source", header)
	}
	rest := src[start+len(header):]
	if end := strings.Index(rest, "\n}\n"); end >= 0 {
		return rest[:end]
	}
	return rest
}

// TestEveryStreamReaderIsAPickOverReceivePush pins that no receive* test
// reader loops over a stream by hand: each one hands receivePush its pick, so
// the skip-until-found loop and its failure message exist once.
func TestEveryStreamReaderIsAPickOverReceivePush(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange
	files, err := repofiles.Glob("*_test.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	var handRolled []string

	// Act
	for _, name := range files {
		file, err := sourcescan.ParseFile(name)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !strings.HasPrefix(fn.Name.Name, "receive") || fn.Name.Name == "receivePush" {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if loop, ok := n.(*ast.ForStmt); ok && callsReceive(loop.Cond) {
					handRolled = append(handRolled, fmt.Sprintf("%s:%s", name, fn.Name.Name))
				}
				return true
			})
		}
	}

	// Assert
	if len(handRolled) != 0 {
		t.Fatalf("readers looping over a stream by hand: %v; hand receivePush a pick instead", handRolled)
	}
}

// callsReceive reports whether EXPR is a `<x>.Receive()` call.
func callsReceive(expr ast.Expr) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Receive"
}

// TestEveryResolutionReadGoesThroughTheRegistryGate fails a resolution that
// reads the registry on its own, outside the gate Close takes: each reads the
// workspace's head through its shared helper (registryHead, or
// resolutionHead, which takes the boundary's handed read or reads through
// registryHead), never the state client directly.
func TestEveryResolutionReadGoesThroughTheRegistryGate(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// readsInside marks the helpers the read itself is written in: their read
	// of the state client is the closure they hand readRegistryValue.
	cases := []struct {
		file, function, helper string
		readsInside            bool
	}{
		{"refuse.go", "resolveRegistered", "s.resolutionHead(", false},
		{"requestlog.go", "beginRequest", "s.registryHead(", false},
		{"refuse.go", "resolutionHead", "s.registryHead(", false},
		{"refuse.go", "registryHead", "readRegistryValue(", true},
		{"refuse.go", "registryWorkspace", "readRegistryValue(", true},
		{"refuse.go", "readRegistryValue", "s.readRegistry(", false},
	}
	for _, tc := range cases {
		t.Run(tc.function, func(t *testing.T) {
			// Arrange.
			fset := sourcescan.Files()
			parsed, err := sourcescan.ParseFile(tc.file)
			if err != nil {
				t.Fatalf("parse %s: %v", tc.file, err)
			}
			var body string
			for _, decl := range parsed.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == tc.function {
					raw, readErr := repofiles.ReadFile(tc.file)
					if readErr != nil {
						t.Fatalf("read %s: %v", tc.file, readErr)
					}
					body = string(raw[fset.Position(fn.Body.Pos()).Offset:fset.Position(fn.Body.End()).Offset])
				}
			}
			if body == "" {
				t.Fatalf("%s declares no %s", tc.file, tc.function)
			}

			// Act.
			direct := !tc.readsInside && (strings.Contains(body, "s.deps.DB.Workspace(") || strings.Contains(body, "s.deps.DB.WorkspaceHead("))
			shared := strings.Contains(body, tc.helper)

			// Assert.
			if direct || !shared {
				t.Fatalf("%s: direct registry read %v, shared helper %v; its registry read must go through %s", tc.function, direct, shared, tc.helper)
			}
		})
	}
}

// TestDetachedFailuresMapTheirRefusalOnlyThroughRefuseOnto pins that every
// detached mutation maps its typed refusal through the one helper, so no site
// hand-rolls `asRefusal` then `refuse(...) == nil` and drifts from the others.
func TestDetachedFailuresMapTheirRefusalOnlyThroughRefuseOnto(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	entries, err := repofiles.ReadDir(".")
	if err != nil {
		t.Fatalf("read the package: %v", err)
	}

	// Act.
	var offenders []string
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := repofiles.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, line := range strings.Split(string(src), "\n") {
			if strings.Contains(line, "s.refuse(") && strings.Contains(line, "== nil") && !strings.Contains(line, "return s.refuse(") {
				offenders = append(offenders, name+": "+strings.TrimSpace(line))
			}
		}
	}

	// Assert.
	if len(offenders) > 0 {
		t.Fatalf("hand-rolled typed-refusal mapping, use refuseOnto: %v", offenders)
	}
}

// TestNoResolutionFailureIsRenderedThroughFail fails a handler that renders a
// workspace resolution's error through fail. resolveRef already recorded that
// error where it was decided, and a cancelled caller is no failure, so fail's
// ERROR re-recorded it and named the caller leaving a daemon failure (an
// OpenFeed cancelled during the 0.439.1 handover). failResolution, endStream
// and answerResolution are the renderings that know both.
func TestNoResolutionFailureIsRenderedThroughFail(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	files := sourcescan.Production(t, internalServerDir)
	fset := sourcescan.Files()
	var sites, offenders []string

	// Act.
	for _, file := range files {
		parsed, parseErr := file.Parse()
		if parseErr != nil {
			t.Fatalf("parse %s: %v", file.Name, parseErr)
		}
		ast.Inspect(parsed, func(n ast.Node) bool {
			block, ok := n.(*ast.BlockStmt)
			if !ok {
				return true
			}
			for i, stmt := range block.List {
				if !resolvesAWorkspace(stmt) || i+1 == len(block.List) {
					continue
				}
				site := fset.Position(stmt.Pos()).String()
				sites = append(sites, site)
				ast.Inspect(block.List[i+1], func(m ast.Node) bool {
					if call, ok := m.(*ast.CallExpr); ok {
						if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "fail" {
							offenders = append(offenders, site)
						}
					}
					return true
				})
			}
			return true
		})
	}

	// Assert.
	if len(sites) == 0 {
		t.Fatal("found no workspace resolution call site; the scan no longer matches the code")
	}
	if len(offenders) != 0 {
		t.Fatalf("these resolutions render their error through fail, want failResolution: %v", offenders)
	}
}

// resolvesAWorkspace reports whether stmt assigns the answer of s.resolveRef or
// s.resolveRegistered.
func resolvesAWorkspace(stmt ast.Stmt) bool {
	assign, ok := stmt.(*ast.AssignStmt)
	if !ok || len(assign.Rhs) != 1 {
		return false
	}
	call, ok := assign.Rhs[0].(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "resolveRef" || sel.Sel.Name == "resolveRegistered")
}

// TestEveryWrapperIsOneCallToTheSharedBoundary fails a wrapper that hand-rolls
// its own boundary instead of delegating through serveUnary or serveStream.
func TestEveryWrapperIsOneCallToTheSharedBoundary(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	raw, err := repofiles.ReadFile("requestlog_server.go")
	if err != nil {
		t.Fatalf("read requestlog_server.go: %v", err)
	}
	source := string(raw)

	// Act.
	wrappers := strings.Count(source, "func (s *requestLoggingServer) ")
	shared := strings.Count(source, "return serveUnary(s, ctx, ") + strings.Count(source, "return serveStream(s, ctx, ")

	// Assert.
	if wrappers == 0 || wrappers != shared {
		t.Fatalf("%d wrappers and %d delegate through serveUnary or serveStream; every wrapper must", wrappers, shared)
	}
	if got := strings.Count(source, "s.server.beginRequest("); got != 2 {
		t.Fatalf("beginRequest is called %d times, want once in each shared boundary", got)
	}
}

// EVERY STOP THAT TOOK A PROMPT BACK ANSWERS THROUGH rolledBackUnanswered, so
// a hand-built rolled_back_unanswered arm in the server's source fails here.
func TestEveryRolledBackUnansweredAnswerIsBuiltByTheHelper(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	entries, err := repofiles.ReadDir(".")
	if err != nil {
		t.Fatalf("read the server's source: %v", err)
	}
	var builds int

	// Act.
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		raw, err := repofiles.ReadFile(e.Name())
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		builds += strings.Count(string(raw), "&zettelv1.InterruptSuccess_RolledBackUnanswered{")
	}

	// Assert.
	if builds != 1 {
		t.Fatalf("the rolled_back_unanswered arm is built %d times, want once, in rolledBackUnanswered", builds)
	}
}

// EVERY PROMPT HANDED BACK TO THE COMPOSER IS BUILT BY composerWords, so a
// hand-built handback in the server's source fails here.
func TestEveryComposerHandbackIsBuiltByTheHelper(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	entries, err := repofiles.ReadDir(".")
	if err != nil {
		t.Fatalf("read the server's source: %v", err)
	}
	var handbacks, helped int

	// Act.
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		raw, err := repofiles.ReadFile(e.Name())
		if err != nil {
			t.Fatalf("read %s: %v", e.Name(), err)
		}
		src := string(raw)
		handbacks += strings.Count(src, "&zettelv1.RollBackSuccess{") + strings.Count(src, "&zettelv1.InterruptRolledBackUnanswered{")
		helped += strings.Count(src, "&zettelv1.RollBackSuccess{Prompt: composerWords(") +
			strings.Count(src, "&zettelv1.InterruptRolledBackUnanswered{Prompt: composerWords(")
	}

	// Assert.
	if handbacks != 2 || helped != handbacks {
		t.Fatalf("composer handbacks = %d, built by composerWords = %d; want 2, both by composerWords", handbacks, helped)
	}
}

// THE TEST ENDPOINTS RESOLVE THEIR WORKTREE ONE WAY: through testWorktreeOf,
// never a hand-rolled resolve and script read of their own.
func TestTheTestEndpointsResolveThroughTestWorktreeOf(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	for _, file := range []string{"runtests.go", "runredundancy.go"} {
		// Arrange
		src, err := repofiles.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		body := string(src)
		if file == "runtests.go" {
			body = body[:strings.Index(body, "func (s *server) testWorktreeOf(")]
		}

		// Act
		handRolled := strings.Contains(body, "s.resolveRef(") || strings.Contains(body, "testScriptOf(")

		// Assert
		if handRolled || !strings.Contains(body, "s.testWorktreeOf(") {
			t.Fatalf("%s resolves its worktree by hand; use testWorktreeOf", file)
		}
	}
}

// TestEveryClickSelectsThroughSelectClicked pins that each click handler that
// selects (bubble, answer, entry, and a branch of an older response) selects
// through selectClicked, so none hand-rolls the lock and the store.
func TestEveryClickSelectsThroughSelectClicked(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	src, err := repofiles.ReadFile("select_feed_row.go")
	if err != nil {
		t.Fatalf("read select_feed_row.go: %v", err)
	}

	// Act.
	calls := strings.Count(string(src), "s.selectClicked(")
	builds := strings.Count(string(src), "selectionOf(kind, row,")

	// Assert: four handlers call it, and only it builds a clicked selection.
	if calls != 4 || builds != 1 {
		t.Fatalf("select_feed_row.go calls selectClicked %d times and builds a clicked selection %d times, want 4 and 1", calls, builds)
	}
}

// TestEveryEndingStreamServesThroughServeThenEnd pins that no stream re-spells
// serveThenEnd: outside it, endStandingStream is called only by the page's own
// drain and the host stream, whose endings follow work of their own, and a
// body that ends its own stream does it through endOwnStream.
func TestEveryEndingStreamServesThroughServeThenEnd(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Act.
	sites := sourcescan.Sites(t, internalServerDir, "\tendStandingStream(s, ")
	// A call matches whether or not its answer is used; the declaration, whose
	// name its type parameter follows, does not.
	sends := sourcescan.Sites(t, internalServerDir, "sendStandingEnding(")
	ended := sourcescan.Sites(t, internalServerDir, "return errStreamEnded")

	// Assert: the lifetime's ending is serveThenEnd's and the host stream's;
	// the page's drain sends its ending through the one sender at the exit
	// and at the hand-off to the successor alike.
	want := []string{"streams.go", "streams.go"}
	if !slices.Equal(sites, want) {
		t.Fatalf("endStandingStream call sites = %v, want %v (serveThenEnd, the host stream)", sites, want)
	}
	if wantSends := []string{"page.go", "streams.go", "streams.go"}; !slices.Equal(sends, wantSends) {
		t.Fatalf("sendStandingEnding call sites = %v, want %v (the page's drain, endStandingStream, endOwnStream)", sends, wantSends)
	}
	if wantEnded := []string{"streams.go"}; !slices.Equal(ended, wantEnded) {
		t.Fatalf("errStreamEnded is answered in %v, want %v (endOwnStream)", ended, wantEnded)
	}
}

// TestEveryHostStreamDialInTheseTestsGoesThroughTheHelpers pins the shared
// shape: a test that opens the workspace's host stream and fails on a dial
// error does it through dialHostStream (which dials through
// dialEditorHostStream, the one site), so a hand-rolled copy fails here.
func TestEveryHostStreamDialInTheseTestsGoesThroughTheHelpers(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	files, err := repofiles.Glob("*_test.go")
	if err != nil {
		t.Fatalf("list the test files: %v", err)
	}
	handRolled := regexp.MustCompile(`h\.Client\.WatchHostWorkspace\(ctx,\s*connect\.NewRequest\(&zettelv1\.WatchHostWorkspaceRequest\{\s*Workspace: ref\(\),?\s*(?:Editor: \w+,?\s*)?\}\)\)\s*if \w+ != nil \{\s*t\.Fatalf`)

	// Act.
	counts := map[string]int{}
	for _, file := range files {
		src, err := repofiles.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if n := len(handRolled.FindAllIndex(src, -1)); n > 0 {
			counts[file] = n
		}
	}

	// Assert: dialEditorHostStream's own body is the one site.
	want := map[string]int{"streams_test.go": 1}
	if !maps.Equal(counts, want) {
		t.Fatalf("hand-rolled host stream dials = %v, want only dialEditorHostStream's own %v; use dialHostStream or openHostStream", counts, want)
	}
}

// TestEveryParticipantEdgeStatesItsHopsThroughOneShape pins the shared shape:
// the hops are recorded only by participantHops.fields and stated to the
// resolvers only by publishParticipants, so a hand-rolled site that reads the
// held counts itself fails here rather than drawing its own connectivity.
func TestEveryParticipantEdgeStatesItsHopsThroughOneShape(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	tests := []struct {
		name   string
		substr string
		want   []string
	}{
		{name: "the hop record", substr: `"web_hop":`, want: []string{"streams.go"}},
		{name: "the footer's hops", substr: "Footer.SetParticipants(", want: []string{"streams.go"}},
		{name: "the topbar's hops", substr: "Topbar.SetParticipants(", want: []string{"streams.go"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			sites := sourcescan.Sites(t, internalServerDir, tt.substr)

			// Assert.
			if !slices.Equal(sites, tt.want) {
				t.Fatalf("%q sites = %v, want %v; read the hops through participantHopsLocked", tt.substr, sites, tt.want)
			}
		})
	}
}

// TestFindTakesSummaryFields fails when the find read maps a stored summary
// to its wire fields by hand instead of through workspaceapi.SummaryFields.
func TestFindTakesSummaryFields(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Act
	callers := sourcescan.Sites(t, internalServerDir, "workspaceapi.SummaryFields(")
	handRolled := sourcescan.Sites(t, internalServerDir, "LongSummary = &")

	// Assert: the find read maps a summary through the one mapping.
	if len(callers) != 1 || callers[0] != "findworkspaces.go" || len(handRolled) != 0 {
		t.Fatalf("SummaryFields sites = %v, hand-rolled = %v; want the find read alone", callers, handRolled)
	}
}

// TestHeldAnswersAreServedOnlyByHeldAnswer pins that no serving test
// hand-rolls heldAnswer's handler again, so the tests of a held answer cannot
// drift apart.
func TestHeldAnswersAreServedOnlyByHeldAnswer(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange
	src, err := repofiles.ReadFile("serving_test.go")
	if err != nil {
		t.Fatalf("read serving_test.go: %v", err)
	}

	// Act
	n := strings.Count(string(src), "_, _ = io.WriteString(w, \"ok\")\n\t\theld.hold()")

	// Assert
	if n != 1 {
		t.Fatalf("held-answer handlers in serving_test.go = %d, want 1 (heldAnswer's own)", n)
	}
}

// TestEveryTextScaleSetValidatesThroughOneCheck pins that each surface's set
// validator calls validateTextScale rather than a check of its own.
func TestEveryTextScaleSetValidatesThroughOneCheck(t *testing.T) {
	sourcescan.InPackage(t, internalServerDir)
	// Arrange.
	source, err := repofiles.ReadFile("validate.go")
	if err != nil {
		t.Fatalf("read validate.go: %v", err)
	}

	// Act.
	shared := regexp.MustCompile(`(?s)func validateSet(Feed|Sidebar)TextScaleRequest\([^)]*\) \*connect\.Error \{\s*return validateTextScale\(`).FindAllSubmatch(source, -1)

	// Assert.
	if len(shared) != 2 {
		t.Fatalf("%d set validators go through validateTextScale, want the feed's and the sidebar's", len(shared))
	}
}
