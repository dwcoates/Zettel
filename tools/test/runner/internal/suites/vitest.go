package suites

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"zettel/testrun/internal/command"
	"zettel/testrun/internal/cover"
	"zettel/testrun/internal/gotest"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/sched"
	"zettel/testrun/internal/unitout"
	"zettel/testrun/roster"
)

// vitestEntry is the vitest program a package installs, relative to the
// package's directory.
const vitestEntry = "node_modules/vitest/vitest.mjs"

// vitestArgv is the command line of the package's own vitest with ARGS, run
// in the package's directory. It starts vitest's program directly: npx boots
// npm first, a fifth of a CPU-second a start and about half of a listing's wall
// time (2026-12-23, five listings each way, interleaved: 0.46-0.57 CPU-s
// through npx, 0.26-0.35 without).
func vitestArgv(args ...string) []string {
	return append([]string{"node", vitestEntry}, args...)
}

// namedFilesEntry starts a package's vitest on exactly the files it is named,
// relative to the checkout.
const namedFilesEntry = "tools/test/runner/vitest/named-files.mjs"

// vitestRunArgv is the command line of a unit's `vitest run` with ARGS, which
// end with its test files. Vitest itself would list every directory of the
// package to find them, and so make each a part of every file's reuse key
// (tools/test/runner/vitest/named-files.mjs). A unit's profile refuses such a listing.
func vitestRunArgv(repo string, args ...string) []string {
	return append([]string{"node", filepath.Join(repo, filepath.FromSlash(namedFilesEntry)), "run"}, args...)
}

// VitestFilesUnder lists a package's test files under CONFIG ("" is its
// default config), as paths relative to the package, after making its npm
// deps satisfy the lockfile through the one sanctioned path
// (tools/build/ensure-deps.sh).
func VitestFilesUnder(module, dir, config string) ([]string, error) {
	if err := ensureNpmDeps(module, dir); err != nil {
		return nil, err
	}
	argv := vitestArgv("list", "--filesOnly", "--json")
	if config != "" {
		argv = append(argv, "--config", config)
	}
	out, err := command.Output(command.Call{
		What: "list the vitest files of " + dir, Limit: vitestFilesLimit,
		Dir: dir, Env: os.Environ(), Name: argv[0], Args: argv[1:],
	})
	if err != nil {
		return nil, fmt.Errorf("suites: %w", err)
	}
	return parseVitestList(dir, out)
}

// parseVitestList reads `vitest list --filesOnly --json`: every test file,
// answered relative to the package dir and sorted.
func parseVitestList(dir string, out []byte) ([]string, error) {
	var entries []struct {
		File string `json:"file"`
	}
	if err := json.Unmarshal(out, &entries); err != nil {
		return nil, fmt.Errorf("suites: vitest list in %s printed no file list: %w", dir, err)
	}
	var files []string
	for _, e := range entries {
		rel, err := unitout.Under(dir, e.File)
		if err != nil {
			return nil, err
		}
		files = append(files, rel)
	}
	sort.Strings(files)
	return files, nil
}

// TypecheckSlots is a vitest suite's typecheck width.
const TypecheckSlots = 2

// KnipSlots is a vitest suite's knip width. MEASURED (2026-11-14, Low Power,
// three runs over the webapp and the shim): user+sys over wall came to 1.5-1.7
// cores, the work of node's compiler thread and GC, so it holds two slots.
const KnipSlots = 2

// vitestUnits is the typecheck, knip and the test files split into chunks. Coverage
// adds chunk blobs and their merged report only when explicitly requested.
func vitestUnits(l Layout, s roster.Suite) (Units, error) {
	dir := l.resolve(s.Path)
	files, err := VitestFilesUnder(l.Repo, dir, s.VitestConfig)
	if err != nil {
		return Units{}, err
	}
	if len(files) == 0 {
		return Units{}, fmt.Errorf("suites: %s lists no test files under %s", s.Name, dir)
	}
	if err := checkVitestOwnership(s, files); err != nil {
		return Units{}, err
	}
	batches, err := vitestBatches(s, dir, files, "")
	if err != nil {
		return Units{}, err
	}
	u, err := vitestUnitsForBatches(l, s, dir, batches)
	if err != nil || s.IntegrationConfig == "" {
		return u, err
	}
	ifiles, err := VitestFilesUnder(l.Repo, dir, s.IntegrationConfig)
	if err != nil {
		return Units{}, err
	}
	if len(ifiles) == 0 {
		return Units{}, fmt.Errorf("suites: %s lists no test files under %s's %s", s.Name, dir, s.IntegrationConfig)
	}
	// The integration batches' areas carry IntegrationAreaPrefix, so no batch
	// shares a unit name with a unit-config batch of the same area.
	ibatches, err := vitestBatches(s, dir, ifiles, IntegrationAreaPrefix)
	if err != nil {
		return Units{}, err
	}
	splits, err := vitestIntegrationSplits(l, s, dir, ibatches)
	if err != nil {
		return Units{}, err
	}
	if build, ok := vitestIntegrationBuild(s, dir); ok {
		u.Atomic = append(u.Atomic, build)
		for i := range splits {
			splits[i].Deps = append(splits[i].Deps, build.ID)
		}
	}
	u.Splits = append(u.Splits, splits...)
	return u, nil
}

// checkVitestOwnership refuses FILES (suite s's, relative to its package)
// that stray from the directory a suite owns: a suite with its own config
// (roster.Suite.VitestDir) runs only files inside its directory, and any other
// suite none inside the directory of a suite of its package that has one, so
// a file is one suite's alone and a selection of it reaches that suite.
func checkVitestOwnership(s roster.Suite, files []string) error {
	var stray []string
	for _, f := range files {
		if s.VitestConfig != "" {
			if !s.OwnsVitestFile(f) {
				stray = append(stray, f)
			}
			continue
		}
		for _, other := range roster.Suites {
			if other.Kind == roster.Vitest && other.Path == s.Path && other.Name != s.Name && other.OwnsVitestFile(f) {
				stray = append(stray, f+" ("+other.Name+"'s)")
			}
		}
	}
	switch {
	case len(stray) == 0:
		return nil
	case s.VitestConfig != "":
		return fmt.Errorf("suites: %s's %s runs files outside its directory %s: %s", s.Name, s.VitestConfig, s.VitestDir, strings.Join(stray, ", "))
	}
	return fmt.Errorf("suites: %s's %s runs files another suite owns: %s", s.Name, s.UnitConfig(), strings.Join(stray, ", "))
}

// vitestIntegrationBuild is the unit that builds what the suite's integration
// files spawn, when the roster names one.
func vitestIntegrationBuild(s roster.Suite, dir string) (run.Spec, bool) {
	if len(s.IntegrationBuild) == 0 {
		return run.Spec{}, false
	}
	return spec(s.Name+":integration-build", s.Name, dir, s.IntegrationBuild), true
}

// vitestIntegrationSplit is the suite's integration files, run under its
// integration config one worker at a time, exactly as the unit files are. The
// typecheck already covers the package, so it is not repeated here. A
// coverage run has each chunk write istanbul JSON of the files it loaded
// (cover.VitestIntegrationCoverage), which the baseline merges into the suite's
// unit coverage.
func vitestIntegrationSplits(l Layout, s roster.Suite, dir string, batches []FileBatch) ([]Split, error) {
	work := filepath.Join(l.Work, "vitest", s.Name+"-integration")
	if err := os.MkdirAll(filepath.Join(work, "items"), 0o755); err != nil {
		return nil, fmt.Errorf("suites: create %s: %w", work, err)
	}
	reporter := filepath.Join(l.Repo, "tools", "test", "runner", "vitest", "items-reporter.mjs")
	named := func(id string, items []string, byItem map[string][]string) run.Spec {
		names := FlatNames(items, byItem)
		tag := unitTag(id)
		itemsOut := filepath.Join(work, "items", tag+".json")
		argv := vitestRunArgv(l.Repo,
			"--config", s.IntegrationConfig,
			"--maxWorkers=1",
			"--reporter=default", "--reporter="+reporter,
		)
		if l.Coverage {
			argv = append(argv,
				// --isolate as `npm run coverage` passes it: istanbul resets a
				// module's counters after each file, and un-isolated a module
				// shared across files reports nothing for the later ones
				// (src/webapp/vitest.config.ts's coverage note).
				"--isolate",
				"--coverage.enabled", "--coverage.provider=istanbul", "--coverage.reporter=json",
				"--coverage.reportsDirectory="+filepath.Join(cover.VitestIntegrationCoverage(l.Work, s.Name), tag),
			)
		}
		if len(names) > 0 {
			argv = append(argv, "-t", VitestNamePattern(names))
		}
		readsOut := filepath.Join(work, "items", tag+".reads")
		argv = append(argv, vitestReadsFlag(l.Repo))
		env := []string{VitestItemsEnv + "=" + itemsOut,
			VitestReadsEnv + "=" + readsOut, VitestReadsRootEnv + "=" + l.Repo}
		if l.Coverage {
			// A chunk is confined to its own files' inputs, so it reports
			// only what it loaded; the merge adds the rest (the package's
			// vitest.config.ts coverage note).
			env = append(env, CoverageLoadedOnlyEnv+"=1")
		}
		sp := spec(id, s.Name, dir, append(argv, items...), env...)
		sp.Items = func([]byte) (map[string]float64, error) { return unitout.ParseVitestItems(itemsOut, dir, items) }
		vitestTests(&sp, s.Name, dir)
		sp.Profiler = run.NodeProfiler
		sp.Reads = readsOut
		return sp
	}
	chunk := func(id string, items []string) run.Spec { return named(id, items, nil) }
	return batchSplits(VitestIntegrationGroup(s.Name), s.Name, batches, chunk, named), nil
}

// vitestTests reads a vitest unit's tests off the marker lines the items
// reporter writes into its output, which are not part of what the run shows of
// the unit.
func vitestTests(sp *run.Spec, suite, dir string) {
	sp.Tests = func(out []byte, passed bool) ([]unitout.Test, error) {
		return unitout.ParseVitest(suite, dir, out, passed)
	}
	sp.Stream = func() unitout.Reader { return unitout.NewVitestReader(suite, dir) }
	sp.Display = QuietVitestOutput
}

// QuietVitestOutput is a vitest unit's output without the reporter's marker
// lines.
func QuietVitestOutput(out []byte, _ bool) []byte {
	var b bytes.Buffer
	for line := range bytes.SplitAfterSeq(out, []byte("\n")) {
		if unitout.VitestMarkerLine(line) {
			// The reporter starts each marker on a line of its own, so the
			// blank line that leaves goes with it.
			if bytes.HasSuffix(b.Bytes(), []byte("\n\n")) || b.Len() == 1 {
				b.Truncate(b.Len() - 1)
			}
			continue
		}
		b.Write(line)
	}
	return b.Bytes()
}

func vitestUnitsForBatches(l Layout, s roster.Suite, dir string, batches []FileBatch) (Units, error) {
	work := filepath.Join(l.Work, "vitest", s.Name)
	blobs := filepath.Join(work, "blobs")
	dirs := []string{filepath.Join(work, "items")}
	// A suite with its own config reads sources rather than running them, so
	// a coverage run instruments none of its files.
	coverage := l.Coverage && s.VitestConfig == ""
	if coverage {
		dirs = append(dirs, blobs)
	}
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return Units{}, fmt.Errorf("suites: create %s: %w", d, err)
		}
	}
	reporter := filepath.Join(l.Repo, "tools", "test", "runner", "vitest", "items-reporter.mjs")
	if len(batches) == 0 {
		return Units{}, fmt.Errorf("suites: %s has no batch of test files to run", s.Name)
	}
	allChunk := sched.ChunkID(VitestBatchGroup(s.Name, batches[0].Name), 0)
	named := func(id string, items []string, byItem map[string][]string) run.Spec {
		names := FlatNames(items, byItem)
		tag := unitTag(id)
		itemsOut := filepath.Join(work, "items", tag+".json")
		argv := vitestRunArgv(l.Repo)
		if s.VitestConfig != "" {
			argv = append(argv, "--config", s.VitestConfig)
		}
		argv = append(argv, "--maxWorkers=1", "--reporter=default", "--reporter="+reporter)
		if coverage {
			argv = append(argv,
				// Isolated, as the integration chunks are and for their reason.
				"--isolate",
				"--coverage",
				"--coverage.reportsDirectory="+filepath.Join(work, "chunk-coverage", tag),
				"--reporter=blob",
				"--outputFile.blob="+filepath.Join(blobs, tag+".json"),
			)
			// ONE chunk writes the config's reports; every other chunk writes
			// only the JSON the merge reads. Each reports only the files it
			// loaded (CoverageLoadedOnlyEnv), and the merge adds the rest.
			if id != allChunk {
				argv = append(argv, "--coverage.reporter=json")
			}
		}
		if len(names) > 0 {
			argv = append(argv, "-t", VitestNamePattern(names))
		}
		readsOut := filepath.Join(work, "items", tag+".reads")
		argv = append(argv, vitestReadsFlag(l.Repo))
		env := []string{VitestItemsEnv + "=" + itemsOut,
			VitestReadsEnv + "=" + readsOut, VitestReadsRootEnv + "=" + l.Repo}
		if coverage {
			// A chunk is confined to its own files' inputs, so it reports
			// only what it loaded; the merge adds the rest (the package's
			// vitest.config.ts coverage note).
			env = append(env, CoverageLoadedOnlyEnv+"=1")
		}
		sp := spec(id, s.Name, dir, append(argv, items...), env...)
		sp.Items = func([]byte) (map[string]float64, error) { return unitout.ParseVitestItems(itemsOut, dir, items) }
		vitestTests(&sp, s.Name, dir)
		sp.Profiler = run.NodeProfiler
		sp.Reads = readsOut
		return sp
	}
	chunk := func(id string, items []string) run.Spec { return named(id, items, nil) }
	splits := batchSplits(s.Name, s.Name, batches, chunk, named)
	atomic := vitestChecks(l, s, dir)
	if coverage {
		merge := spec(s.Name+":coverage", s.Name, dir, vitestArgv(
			"run", "--merge-reports="+blobs, "--coverage",
			"--coverage.reportsDirectory="+filepath.Dir(cover.VitestCoverage(l.Work, s.Name)),
		))
		for _, sp := range splits {
			merge.Deps = append(merge.Deps, sp.Group)
		}
		atomic = append(atomic, merge)
	}
	return Units{Atomic: atomic, Splits: splits}, nil
}

// LintSlots is a package lint's width: eslint and the compiler it reads types
// from run on one thread, beside node's GC and compiler threads, as tsc does.
const LintSlots = 2

// vitestChecks are a vitest suite's suite-wide checks. A package's ordinary
// suite runs its typecheck and its knip. A suite with its own config
// (roster.Suite.VitestConfig) runs neither, since they check the whole package,
// and runs the package's lint when it owns it (roster.Suite.Lint).
func vitestChecks(l Layout, s roster.Suite, dir string) []run.Spec {
	if s.Lint {
		// The lint skips what no change since its last pass can reach, seeded
		// from the host's newest passing lint (internal/typecheck).
		lint := spec(s.Name+":lint", s.Name, dir, []string{l.Self, "lint", "-name", s.Name, "--", "npm", "run", "lint"})
		lint.Slots = LintSlots
		return []run.Spec{lint}
	}
	if s.VitestConfig != "" {
		return nil
	}
	// The typecheck is incremental, seeded from the host's newest passing
	// typecheck of the package (internal/typecheck). Its npm hook would ensure
	// the deps again, which listing the package's files did (VitestFilesUnder):
	// npm runs no hook with --ignore-scripts.
	typecheck := spec(s.Name+":typecheck", s.Name, dir, []string{l.Self, "typecheck", "-name", s.Name, "--", "npm", "run", "--ignore-scripts", "typecheck"})
	// The native compiler checks in parallel on as many cores as GOMAXPROCS
	// says, which PinnedEnv holds to these two slots.
	typecheck.Slots = TypecheckSlots
	// knip is the package's unused-export gate: an export, file or dependency
	// nothing uses fails the suite instead of accumulating (its knip.json).
	knip := spec(s.Name+":knip", s.Name, dir, []string{"npm", "run", "knip"})
	knip.Slots = KnipSlots
	return []run.Spec{typecheck, knip}
}

// IntegrationAreaPrefix opens the area of every integration-config batch.
const IntegrationAreaPrefix = "integration-"

// vitestBatches is a vitest suite's files cut into batches by their areas
// (VitestArea, each opened by prefix), each file its roster never reuses in a
// batch of its own.
func vitestBatches(s roster.Suite, dir string, files []string, prefix string) ([]FileBatch, error) {
	areas := make(map[string]string, len(files))
	for _, f := range files {
		a, err := VitestArea(dir, f)
		if err != nil {
			return nil, err
		}
		areas[f] = prefix + a
	}
	return BatchFiles(files, func(f string) string { return areas[f] }, neverReused(s), prefix+PooledArea, s.Batching()), nil
}

// neverReused answers whether the roster names a file as a unit it never
// reuses, which therefore runs in a batch of its own.
func neverReused(s roster.Suite) func(string) bool {
	return func(f string) bool {
		if s.Reuse == nil {
			return false
		}
		_, never := s.Reuse.Never[f]
		return never
	}
}

// unitTag is a unit ID as one file name: its slashes spelled "%", so two
// files of one name in different directories never share a tag.
func unitTag(id string) string { return strings.ReplaceAll(id, "/", "%") }

// VitestBatchGroup is the split group of a vitest suite's unit-config batch.
func VitestBatchGroup(suite, batch string) string { return suite + "/" + batch }

// VitestIntegrationGroup is the group prefix of a vitest suite's integration
// files: "<suite>[integration]/<file>".
func VitestIntegrationGroup(suite string) string { return suite + "[integration]" }

// VitestBatchOfGroup is the batch a vitest suite's split group runs, and the
// config it runs under (relative to the package).
func VitestBatchOfGroup(s roster.Suite, group string) (batch, config string, err error) {
	if b, ok := strings.CutPrefix(group, VitestIntegrationGroup(s.Name)+"/"); ok && b != "" && s.IntegrationConfig != "" {
		return b, s.IntegrationConfig, nil
	}
	if b, ok := strings.CutPrefix(group, s.Name+"/"); ok && b != "" {
		return b, s.UnitConfig(), nil
	}
	return "", "", fmt.Errorf("suites: %q is no batch group of %s", group, s.Name)
}

// VitestConfig is the config `vitest run` reads when given none.
const VitestConfig = roster.DefaultVitestConfig

// VitestNamePattern is the `-t` value that runs exactly the tests whose full
// names start with one of names. Vitest matches `-t` against a test's
// describe titles and its own name JOINED BY " > " (2026-11-21: every name
// spelled with spaces between its levels matched nothing, skipped its whole
// file, and passed), while a name is often written with spaces there, so
// each space of a name matches either a space or " > ". Each word is matched
// literally, anchored at the start, and the name ends at a level's end (" > "
// or the name's own end), so "a test" does not also run "a tests".
func VitestNamePattern(names []string) string {
	return "^" + gotest.SpacedAlternation(names, " > ") + "( > |$)"
}

// VitestReadsEnv names the file tools/test/runner/vitest/file-reads.mjs writes, and
// VitestReadsRootEnv the checkout whose reads it records.
const (
	VitestReadsEnv     = "ZETTEL_TESTRUN_READS"
	VitestReadsRootEnv = "ZETTEL_TESTRUN_READS_ROOT"
)

// vitestReadsFlag has every worker load the recorder of its files' reads
// before anything else.
func vitestReadsFlag(repo string) string {
	recorder := url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(repo, "tools", "test", "runner", "vitest", "file-reads.mjs"))}
	return "--execArgv=--import=" + recorder.String()
}

// VitestItemsEnv names the file tools/test/runner/vitest/items-reporter.mjs writes.
const VitestItemsEnv = "ZETTEL_TESTRUN_ITEMS"

// CoverageLoadedOnlyEnv tells a vitest suite's config that its chunk reports
// coverage of only the files it loaded: a coverage chunk is confined to its
// own files' inputs, so its config leaves `coverage.include` unset, and the
// suite's one coverage merge applies it.
const CoverageLoadedOnlyEnv = "ZETTEL_COVERAGE_LOADED_ONLY"
