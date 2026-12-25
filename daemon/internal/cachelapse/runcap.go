package cachelapse

import (
	"context"
	"fmt"
	"strconv"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/envc"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/vendorspend"
	"zettel/daemon/internal/wsm"
)

// A KEEP-ALIVE RUN STOPS AT ITS BREAK-EVEN (owner request, 2026-11-11). A
// keep-alive re-reads the context C from the cache, about CacheReadPrice x C.
// A cold resume rewrites it at CacheWritePrice x C, so it costs about
// (CacheWritePrice - CacheReadPrice) x C more than a warm one. After
// KeepaliveRunCap keep-alives with no turn between them, the rent spent equals
// the one rewrite it protects against, whatever the size of C: the rent-or-buy
// rule, which bounds the worst case at about twice the optimum. Of the 47 runs
// from 2026-11-01 to 11-02, 19 ended with the workspace never working again,
// and e2e-scenario-consolidation and webhost-page-boot-silent each spent about
// 40 keep-alives on a ~370k context.
//
// The run is counted on the workspace's row (wsm.Workspace.KeepaliveRunBeats),
// so a daemon restart, frequent as they are, never starts it over; a turn's
// close ends it. A capped workspace's cache is marked cold (coldmark.go), so
// the cold gate greets the user's return. A WORKSPACE WITH A MERGE QUEUED IS
// NEVER CAPPED (owner ruling, 2026-10-26, in beatPlanFor): its merge's prompts
// run on its session.

// The vendor's cache prices, in tenths of the base input price, from their
// one home in the daemon (vendorspend.CacheReadPriceTenths).
const (
	CacheReadPriceTenths  = vendorspend.CacheReadPriceTenths
	CacheWritePriceTenths = vendorspend.CacheWritePriceTenths
)

// KeepaliveRunCap is how many keep-alives a run spends before the rewrite it
// protects against is cheaper: ceil((write - read) / read), 19 at the
// vendor's prices (about 16.5 hours at KeepaliveInterval).
const KeepaliveRunCap = (CacheWritePriceTenths - CacheReadPriceTenths + CacheReadPriceTenths - 1) / CacheReadPriceTenths

// EnvTestKeepaliveRunCap replaces KeepaliveRunCap in a TEST RUN. Its value is a
// count of keep-alives.
//
// WHY. EnvTestKeepaliveInterval compresses the cadence and the cap counts
// beats, so at a 100ms cadence the cap's 16.5 hours are 1.9 seconds. A test
// that awaits a beat after slow work, such as a shim's restart, then finds the
// run already capped and no beat ever coming: a merge gate's loaded host spent
// 18 of the 19 before the restarted shim was up (2026-12-24). A suite whose
// subject is the beat sets a cap no run of its reaches.
const EnvTestKeepaliveRunCap = "ZETTEL_TEST_KEEPALIVE_RUN_CAP"

// RunCapFromEnv answers how many keep-alives a run spends in this process:
// KeepaliveRunCap, or EnvTestKeepaliveRunCap's value in a test run. Honored
// only under the vendor guard, as every test-run seam is (IntervalFromEnv).
func RunCapFromEnv(contracts envc.Contracts, getenv func(string) string) (int, error) {
	raw := getenv(EnvTestKeepaliveRunCap)
	if raw == "" {
		return KeepaliveRunCap, nil
	}
	if err := contracts.RequireTestRun(EnvTestKeepaliveRunCap+"="+raw, "a live daemon's keep-alive run ends at "+strconv.Itoa(KeepaliveRunCap)+" keep-alives"); err != nil {
		return 0, fmt.Errorf("cachelapse: %w", err)
	}
	beats, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("cachelapse: %s=%q is not a count of keep-alives: %w", EnvTestKeepaliveRunCap, raw, err)
	}
	if beats <= 0 {
		return 0, fmt.Errorf("cachelapse: %s=%q is not a positive count", EnvTestKeepaliveRunCap, raw)
	}
	return beats, nil
}

// runCapped answers whether RECORD's keep-alive run has reached its
// break-even, and marks the cache it keeps cold the first time it finds it
// so. QUEUED exempts a workspace with a merge queued.
func (k *Keeper) runCapped(ctx context.Context, log dlog.Logger, ws ids.WorkspaceID, record wsm.Workspace, queued bool) (string, bool) {
	beats := record.KeepaliveRunBeats
	if beats < k.deps.RunCap || queued {
		return "", false
	}
	why := fmt.Sprintf("its keep-alive run reached its break-even: %d keep-alives with no turn between them, against a cap of %d", beats, k.deps.RunCap)
	if record.CacheClock() != nil && !record.CacheKnownCold() {
		log.Info(opDrive, "the workspace's keep-alive run reached its break-even; its cache is left to lapse and marked cold", dlog.Context{
			"run_beats": beats, "run_cap": k.deps.RunCap,
			"read_price_tenths": CacheReadPriceTenths, "write_price_tenths": CacheWritePriceTenths,
		})
		// A mark that cannot be written is recorded at ERROR by markCold; the
		// run still owes no keep-alive, and the next reconcile marks again.
		_ = k.markCold(ctx, ws, why)
	}
	k.endRun(ctx, log, ws, wsm.RunEndingCap)
	return why, true
}
