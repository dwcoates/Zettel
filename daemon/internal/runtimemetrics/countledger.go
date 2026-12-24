package runtimemetrics

// WHAT HAS BEEN COUNTED IS KEPT ON DISK, so each of a shim's figures is added
// to the daemon's series once, whichever daemon adds it.
//
// A shim states cumulative figures since its counting instant, and every
// daemon run publishes its own series (the `run` label), which queries sum.
// A baseline kept in one daemon's memory would have the next daemon add an
// adopted shim's whole totals again. So a daemon CLAIMS the growth it is
// about to add: under the workspace's lock it reads the run's recorded mark,
// takes what the frame holds beyond it, and writes the mark forward. Two
// daemons on one workspace (a handover) are arbitrated by a kernel lock
// (recordlock), and neither can be handed growth the other took.
//
// The one loss is the opposite of a double count: growth a daemon claimed and
// then died before any scrape or its closing push read, at most one scrape
// interval of figures.

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/recordlock"

	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"
)

// countLedgerDir is the ledger's directory under the metrics root.
const countLedgerDir = "shim-counted"

// countRetention is how long an unwritten mark is kept: the metrics store's
// own retention (metrics/requirements.json, -retentionPeriod=30d), past which
// the samples it stands for are gone too.
const countRetention = 30 * 24 * time.Hour

// The ledger's file suffixes: a run's mark is <workspace>.<counting
// instant>.mark, its workspace's lock <workspace>.lock.
const (
	markSuffix = ".mark"
	lockSuffix = ".lock"
	tempSuffix = ".tmp"
)

// errLedgerHeld is a claim made while another process holds the workspace's
// lock. Nothing is claimed; the figures are cumulative, so the next frame
// carries them.
var errLedgerHeld = errors.New("another daemon is counting this workspace's figures")

// countLedger is the on-disk record of what has been counted.
type countLedger struct {
	dir string
	// release releases a claim's lock; a test replaces it to fail one.
	release func(*recordlock.Record) error
}

// openCountLedger opens the ledger under root and drops the marks and staged
// files not written since now less countRetention. A file it could not drop
// is answered in stale, which costs disk and nothing else.
func openCountLedger(root string, now time.Time) (l *countLedger, stale error, err error) {
	dir := filepath.Join(root, countLedgerDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, fmt.Errorf("create the count ledger: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("read the count ledger: %w", err)
	}
	var failed []error
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), lockSuffix) {
			continue
		}
		info, err := e.Info()
		if err == nil && now.Sub(info.ModTime()) <= countRetention {
			continue
		}
		if err == nil {
			err = os.Remove(filepath.Join(dir, e.Name()))
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = append(failed, err)
		}
	}
	return &countLedger{dir: dir, release: (*recordlock.Record).Release}, errors.Join(failed...), nil
}

// claim answers what frame holds beyond what has been counted of its run, and
// records it as counted. The growth carries every figure frame carries, zero
// where nothing grew; a mark that cannot be read or written claims nothing.
// A lock that could not be released is answered in unreleased, apart from err:
// the claim stands, so its growth is still the caller's to add.
func (l *countLedger) claim(ws ids.WorkspaceID, frame *shimv1.ShimMeasurements) (growth *shimv1.ShimMeasurements, unreleased, err error) {
	// NEVER A BLOCKING LOCK: a fold must not wait on another process.
	lock, held, err := recordlock.HoldIn(filepath.Join(l.dir, string(ws)+lockSuffix))
	if err != nil {
		return nil, nil, fmt.Errorf("take the count lock: %w", err)
	}
	if !held {
		return nil, nil, errLedgerHeld
	}
	defer func() { unreleased = l.release(lock) }()
	growth, err = l.advance(ws, frame)
	return growth, nil, err
}

// advance moves frame's run's mark forward and answers the growth. The
// workspace's lock is held.
func (l *countLedger) advance(ws ids.WorkspaceID, frame *shimv1.ShimMeasurements) (*shimv1.ShimMeasurements, error) {
	path := filepath.Join(l.dir, string(ws)+"."+strconv.FormatInt(frame.GetCountedSinceUnixMs(), 10)+markSuffix)
	mark := &shimv1.ShimMeasurements{}
	body, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("read the count mark: %w", err)
	default:
		if err := proto.Unmarshal(body, mark); err != nil {
			return nil, fmt.Errorf("decode the count mark %s: %w", path, err)
		}
	}
	next, growth := advanceMark(mark, frame)
	if proto.Equal(next, mark) {
		return growth, nil
	}
	if err := writeMark(path, next); err != nil {
		return nil, fmt.Errorf("write the count mark: %w", err)
	}
	return growth, nil
}

// writeMark replaces the mark at path whole or not at all.
func writeMark(path string, mark *shimv1.ShimMeasurements) error {
	body, err := proto.Marshal(mark)
	if err != nil {
		return err
	}
	staged := path + tempSuffix
	if err := os.WriteFile(staged, body, 0o644); err != nil {
		return err
	}
	return os.Rename(staged, path)
}

// forget removes every file of ws.
func (l *countLedger) forget(ws ids.WorkspaceID) error {
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return fmt.Errorf("read the count ledger: %w", err)
	}
	var failed []error
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), string(ws)+".") {
			continue
		}
		if err := os.Remove(filepath.Join(l.dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
			failed = append(failed, err)
		}
	}
	return errors.Join(failed...)
}

// grew is how far now stands beyond was. A figure behind the mark is another
// daemon having counted a newer frame, so nothing of it is left to add.
func grew[N uint64 | float64](was, now N) N {
	if now > was {
		return now - was
	}
	return 0
}

// eachTokenKind answers the tokens of applied to was and now, kind by kind.
func eachTokenKind(was, now *conversationv1.VendorTokens, of func(was, now uint64) uint64) *conversationv1.VendorTokens {
	return &conversationv1.VendorTokens{
		UncachedInput: of(was.GetUncachedInput(), now.GetUncachedInput()),
		CacheRead:     of(was.GetCacheRead(), now.GetCacheRead()),
		CacheWrite_5M: of(was.GetCacheWrite_5M(), now.GetCacheWrite_5M()),
		CacheWrite_1H: of(was.GetCacheWrite_1H(), now.GetCacheWrite_1H()),
		Output:        of(was.GetOutput(), now.GetOutput()),
	}
}

// advanceMark answers the mark moved to the furthest of mark and frame, and
// the growth frame holds beyond mark. A figure frame leaves out keeps its
// mark. The heap is a snapshot and no part of either.
func advanceMark(mark, frame *shimv1.ShimMeasurements) (next, growth *shimv1.ShimMeasurements) {
	next = &shimv1.ShimMeasurements{CountedSinceUnixMs: frame.GetCountedSinceUnixMs()}
	growth = &shimv1.ShimMeasurements{CountedSinceUnixMs: frame.GetCountedSinceUnixMs(), ConfigDir: frame.GetConfigDir()}

	was := mark.GetVendorTraffic()
	if now := frame.GetVendorTraffic(); now != nil {
		next.VendorTraffic = &shimv1.ShimVendorTraffic{
			BytesSent:     max(was.GetBytesSent(), now.GetBytesSent()),
			BytesReceived: max(was.GetBytesReceived(), now.GetBytesReceived()),
		}
		growth.VendorTraffic = &shimv1.ShimVendorTraffic{
			BytesSent:     grew(was.GetBytesSent(), now.GetBytesSent()),
			BytesReceived: grew(was.GetBytesReceived(), now.GetBytesReceived()),
		}
	} else {
		next.VendorTraffic = was
	}

	latencies := map[shimv1.ShimLatencyKind]*shimv1.ShimLatencyHistogram{}
	for _, h := range mark.GetLatencies() {
		latencies[h.GetKind()] = h
	}
	for _, now := range frame.GetLatencies() {
		was := latencies[now.GetKind()]
		far := &shimv1.ShimLatencyHistogram{Kind: now.GetKind(), Count: max(was.GetCount(), now.GetCount()), SumSeconds: max(was.GetSumSeconds(), now.GetSumSeconds())}
		added := &shimv1.ShimLatencyHistogram{Kind: now.GetKind(), Count: grew(was.GetCount(), now.GetCount()), SumSeconds: grew(was.GetSumSeconds(), now.GetSumSeconds())}
		for i, b := range now.GetBuckets() {
			var before uint64
			if i < len(was.GetBuckets()) {
				before = was.GetBuckets()[i].GetCumulativeCount()
			}
			far.Buckets = append(far.Buckets, &shimv1.ShimLatencyBucket{UpperBoundSeconds: b.GetUpperBoundSeconds(), CumulativeCount: max(before, b.GetCumulativeCount())})
			added.Buckets = append(added.Buckets, &shimv1.ShimLatencyBucket{UpperBoundSeconds: b.GetUpperBoundSeconds(), CumulativeCount: grew(before, b.GetCumulativeCount())})
		}
		latencies[now.GetKind()] = far
		growth.Latencies = append(growth.Latencies, added)
	}
	for _, kind := range sortedKeys(latencies) {
		next.Latencies = append(next.Latencies, latencies[kind])
	}

	spend := map[string]*conversationv1.VendorSpend{}
	for _, e := range mark.GetVendorSpend() {
		spend[tagOf(e)] = e
	}
	for _, now := range frame.GetVendorSpend() {
		tag := tagOf(now)
		was := spend[tag]
		far, added := proto.CloneOf(now), proto.CloneOf(now)
		a, b := was.GetTokens(), now.GetTokens()
		far.Calls, added.Calls = max(was.GetCalls(), now.GetCalls()), grew(was.GetCalls(), now.GetCalls())
		far.Tokens = eachTokenKind(a, b, func(was, now uint64) uint64 { return max(was, now) })
		added.Tokens = eachTokenKind(a, b, grew[uint64])
		spend[tag] = far
		growth.VendorSpend = append(growth.VendorSpend, added)
	}
	for _, tag := range sortedKeys(spend) {
		next.VendorSpend = append(next.VendorSpend, spend[tag])
	}
	return next, growth
}

// sortedKeys answers m's keys in order, so an unchanged mark encodes equal.
func sortedKeys[K cmp.Ordered, V any](m map[K]V) []K {
	return slices.Sorted(maps.Keys(m))
}
