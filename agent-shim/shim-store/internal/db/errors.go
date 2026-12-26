package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"zettel/protohelpers/storewrite"
)

// The store's refusal classes. Each is errors.Is-able and each wraps a
// human detail the server turns into a typed failure arm's `detail` string.
//
// NO FINER THAN A CALLER ACTS ON, deliberately. It either sent something
// illegal (ErrInvalid), named a position that is not in the book it asked about
// (ErrStalePointer), named writes this database does not hold
// (ErrStaleWriteMark), named no book at all (ErrUnknownAgent), or hit the
// database itself (ErrStorage). The `detail` is what a human reads; nothing
// switches on it.
var (
	// ErrInvalid is every VALIDATION refusal: an unset non-optional field, an
	// unset oneof, an empty identifier, a pointer that is not a store-minted
	// pointer at all.
	ErrInvalid = errors.New("invalid request")

	// ErrStalePointer is a well-formed, store-minted pointer that names no row
	// of the book it was presented against.
	ErrStalePointer = errors.New("stale pointer")

	// ErrStaleWriteMark is a well-formed, store-minted write mark this database
	// cannot resume a book from (writemark.go).
	ErrStaleWriteMark = errors.New("stale write mark")

	// ErrStorage is the database itself failing. It always wraps the driver's
	// own error so the cause survives to the log.
	ErrStorage = errors.New("storage failure")

	// ErrUnknownAgent is a well-formed agent id that names no book of this
	// store — no agent row was ever recorded for it.
	//
	// IT IS NOT ErrInvalid: the request is perfectly well formed and the caller
	// cannot fix it by respelling anything. It is its own class because it is
	// its own wire arm (OpenAgentSessionFailure.unknown_agent), which the shim
	// maps to NotFound.
	ErrUnknownAgent = errors.New("unknown agent")
)

// The refusal SITES this package can produce.
//
// THEY LIVE HERE, NOT IN THE SERVER, because this is the layer that decides
// them: the server opens only the write ENVELOPE, so every refusal about what
// is INSIDE a frame is this package's to name. internal/server aliases these
// constants rather than restating the strings, so the vocabulary has one
// spelling and cannot drift between the layer that emits a site and the layer
// that logs it.
const (
	// SiteStoreRefusedRequest is the storage layer refusing the request on its
	// own validation, with no finer site to name.
	SiteStoreRefusedRequest = "store_refused_request"
	// SiteStalePointer is a well-formed pointer naming no row of its book.
	SiteStalePointer = "stale_pointer"
	// SiteStaleWriteMark is a well-formed write mark of another book, of a
	// database since replaced, or past every write this one can account for.
	SiteStaleWriteMark = "stale_write_mark"
	// SiteUpsertChangesIdentity is a write that would move an existing row to
	// another book or another kind. Identity per thing.
	SiteUpsertChangesIdentity = "upsert_changes_identity"
	// SitePageBookMismatch is a page line whose envelope names a different
	// agent than the frame inside it does.
	SitePageBookMismatch = "page_book_mismatch"
	// SiteResidueRawUnset is residue that carries no verbatim record, which is
	// the only thing it exists to carry.
	SiteResidueRawUnset = "residue_raw_unset"
	// SiteBashTailOverCap is a detached run's tail carrying more than the
	// contract's AgentBashTailCap: output beyond what is rendered is never
	// stored (owner ruling 2026-09-23), so the store refuses to hold it.
	SiteBashTailOverCap = "bash_tail_over_cap"
	// SiteKeepaliveRetired is a write of the retired keep-alive arm. Nothing of
	// a keep-alive is stored on either plane (2026-09-23), and a held one
	// claimed an upsert_key a real record later needed.
	SiteKeepaliveRetired = "keepalive_retired"
	// SiteUnknownAgent is a well-formed agent id the store holds no agent row
	// for. An agent the store HAS heard of but that has said nothing yet is not
	// this: it is a legal, empty book.
	SiteUnknownAgent = "unknown_agent"
	// SiteSessionEmpty is a live-work read naming no session. The store is
	// shared by every session on the host, so an unscoped answer would hand
	// one session every other session's obligations; it is refused instead.
	SiteSessionEmpty = "session_empty"
	// SiteWriteClassUnset is a write that states no class. The one writer's
	// two-tier queue needs to know whether a write is interactive or bulk, and
	// the store refuses to guess it from content.
	SiteWriteClassUnset = "write_class_unset"
	// SiteWriterIDEmpty is a numbered batch that names no writer.
	SiteWriterIDEmpty = storewrite.SiteWriterIDEmpty
	// SiteWriterBatchNumberZero is a numbered batch whose number is 0; a
	// writer counts from 1.
	SiteWriterBatchNumberZero = storewrite.SiteWriterBatchNumberZero
	// SiteConversionVersionPlane is an entry whose conversion_version
	// disagrees with its plane: a file-plane entry with none (or zero), or a
	// stream-plane entry with one.
	SiteConversionVersionPlane = "conversion_version_plane"
	// SiteCursorConversionUnset is a cursor advance that does not state the
	// conversion the file was read under, or states an impossible one (version
	// zero, no state arm, a heal whose `through` is not past the offset).
	SiteCursorConversionUnset = "cursor_conversion_unset"
	// SiteRetirementInvalid is a StoreRetirement naming no key or no version,
	// or a batch carrying retirements with no cursor advance to commit them
	// beside.
	SiteRetirementInvalid = "retirement_invalid"
	// SiteFragmentOwnerUnknown is a streamed fragment written `owner_unknown`:
	// whoever streams a block opened it, in a book it named.
	SiteFragmentOwnerUnknown = "fragment_owner_unknown"
	// SitePlaceNotPositive is an entry whose stated conversation place has a
	// non-positive at_ms. A place is an instant in the host's wall clock, and
	// zero or less names none; absence is spelled by leaving the place unset.
	SitePlaceNotPositive = "place_not_positive"
	// SiteThroughNotPositive is a page read bounded by a ConversationThrough
	// whose at_ms is not positive, which names no instant.
	SiteThroughNotPositive = "through_not_positive"
	// SiteLostOverSettled is a file-plane LOST terminal for a detached run the
	// record already holds as ended. LOST means "we stopped seeing it", which
	// is never true of a run whose ending is on record, and applying it would
	// supersede the real terminal. The sidecar asks GetRunSettlements before it
	// tracks a run, so this is an invariant violation, not a race.
	SiteLostOverSettled = "lost_over_settled"
)

// refusal is one refusal's STRUCTURED detail: the site, the store's own name
// for the field at fault, and the class sentinel it answers to.
//
// THE FIELD NAME CROSSES THE LAYER BOUNDARY because the failure arm carries it
// on the wire. The server names the fields IT validates; this package names the
// fields inside a frame, which the server never opens — so without carrying the
// name up, every db-side refusal would reach the producer as an unnamed
// "invalid request" and the producer's own logs could not say what it sent
// wrong.
type refusal struct {
	site   string
	field  string
	detail string
	class  error
}

func (r *refusal) Error() string { return r.class.Error() + ": " + r.detail }

// Unwrap keeps errors.Is(err, ErrInvalid) and errors.Is(err, ErrStalePointer)
// working, so no caller has to learn this type to classify a refusal.
func (r *refusal) Unwrap() error { return r.class }

// RefusalSite reports the site a refusal names, or "" for an error that is not
// one of this package's structured refusals.
func RefusalSite(err error) string {
	var target *refusal
	if errors.As(err, &target) {
		return target.site
	}
	return ""
}

// RefusalField reports the store's own name for the field a refusal blames, or
// "" when the refusal blames no single field.
func RefusalField(err error) string {
	var target *refusal
	if errors.As(err, &target) {
		return target.field
	}
	return ""
}

// invalidf builds an ErrInvalid that blames no single field.
func invalidf(format string, args ...any) error {
	return &refusal{site: SiteStoreRefusedRequest, detail: fmt.Sprintf(format, args...), class: ErrInvalid}
}

// invalidFieldf builds an ErrInvalid naming the field at fault.
func invalidFieldf(field, format string, args ...any) error {
	return &refusal{site: SiteStoreRefusedRequest, field: field, detail: fmt.Sprintf(format, args...), class: ErrInvalid}
}

// invalidSitef builds an ErrInvalid at a NAMED site — one of the specific
// refusals this package owns, rather than the generic one.
func invalidSitef(site, field, format string, args ...any) error {
	return &refusal{site: site, field: field, detail: fmt.Sprintf(format, args...), class: ErrInvalid}
}

// unknownAgentf builds an ErrUnknownAgent naming the field that addressed the
// book nobody kept.
func unknownAgentf(field, format string, args ...any) error {
	return &refusal{site: SiteUnknownAgent, field: field, detail: fmt.Sprintf(format, args...), class: ErrUnknownAgent}
}

// stalePointerf builds an ErrStalePointer with the detail a human reads.
func stalePointerf(field, format string, args ...any) error {
	return &refusal{site: SiteStalePointer, field: field, detail: fmt.Sprintf(format, args...), class: ErrStalePointer}
}

// staleWriteMarkf builds an ErrStaleWriteMark with the detail a human reads.
func staleWriteMarkf(field, format string, args ...any) error {
	return &refusal{site: SiteStaleWriteMark, field: field, detail: fmt.Sprintf(format, args...), class: ErrStaleWriteMark}
}

// storagef builds an ErrStorage that keeps `cause` reachable through
// errors.Is/As, so the driver's own classification is never lost.
func storagef(cause error, format string, args ...any) error {
	return fmt.Errorf("%w: %s: %w", ErrStorage, fmt.Sprintf(format, args...), cause)
}

// errNotAPageLine is the cause of a row indexed as a page line whose stored
// frame carries none — a corruption of this store's own invariant, never
// anything a caller did.
var errNotAPageLine = errors.New("entry row indexed as a page line carries no serveable frame")

// errNotABashRow is the cause of a row indexed as a bash row whose stored
// frame carries none — a corruption of this store's own invariant.
var errNotABashRow = errors.New("entry row indexed as a bash row carries no bash frame")

// errAmbiguousLocator is the cause of a locator lookup that found one vendor
// task paired with more than one agent of a lineage — a break in the pairing's
// own invariant, which the store refuses rather than choosing between.
var errAmbiguousLocator = errors.New("one vendor task locator is paired with more than one agent of the lineage")

// IsContextError reports the caller's own cancellation or deadline, which is
// nobody's fault and never a storage failure.
//
// THE DRIVER'S "INTERRUPTED" IS THE SAME THING. Nothing in this package
// interrupts a statement: only the driver does, when the statement's own
// context ends. It usually answers the context's error itself, but a context
// that ends during a BEGIN, or just as a read returns its rows, reaches the
// caller as SQLITE_INTERRUPT, and a caller that hung up at that instant was
// recorded as a failing database.
func IsContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || isInterrupted(err)
}

// resultCoder is what the driver's error answers its SQLite result code by. The
// driver's own type can be built only by the driver, so a test states a code
// through this.
type resultCoder interface{ Code() int }

var _ resultCoder = (*sqlite.Error)(nil)

// sqliteCode is the primary result code of the SQLite error in err, and false
// when there is none. The low byte is the primary code; the rest only refines it.
func sqliteCode(err error) (int, bool) {
	var coded resultCoder
	if !errors.As(err, &coded) {
		return 0, false
	}
	return coded.Code() & 0xff, true
}

// isInterrupted reports a statement SQLite ended because it was interrupted.
func isInterrupted(err error) bool {
	code, _ := sqliteCode(err)
	return code == sqlite3.SQLITE_INTERRUPT
}

// rollbackFailure is a rollback's own error as a storage failure, whatever
// ended it. The driver's error is kept as text only: a rollback runs under no
// caller's context, so one that was interrupted is no caller hanging up, and
// must not read as one (IsContextError).
func rollbackFailure(err error) error {
	return fmt.Errorf("%w: ending the transaction: %s", ErrStorage, err.Error())
}

// isNoRows reports the driver's empty-result signal.
func isNoRows(err error) bool { return errors.Is(err, sql.ErrNoRows) }
