package logging

// retention.go -- HOW LONG A LOG FILE IS KEPT, and the two ways a file that has
// outlived it is removed.
//
// THE RULE. A log file is kept until its LAST WRITE is DefaultRetention old,
// and is then removed. It is the same rule for every runtime and every log, so
// nothing on disk is older than a few days and the whole of Zettel's
// logging is bounded by what a few days of writing produces.
//
// WHO REMOVES WHAT. Only a file's own writer, or a pruner that has proved no
// writer is left, ever renames or removes a log file:
//
//   - A FAMILY SOMEBODY HOLDS (a RotatingFile is open on its current file) is
//     aged by that holder: Expire rolls a current file whose last write is past
//     the retention and removes the generations past it, all under the
//     RotatingFile's own mutex, so it can never race the holder's own rolls. A
//     second process may hold the family too, and its roll shifts every
//     generation, so the holder removes them under the lock of the roll's
//     replacement, which every roll holds (roll.go).
//   - A FAMILY NOBODY HOLDS (a closed workspace's sinks, an exited daemon's
//     run log generations) is aged by PruneDirectory, which proves nobody holds
//     it by taking the exclusive flock every holder's shared lock excludes.
//
// THE AGE IS THE LAST WRITE, NOT THE OLDEST RECORD. A current generation that
// is written slowly can hold records older than the retention until it reaches
// the cap; its size is then bounded by the cap, and the generation it rolls
// into is removed one retention after that roll.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"zettel/logging/clock"
)

// DefaultRetention is how long after its last write a log file is kept.
const DefaultRetention = 72 * time.Hour

// DefaultExpireInterval is how often a long-lived holder ages the family it
// holds. Hourly keeps a file at most an hour past the retention.
const DefaultExpireInterval = time.Hour

// ExpireResult is what one Expire did.
type ExpireResult struct {
	// RolledCurrent says the current generation was past the retention and
	// was rolled away, so the next write starts a fresh file. It does not say
	// so of a writer that joined another process's file (RollJoined).
	RolledCurrent bool
	// Removed are the generation files removed, oldest slot last.
	Removed []string
}

// Changed answers whether the expiry rolled or removed anything: the outcome a
// holder records, where an expiry that found nothing to age records nothing.
func (r ExpireResult) Changed() bool { return r.RolledCurrent || len(r.Removed) > 0 }

// CurrentExpired answers whether the current generation's last write is older
// than the retention. An empty current file is never expired: there is
// nothing in it to age, and rolling it would only mint an empty generation.
//
// The answer reads the FILE's modification time, not this writer's memory of
// its own writes, so a descriptor another process shares (the shim's fd 3)
// keeps the file young by writing to it.
func (r *RotatingFile) CurrentExpired(now time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.currentExpiredLocked(now)
}

func (r *RotatingFile) currentExpiredLocked(now time.Time) (bool, error) {
	if r.f == nil {
		return false, fmt.Errorf("rotating log %q is closed", r.path)
	}
	info, err := r.f.Stat()
	if err != nil {
		return false, fmt.Errorf("stat rotating log %q for its age: %w", r.path, err)
	}
	return info.Size() > 0 && info.ModTime().Before(now.Add(-r.retention)), nil
}

// ExpireGenerations removes every retained generation whose last write is
// older than the retention, and answers the paths it removed.
//
// It removes none while another process rolls the log or ages it, and never one
// that is still open to be written. Neither is a failure: its report is kept
// (TakeRollReports), and the next expiry tries again.
func (r *RotatingFile) ExpireGenerations(now time.Time) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil, fmt.Errorf("rotating log %q is closed", r.path)
	}
	return r.expireGenerationsLocked(now)
}

// expireGenerationsLocked is ExpireGenerations. The generations are looked at
// twice: once to learn whether there is anything to remove, so that most expiries
// create no replacement, and again under the replacement's lock, since a roll may
// have moved them in between. Caller holds mu.
func (r *RotatingFile) expireGenerationsLocked(now time.Time) ([]string, error) {
	due, err := r.expiredGenerations(now)
	if len(due) == 0 {
		return nil, err
	}
	lock, _, lockErr := r.openReplacementLocked()
	// Compared, not searched for: anything joined to it did fail.
	if lockErr == errElsewhere {
		r.kept = append(r.kept, RollReport{Path: r.path, Size: r.size, Cap: r.cap, Step: StepAge, Elsewhere: true, Cause: lockErr})
		return nil, err
	}
	if lockErr != nil {
		return nil, errors.Join(err, fmt.Errorf("keep rolls of rotating log %q off while its generations are aged: %w", r.path, lockErr))
	}
	removed, err := r.removeExpiredLocked(now)
	return removed, errors.Join(err, r.discardReplacement(lock))
}

// removeExpiredLocked judges every generation again and removes the expired ones
// that nobody holds. A generation is held while a process that has yet to find the
// log rolled goes on writing it, or a retiring child does, and what is written to a
// removed file is lost. Caller holds mu and the replacement's lock.
func (r *RotatingFile) removeExpiredLocked(now time.Time) ([]string, error) {
	// Slot 1 may be a second name of the file held (pruneGeneration), and is only
	// that while the path names the file too.
	current := r.f
	same, err := namesFile(r.path, r.f)
	if err != nil {
		return nil, err
	}
	if !same {
		current = nil
	}
	rule := agedPast(now, r.retention)
	rule.open, rule.remove = r.disk.open, r.disk.remove
	report := PruneReport{Sizes: map[string]int64{}}
	var errs []error
	for i := 1; i <= LastSlot(r.backups); i++ {
		if err := pruneGeneration(generationPath(r.path, i), current, rule, &report); err != nil {
			errs = append(errs, err)
		}
	}
	for _, path := range report.Held {
		info, err := os.Lstat(path)
		// A roll removes the oldest generation once it has let go of the lock.
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("stat held rotating log generation %q for its age: %w", path, err))
			continue
		}
		if rule.expired(info.ModTime()) {
			r.kept = append(r.kept, RollReport{Path: r.path, Size: r.size, Cap: r.cap, Step: StepAge, Elsewhere: true, Cause: fmt.Errorf("generation %q is past the retention and still open", path)})
		}
	}
	return report.Removed, errors.Join(errs...)
}

// expiredGenerations answers the paths of the retained generations whose last
// write is older than the retention, the youngest slot first.
func (r *RotatingFile) expiredGenerations(now time.Time) ([]string, error) {
	cutoff := now.Add(-r.retention)
	var due []string
	var errs []error
	for i := 1; i <= LastSlot(r.backups); i++ {
		path := generationPath(r.path, i)
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("stat rotating log generation %q for its age: %w", path, err))
			continue
		}
		if info.ModTime().Before(cutoff) {
			due = append(due, path)
		}
	}
	return due, errors.Join(errs...)
}

// Expire ages the whole family this writer holds: a current generation past
// the retention is rolled (and, being past it, removed with the generations),
// and every generation past it is removed. It is for a writer that owns its
// descriptor outright; a writer whose descriptor a child shares rolls only at
// the child's replacement, so it asks CurrentExpired and ExpireGenerations
// apart instead.
//
// A roll that did not finish is kept for the owner to record (TakeRollReports),
// the generations are aged all the same if the replacement can be locked for it,
// and the next expiry tries again.
func (r *RotatingFile) Expire(now time.Time) (ExpireResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	expired, err := r.currentExpiredLocked(now)
	if err != nil {
		return ExpireResult{}, err
	}
	var result ExpireResult
	if expired {
		outcome, err := r.rollKeepingLocked()
		if err != nil {
			return ExpireResult{}, fmt.Errorf("roll the expired current generation: %w", err)
		}
		result.RolledCurrent = outcome == RollMade
	}
	removed, err := r.expireGenerationsLocked(now)
	result.Removed = removed
	return result, err
}

// ExpireOn ages r once at once and again at every tick until ctx is done,
// handing every outcome to report, which is where the holder's own logger
// records it. It returns when ctx is done.
func ExpireOn(ctx context.Context, r *RotatingFile, ticks <-chan time.Time, now func() time.Time, report func(ExpireResult, error)) {
	report(r.Expire(now()))
	for {
		select {
		case <-ctx.Done():
			return
		case at := <-ticks:
			report(r.Expire(at))
		}
	}
}

// StartExpiring ages r once at once and again every DefaultExpireInterval on
// a goroutine of its own, handing every outcome to report. It is how a
// long-lived service that holds one RotatingFile (the store, the sidecar) ages
// it. The returned stop ends the goroutine and waits for it, and must run
// before r is closed.
func StartExpiring(r *RotatingFile, report func(ExpireResult, error)) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	ticker := clock.System{}.NewTicker(DefaultExpireInterval)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ExpireOn(ctx, r, ticker.C, time.Now, report)
	}()
	return func() {
		cancel()
		ticker.Stop()
		<-done
	}
}

// PruneReport is what one PruneDirectory pass did.
type PruneReport struct {
	// Families is how many owned families were examined.
	Families int
	// Held are the files skipped because a writer holds them.
	Held []string
	// Removed are the files removed, or under RemoveFamilies' judgeOnly the
	// files that would be.
	Removed []string
	// Sizes is what each file of Removed held, in bytes. Of two names of one
	// file (roll.go) the generation's is 0, so the sum is what was freed.
	Sizes map[string]int64
	// Kept is how many examined files are still inside the retention.
	Kept int
}

// pruneRule is which files of an unheld family one pass removes.
type pruneRule struct {
	// expired answers whether a file with this last write goes.
	expired func(lastWrite time.Time) bool
	// judgeOnly proves and reports exactly as a pass does and removes nothing.
	judgeOnly bool
	// open is os.OpenFile. A test changes the directory once it has opened.
	open openFunc
	// remove is os.Remove, or a writer's own disk's.
	remove func(path string) error
}

// agedPast is the rule that a file goes once its last write is older than
// retention at now.
func agedPast(now time.Time, retention time.Duration) pruneRule {
	cutoff := now.Add(-retention)
	return pruneRule{expired: func(lastWrite time.Time) bool { return lastWrite.Before(cutoff) }, open: os.OpenFile, remove: os.Remove}
}

// FileAt answers whether path names the file f has open, and whether it names
// nothing at all. A holder of a log several processes roll asks it whether another
// one rolled the file it holds, or somebody removed it.
func FileAt(path string, f *os.File) (same, absent bool, err error) { return fileAt(path, f) }

// PruneDirectory removes, from every log family in dir that owned names and no
// writer holds, each file whose last write is older than retention.
//
// A FAMILY is a current file `<base>`, its generations `<base>.<n>` and the
// replacement a roll cut off by a crash left (ReplacementPath), which the
// family's next roll would have used. owned is asked about the base, and must
// name only families whose every writer is a RotatingFile: the shared lock a
// RotatingFile holds is the ONLY thing that tells this pruner a family is in
// use. A file written by anything else (a launchd-held stdout, an editor that
// opens per write) is never owned here; its writer ages it.
//
// THE PROOF THAT NOBODY HOLDS A FAMILY is the exclusive flock on its current
// file, held for as long as any of the family is being removed. A holder's
// shared lock refuses it, so a held family is skipped whole; a writer that
// opens the family meanwhile blocks on its own shared lock until the pruner is
// done, then sees the path no longer names what it opened and opens it afresh
// (openLocked). A family whose current file is absent has no writer to race,
// and each of its generations is locked alone before it is removed.
func PruneDirectory(dir string, now time.Time, retention time.Duration, owned func(base string) bool) (PruneReport, error) {
	if retention <= 0 {
		return PruneReport{}, fmt.Errorf("prune log directory %q: retention %v is not positive", dir, retention)
	}
	return pruneFamilies(dir, owned, agedPast(now, retention))
}

// PruneGenerations removes each retained generation of the log at current whose
// last write is older than retention and that no descriptor in any process
// holds. It is for a log several processes hold at once (the daemons' stdio
// log): one of them rolls it while another still writes the file that became a
// generation, and that file must stay until its writer has let it go. The proof
// is PruneDirectory's exclusive lock, taken on each generation alone.
func PruneGenerations(current string, backups int, now time.Time, retention time.Duration) (PruneReport, error) {
	if retention <= 0 {
		return PruneReport{}, fmt.Errorf("prune the generations of %q: retention %v is not positive", current, retention)
	}
	rule := agedPast(now, retention)
	report := PruneReport{Sizes: map[string]int64{}}
	var errs []error
	for i := 1; i <= LastSlot(backups); i++ {
		if err := pruneAlone(generationPath(current, i), rule, &report); err != nil {
			errs = append(errs, err)
		}
	}
	return report, errors.Join(errs...)
}

// RemoveFamilies removes, from every log family in dir that owned names and no
// writer holds, EVERY file whatever its age: the door for a caller that knows
// by other means that nothing will read the family again (the daemon's storage
// sweep, for a workspace nobody touched in days). The proof that nobody holds
// a family is PruneDirectory's, and a held family is skipped whole.
//
// judgeOnly takes the same locks and reports the files a removal would take,
// and removes nothing.
func RemoveFamilies(dir string, owned func(base string) bool, judgeOnly bool) (PruneReport, error) {
	return pruneFamilies(dir, owned, pruneRule{expired: func(time.Time) bool { return true }, judgeOnly: judgeOnly, open: os.OpenFile, remove: os.Remove})
}

// pruneFamilies applies rule to every owned family of dir nobody holds.
func pruneFamilies(dir string, owned func(base string) bool, rule pruneRule) (PruneReport, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return PruneReport{}, fmt.Errorf("read log directory %q to prune it: %w", dir, err)
	}
	families := map[string]*familyFiles{}
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		base, gen := splitGeneration(entry.Name())
		replacement := IsReplacement(entry.Name())
		if replacement {
			base = strings.TrimSuffix(base, replacementSuffix)
		}
		if !owned(base) {
			continue
		}
		f := families[base]
		if f == nil {
			f = &familyFiles{}
			families[base] = f
		}
		if replacement {
			f.replacement = true
			continue
		}
		f.gens = append(f.gens, gen)
	}
	bases := make([]string, 0, len(families))
	for base := range families {
		bases = append(bases, base)
	}
	sort.Strings(bases)

	report := PruneReport{Sizes: map[string]int64{}}
	var errs []error
	for _, base := range bases {
		report.Families++
		f := families[base]
		sort.Ints(f.gens)
		if err := pruneFamily(filepath.Join(dir, base), *f, rule, &report); err != nil {
			errs = append(errs, err)
		}
	}
	return report, errors.Join(errs...)
}

// familyFiles is what one listing of a directory found of a log.
type familyFiles struct {
	// gens are the generation numbers present, 0 being the current file.
	gens []int
	// replacement says a roll's replacement is present.
	replacement bool
}

// pruneFamily ages the files f of the log at current under the exclusive lock on
// its current file.
func pruneFamily(current string, f familyFiles, rule pruneRule, report *PruneReport) error {
	gens := f.gens
	var lock *os.File
	if len(gens) > 0 && gens[0] == 0 {
		f, outcome, err := lockExclusive(rule.open, current)
		if err != nil {
			return err
		}
		switch outcome {
		case lockHeld:
			report.Held = append(report.Held, current)
			return nil
		case lockTaken:
			lock = f
		}
		gens = gens[1:]
	}
	var errs []error
	for _, gen := range gens {
		if err := pruneGeneration(generationPath(current, gen), lock, rule, report); err != nil {
			errs = append(errs, err)
		}
	}
	// A process rolling the log holds the replacement locked, so it is left.
	if f.replacement {
		if err := pruneAlone(ReplacementPath(current), rule, report); err != nil {
			errs = append(errs, err)
		}
	}
	if lock != nil {
		if err := removeIfExpired(current, lock, rule, report); err != nil {
			errs = append(errs, err)
		}
		if err := lock.Close(); err != nil {
			errs = append(errs, fmt.Errorf("release the prune lock on %q: %w", current, err))
		}
	}
	return errors.Join(errs...)
}

// pruneGeneration removes the generation at path when it is expired. lock is the
// family's current file under this pass's exclusive lock, nil when there is none.
//
// A roll cut off before its last rename leaves the current file in slot 1 as well
// (roll.go). Locked again, it would read as held, by this pass itself.
func pruneGeneration(path string, lock *os.File, rule pruneRule, report *PruneReport) error {
	if lock == nil {
		return pruneAlone(path, rule, report)
	}
	current, err := namesFile(path, lock)
	if err != nil {
		return err
	}
	if !current {
		return pruneAlone(path, rule, report)
	}
	if err := removeIfExpired(path, lock, rule, report); err != nil {
		return err
	}
	if _, removed := report.Sizes[path]; removed {
		report.Sizes[path] = 0
	}
	return nil
}

// pruneAlone locks one file exclusively and removes it when it is expired. A
// held file is skipped: a retiring child may still write the generation its
// descriptor was renamed into.
func pruneAlone(path string, rule pruneRule, report *PruneReport) error {
	f, outcome, err := lockExclusive(rule.open, path)
	if err != nil {
		return err
	}
	switch outcome {
	case lockHeld:
		report.Held = append(report.Held, path)
		return nil
	case lockGone:
		return nil
	}
	err = removeIfExpired(path, f, rule, report)
	if closeErr := f.Close(); closeErr != nil {
		err = errors.Join(err, fmt.Errorf("release the prune lock on %q: %w", path, closeErr))
	}
	return err
}

// removeIfExpired removes path, whose exclusive lock f holds, when rule says
// the file's last write has expired it.
func removeIfExpired(path string, f *os.File, rule pruneRule, report *PruneReport) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %q for its age: %w", path, err)
	}
	if !rule.expired(info.ModTime()) {
		report.Kept++
		return nil
	}
	if !rule.judgeOnly {
		if err := removeIfPresent(rule.remove, path); err != nil {
			return err
		}
	}
	report.Removed = append(report.Removed, path)
	report.Sizes[path] = info.Size()
	return nil
}

// lockOutcome is what lockExclusive found.
type lockOutcome int

const (
	// lockTaken: the exclusive lock is held, on the returned file.
	lockTaken lockOutcome = iota
	// lockHeld: another descriptor holds a lock on the file, or a roll put
	// another file at the path before this lock was taken.
	lockHeld
	// lockGone: the path names nothing, from before the open or since. Whoever
	// removed the file owns that outcome, and nothing is left here to prune.
	lockGone
)

// lockExclusive opens path with open, takes the exclusive flock without waiting,
// and then checks that the path STILL names the file it locked. A caller removes
// by path what it judged by the file, and between the open and the lock a holder
// may have rolled the file away and let go of it, a file in use being at the path
// now.
//
// The check goes on holding for a log's current file and for a replacement:
// whatever renames either holds a lock on it meanwhile, which this one refuses.
// It does not for a generation, which a roll shifts without locking it. What keeps
// a log from rolling while its generations are pruned is the exclusive lock on its
// current file, the lock on its replacement when a holder ages them
// (removeExpiredLocked), or PruneGenerations' caller, who keeps every other holder
// from it (the daemons' stdio log). A log with no current file has neither: a writer would
// have to create it and bring it to its cap between the check and the removal.
func lockExclusive(open openFunc, path string) (*os.File, lockOutcome, error) {
	f, err := open(path, os.O_RDONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, lockGone, nil
	}
	if err != nil {
		return nil, lockTaken, fmt.Errorf("open %q to prune it: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, lockHeld, closeAfter(f, nil)
		}
		return nil, lockTaken, closeAfter(f, fmt.Errorf("lock %q to prune it: %w", path, err))
	}
	same, absent, err := fileAt(path, f)
	switch {
	case err != nil:
		return nil, lockTaken, closeAfter(f, err)
	case absent:
		return nil, lockGone, closeAfter(f, nil)
	case !same:
		return nil, lockHeld, closeAfter(f, nil)
	}
	return f, lockTaken, nil
}

// splitGeneration splits `<base>.<n>` into base and n, and answers a name with
// no positive numeric suffix as its own base at generation 0.
func splitGeneration(name string) (string, int) {
	dot := strings.LastIndexByte(name, '.')
	if dot <= 0 || dot == len(name)-1 {
		return name, 0
	}
	n, err := strconv.Atoi(name[dot+1:])
	if err != nil || n < 1 || strconv.Itoa(n) != name[dot+1:] {
		return name, 0
	}
	return name[:dot], n
}
