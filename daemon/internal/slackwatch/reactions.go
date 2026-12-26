package slackwatch

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"zettel/daemon/internal/backoff"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/hotspotpace"
	"zettel/daemon/internal/slugrule"
	"zettel/daemon/internal/watcherstore"
	"zettel/logging/logsite"
)

// THE REACTION INITIATOR (zettel.v1 slack_reactions.proto): an emoji the
// watch user types as a `:shortcode:` in their own message, or adds as a
// reaction onto any message, creates the workspace its binding names. It
// polls Slack's API through `gns`, because reactions do not travel on a
// channel's echo pipe, and only while its settings are complete.

// The poll's cadence and its search's window.
const (
	// PollEvery is the gap between polls, how far behind a trigger may be
	// noticed (owner ruling, 2026-11-25). A poll is two Slack calls, a search
	// page and a reactions page, well inside both calls' rate limits (about
	// 20 a minute each).
	PollEvery = 20 * time.Second
	// IndexAllowance is how far before the latest complete search's start a
	// search reads again, for a message Slack's search indexed only after
	// that search read. No indexing lag has been measured yet: it is the
	// window every search read before, and the fired ledger drops a message
	// read twice, so reading again costs no call. A trigger that surfaces
	// only in a later search logs the lag it shows.
	IndexAllowance = 10 * time.Minute
	// MaxLookback is the furthest back any search reads: the first one, and
	// one after a long gap (the daemon down, Slack failing), so a restart
	// sweeps up the triggers typed while it was down, but no older ones.
	MaxLookback = 8 * time.Hour
	// searchPageCap bounds a poll's search to this many pages of 100, so a
	// busy history cannot spin one poll forever.
	searchPageCap = 20
	// IntakeRetryEvery is the gap between askings for an intake still owed: a
	// cadence, not a bound, the poll's own.
	IntakeRetryEvery = PollEvery
	// IntakeRetryMost is the longest that gap grows to while askings fail: it
	// doubles per failed round, so a lasting fault (a full disk) is not met
	// with a create three times a minute. A daemon that is merely away is
	// asked at IntakeRetryEvery. A cadence, not a bound.
	IntakeRetryMost = 10 * time.Minute
)

// Why an asking for an intake made none. Every other failure leaves the
// intake owed, as a fault.
var (
	// ErrUnknownRepository is an intake the daemon refused for good: its
	// repository is not in the registry.
	ErrUnknownRepository = errors.New("the reaction settings' repository is not in the daemon's registry")
	// ErrIntakeRefused is an intake the daemon refused for good, because the
	// same request can never make a workspace.
	ErrIntakeRefused = errors.New("the daemon refused the intake for good")
	// ErrDaemonAway is an asking no daemon answered because none was up, or
	// the one asked was handing over or exiting. That is a deploy's ordinary
	// state, or a closed Zettel's.
	ErrDaemonAway = errors.New("no daemon was up to make the intake")
)

// The briefs a fired binding's intake is composed from (prompts/).
const (
	BriefIntake           = "slack-reaction-intake"
	BriefNameRule         = "workspace-name-rule"
	BriefDirectives       = "slack-reaction-directives"
	BriefSubscribedStep   = "slack-reaction-subscribed"
	BriefPullAnnounced    = "slack-reaction-pr-announced"
	BriefPullOffered      = "slack-reaction-pr-offered"
	BriefOneShotDirective = "slack-reaction-one-shot"
)

// IntakeRequest is one fired binding's intake workspace: a backlogged peer of
// the settings' repository, with a fresh context, whose one turn names the
// task and forks itself into the workspace that does it.
type IntakeRequest struct {
	// RepoID is the repository it is created in.
	RepoID string
	// Name is its name, unique per trigger.
	Name string
	// Brief names the brief its first prompt is composed from
	// (prompts/<Brief>.md), always BriefIntake, and Values fills it. The
	// creator composes it (workspace.CreateIntake), so every intake's prompt
	// is composed in one place.
	Brief  string
	Values map[string]string
}

// IntakeCreator creates a fired binding's intake workspace. A request
// repeated under one name answers the workspace the first one made. A refusal
// for good is ErrUnknownRepository or ErrIntakeRefused, and a daemon that is
// not up is ErrDaemonAway.
type IntakeCreator interface {
	CreateSlackIntake(ctx context.Context, req IntakeRequest) error
}

// PollState is the reaction initiator's latest poll, as the status answers
// it. Exactly one of its shapes holds: Missing set (inactive); Polled false
// (not polled yet); Failure set (the latest poll failed); else the latest
// poll succeeded, firing Fired.
type PollState struct {
	Missing []string
	Polled  bool
	At      time.Time
	Fired   int
	Failure string
}

func (p PollState) snapshot() PollState {
	p.Missing = append([]string(nil), p.Missing...)
	return p
}

// DispatchID is a trigger's identity in the fired ledger: the first 16 hex
// digits of sha256(channel:ts:emoji), the gns-sockets plugin's, so one
// (message, emoji) fires once whether it was typed, reacted, or both.
func DispatchID(channel, ts, emoji string) string {
	sum := sha256.Sum256([]byte(channel + ":" + ts + ":" + emoji))
	return hex.EncodeToString(sum[:])[:16]
}

// IntakeName is the name of the intake EMOJI fired on the message at TS is
// owed: a legal workspace name whatever the emoji is, read as a slug
// (`white_check_mark` is `white-check-mark`). It ends in DISPATCHID, which makes
// it the trigger's alone: two emoji can share a slug, and two channels a TS.
func IntakeName(emoji, ts, dispatchID string) string {
	return slugrule.From("slack-intake-" + emoji + "-" + ts + "-" + dispatchID)
}

// runReactions polls on the cadence until ctx ends, the first poll at once.
func (w *Watcher) runReactions(ctx context.Context) {
	_ = w.deps.Pace.Loop(ctx, w.deps.Clock, PollCadence, func(ctx context.Context) { w.PollReactions(ctx) })
}

// PollCadence is PollEvery, slowed to two minutes on the phone hotspot
// (hotspotpace): a reaction trigger is then noticed within that, and no
// running agent turn waits on a poll.
var PollCadence = hotspotpace.Cadence{Normal: PollEvery, OnHotspot: 2 * time.Minute}

// PollReactions runs one poll, and answers whether the settings were
// complete enough to poll.
func (w *Watcher) PollReactions(ctx context.Context) bool {
	settings, err := w.deps.Store.SlackReactionSettings(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.deps.Log.Error(opReactions, "could not read the reaction settings; nothing is polled this time", dlog.WithCause(nil, err))
		}
		return false
	}
	if missing := settings.Missing(); len(missing) > 0 {
		w.setPolls(PollState{Missing: missing})
		return false
	}
	fired := 0
	searchErr := w.pollSearch(ctx, settings, &fired)
	reactionsErr := w.pollReacted(ctx, settings, &fired)
	state := PollState{Polled: true, At: w.deps.Clock.Now(), Fired: fired}
	if err := errors.Join(searchErr, reactionsErr); err != nil {
		state.Failure = err.Error()
		w.deps.Log.Info(opReactions, "a reaction poll failed in part; the next poll reads again", dlog.WithCause(dlog.Context{"fired": fired}, err))
	} else {
		w.deps.Log.Debug(opReactions, "polled the watch user's messages and reactions", dlog.Context{"fired": fired})
	}
	w.setPolls(state)
	return true
}

func (w *Watcher) setPolls(p PollState) {
	w.mu.Lock()
	w.polls = p
	w.mu.Unlock()
}

// pollSearch fires every bound shortcode typed in the watch user's messages
// since the latest complete search began, less IndexAllowance, and no
// further back than MaxLookback; then records this search's start as where
// the next one reads on from. A search that fails, or reaches its page cap
// before its window's start, records nothing, so the next one reads the
// same window again.
func (w *Watcher) pollSearch(ctx context.Context, settings watcherstore.SlackReactionSettings, fired *int) error {
	began := w.deps.Clock.Now()
	oldest := SearchWindowStart(began, settings.SearchedThrough)
	for page := 1; page <= searchPageCap; page++ {
		res, err := w.deps.GNS.Search(ctx, SearchQuery(settings.WatchUser), page)
		if err != nil {
			return fmt.Errorf("search the watch user's messages: %w", err)
		}
		pastWindow := false
		for _, m := range res.Messages {
			at, ok := slackTime(m.TS)
			if !ok || at.Before(oldest) {
				pastWindow = pastWindow || ok
				continue
			}
			for _, b := range settings.Bindings {
				if strings.Contains(m.Text, ":"+b.Emoji+":") {
					before := *fired
					w.fire(ctx, settings, b, m.Channel, m.TS, m.Permalink, fired)
					if *fired > before && settings.SearchedThrough != nil && at.Before(*settings.SearchedThrough) {
						w.deps.Log.Info(opReactions, "a typed trigger surfaced only in a later search; Slack's search indexed it late", dlog.Context{
							"channel": m.Channel, "ts": m.TS, "emoji": b.Emoji, "index_lag_ms": settings.SearchedThrough.Sub(at).Milliseconds()})
					}
				}
			}
		}
		if len(res.Messages) == 0 || pastWindow || page >= res.Pages {
			if err := w.deps.Store.RecordSlackReactionSearch(ctx, began); err != nil {
				return fmt.Errorf("record where the next search reads on from: %w", err)
			}
			return nil
		}
	}
	return fmt.Errorf("the search read its cap of %d pages without reaching its window's start (%s); the next search reads the same window", searchPageCap, oldest.UTC().Format(time.RFC3339))
}

// SearchQuery is the Slack search for USER's messages. It names the user by
// id, so no lookup of their handle is needed and a renamed handle still
// matches.
func SearchQuery(user string) string { return "from:<@" + user + ">" }

// SearchWindowStart is the oldest message a search beginning at BEGAN reads:
// IndexAllowance before the latest complete search's start (SEARCHED, nil
// before the first), and never more than MaxLookback before BEGAN.
func SearchWindowStart(began time.Time, searched *time.Time) time.Time {
	floor := began.Add(-MaxLookback)
	if searched == nil {
		return floor
	}
	if from := searched.Add(-IndexAllowance); from.After(floor) {
		return from
	}
	return floor
}

// pollReacted fires every bound emoji the watch user reacted with, after the
// baseline; the first read records the standing ones without firing.
func (w *Watcher) pollReacted(ctx context.Context, settings watcherstore.SlackReactionSettings, fired *int) error {
	reacted, err := w.deps.GNS.ListReacted(ctx, settings.WatchUser)
	if err != nil {
		return fmt.Errorf("list the watch user's reactions: %w", err)
	}
	if settings.BaselinedAt == nil {
		var standing []watcherstore.SlackReactionTrigger
		for _, m := range reacted {
			for _, emoji := range m.Emojis {
				if _, bound := settings.Binding(emoji); bound {
					standing = append(standing, watcherstore.SlackReactionTrigger{DispatchID: DispatchID(m.Channel, m.TS, emoji), Channel: m.Channel, TS: m.TS, Emoji: emoji})
				}
			}
		}
		if err := w.deps.Store.RecordSlackReactionBaseline(ctx, standing, w.deps.Clock.Now()); err != nil {
			return fmt.Errorf("record the reaction baseline: %w", err)
		}
		w.deps.Log.Info(opReactions, "recorded the standing reactions as the baseline; only reactions added from now on fire", dlog.Context{"standing": len(standing)})
		return nil
	}
	for _, m := range reacted {
		for _, emoji := range m.Emojis {
			if b, bound := settings.Binding(emoji); bound {
				w.fire(ctx, settings, b, m.Channel, m.TS, m.Permalink, fired)
			}
		}
	}
	return nil
}

// slackTime reads a Slack timestamp (`seconds.micros`).
func slackTime(ts string) (time.Time, bool) {
	secs, micros, _ := strings.Cut(ts, ".")
	s, err := strconv.ParseInt(secs, 10, 64)
	if err != nil || s <= 0 {
		return time.Time{}, false
	}
	us, _ := strconv.ParseInt((micros + "000000")[:6], 10, 64)
	return time.Unix(s, us*1000), true
}

// fire fires B for the message at TS in CHANNEL, once ever. Its link is
// resolved and its intake composed first, and a failure of either leaves the
// trigger unmarked for the next poll; then the trigger is recorded fired and
// its intake owed, in one transaction, and the asking (runIntakes) is woken.
func (w *Watcher) fire(ctx context.Context, settings watcherstore.SlackReactionSettings, b watcherstore.SlackReactionBinding, channel, ts, link string, fired *int) {
	trigger := watcherstore.SlackReactionTrigger{DispatchID: DispatchID(channel, ts, b.Emoji), Channel: channel, TS: ts, Emoji: b.Emoji}
	fields := dlog.Context{"dispatch_id": trigger.DispatchID, "emoji": b.Emoji, "channel": channel, "ts": ts, "link": link}
	// Every poll reads the standing triggers again, so one that fired is
	// dropped before its link is asked for or its intake composed.
	if stood, err := w.deps.Store.SlackReactionFired(ctx, trigger.DispatchID); err != nil {
		w.notFired("ledger_unread", logsite.Msg("could not read whether a trigger fired already; it is not fired, and the next poll reads it again"), fields, trigger.DispatchID, err)
		return
	} else if stood {
		return
	}
	if link == "" {
		// Slack's listings name no link for a direct message, so it is asked
		// for; a failure leaves the trigger unmarked for the next poll.
		resolved, err := w.deps.GNS.Permalink(ctx, channel, ts)
		if err != nil {
			w.notFired("link_unresolved", logsite.Msg("Slack named no link for a triggering message and its link could not be resolved; it is not fired, and the next poll reads it again"), fields, trigger.DispatchID, err)
			return
		}
		link = resolved
		fields["link"] = link
	}
	values, err := w.intakeValues(b, channel, ts, link)
	if err != nil {
		w.notFired("directives_uncomposed", logsite.Msg("could not compose a bound emoji's intake directives; it is not fired, and the next poll reads it again"), fields, trigger.DispatchID, err)
		return
	}
	intake := watcherstore.SlackReactionIntake{DispatchID: trigger.DispatchID, RepoID: settings.RepoID, Name: IntakeName(b.Emoji, ts, trigger.DispatchID), Brief: BriefIntake, Values: values}
	fresh, err := w.deps.Store.MarkSlackReactionFired(ctx, trigger, intake, w.deps.Clock.Now())
	if err != nil {
		w.notFired("mark_unrecorded", logsite.Msg("could not record a trigger as fired; it is not fired, and the next poll reads it again"), fields, trigger.DispatchID, err)
		return
	}
	if !fresh {
		return
	}
	w.firingSettled(trigger.DispatchID)
	*fired++
	w.deps.Log.Info(opReactions, "a bound emoji fired; its intake workspace is owed", dlog.Merge(fields, dlog.Context{"intake": intake.Name}))
	select {
	case w.intakeOwed <- struct{}{}:
	default:
	}
}

// notFired records that a trigger could not fire for the reason WHY names,
// which MSG says. Every poll reads the trigger again, so a failure that lasts is
// recorded once at ERROR and is DEBUG after.
func (w *Watcher) notFired(why string, msg logsite.Message, fields dlog.Context, dispatchID string, err error) {
	level := dlog.LevelDebug
	w.mu.Lock()
	if !slices.Contains(w.unfired[dispatchID], why) {
		w.unfired[dispatchID] = append(w.unfired[dispatchID], why)
		level = dlog.LevelError
	}
	w.mu.Unlock()
	w.deps.Log.Log(level, opReactions, msg, dlog.WithCause(fields, err))
}

// firingSettled forgets why DISPATCHID could not fire, now that it has.
func (w *Watcher) firingSettled(dispatchID string) {
	w.mu.Lock()
	delete(w.unfired, dispatchID)
	w.mu.Unlock()
}

// runIntakes asks for every owed intake until ctx ends: at once, whenever a
// trigger fires, and again after intakeRetryGap while any is still owed. It
// runs beside the poll, so a create that takes minutes delays no reading of
// Slack.
func (w *Watcher) runIntakes(ctx context.Context) {
	for {
		var retry <-chan time.Time
		if w.AskOwedIntakes(ctx) {
			retry = w.deps.Clock.After(w.intakeRetryGap())
		}
		select {
		case <-ctx.Done():
			return
		case <-w.intakeOwed:
		case <-retry:
		}
	}
}

// intakeRetryGap is the wait before the next round of askings.
func (w *Watcher) intakeRetryGap() time.Duration {
	if w.failedRounds == 0 {
		return IntakeRetryEvery
	}
	return backoff.Doubling(IntakeRetryEvery, IntakeRetryMost, w.failedRounds)
}

// AskOwedIntakes asks the daemon once for every owed intake, and answers
// whether any is still owed. An intake is owed until the daemon answers it:
// made, or refused for good (ErrUnknownRepository, ErrIntakeRefused); or until
// its emoji is unbound. Every asking of one intake is the same request, so one
// whose answer was lost makes no second workspace. A daemon that is away
// (ErrDaemonAway) ends the round: the rest would find it away too.
func (w *Watcher) AskOwedIntakes(ctx context.Context) bool {
	owed, err := w.deps.Store.OwedSlackReactionIntakes(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.deps.Log.Error(opReactions, "could not read the owed intakes; they are read again", dlog.WithCause(nil, err))
		}
		return true
	}
	left, failed := false, false
	defer func() {
		if failed {
			w.failedRounds++
		} else {
			w.failedRounds = 0
		}
	}()
	for _, in := range owed {
		if ctx.Err() != nil {
			return true
		}
		settled, away := w.askIntake(ctx, in)
		if away {
			return true
		}
		if !settled {
			left, failed = true, true
		}
	}
	return left
}

// askIntake asks the daemon for IN, and answers whether it is owed no more,
// and whether the daemon was away.
func (w *Watcher) askIntake(ctx context.Context, in watcherstore.SlackReactionIntake) (settled, away bool) {
	fields := dlog.Context{"dispatch_id": in.DispatchID, "intake": in.Name, "repo_id": in.RepoID}
	err := w.deps.Intakes.CreateSlackIntake(ctx, IntakeRequest{RepoID: in.RepoID, Name: in.Name, Brief: in.Brief, Values: in.Values})
	switch {
	case err == nil:
		w.deps.Log.Info(opReactions, "a fired reaction's intake workspace was created", fields)
	case errors.Is(err, ErrUnknownRepository):
		w.deps.Log.Error(opReactions, "a fired reaction's repository is not in the daemon's registry; its intake is owed no more and creates nothing", dlog.WithCause(fields, err))
	case errors.Is(err, ErrIntakeRefused):
		w.deps.Log.Error(opReactions, "the daemon refused a fired reaction's intake for good; it is owed no more and creates nothing", dlog.WithCause(fields, err))
	case ctx.Err() != nil:
		w.deps.Log.Info(opReactions, "the Watcher stopped while it asked for a fired reaction's intake; the next one asks again", dlog.WithCause(fields, err))
		return false, false
	case errors.Is(err, ErrDaemonAway):
		// Expected at every deploy, and repeated while Zettel is closed, so
		// it begins no failing stretch.
		w.deps.Log.Debug(opReactions, "no daemon was up to make a fired reaction's intake workspace; it is asked for again", dlog.WithCause(fields, err))
		return false, true
	default:
		began, rerr := w.deps.Store.RecordSlackReactionIntakeFailure(ctx, in.DispatchID, w.deps.Clock.Now())
		switch {
		case rerr != nil:
			w.deps.Log.Error(opReactions, "could not create a fired reaction's intake workspace, nor record that asking for it fails; it is still owed and is asked for again", dlog.WithCause(fields, errors.Join(err, rerr)))
		case began:
			w.deps.Log.Error(opReactions, "could not create a fired reaction's intake workspace; it is still owed and is asked for again until it is answered", dlog.WithCause(fields, err))
		default:
			w.deps.Log.Debug(opReactions, "a fired reaction's intake workspace still cannot be created; it is asked for again", dlog.WithCause(fields, err))
		}
		return false, false
	}
	if err := w.deps.Store.SettleSlackReactionIntake(ctx, in.DispatchID); err != nil {
		w.deps.Log.Error(opReactions, "could not record a fired reaction's intake as answered; it is asked for again, which answers the same workspace", dlog.WithCause(fields, err))
		return false, false
	}
	return true, false
}

// ForkCommand is the create an intake runs to fork itself into B's
// workspace for the message LINK, with only <NAME> and <PRESCRIPTION> left
// for the intake to fill.
func ForkCommand(b watcherstore.SlackReactionBinding, link string) string {
	cmd := "zettel workspace create -repository here -relationship peer -lands-into main -origin-master -context fork -fork here -name <NAME> -prompt <PRESCRIPTION>"
	if b.Priority != nil {
		cmd += " -priority " + b.Priority.Spelled()
	}
	switch b.Thread {
	case watcherstore.SlackReactionAnnounced:
		cmd += " -slack-thread " + link + " -originator emoji-ack"
	case watcherstore.SlackReactionSubscribed:
		cmd += " -slack-thread " + link + " -slack-subscribe " + string(b.Mode)
	default:
		panic(fmt.Sprintf("slackwatch: a binding of %q relates to its thread as %q", b.Emoji, b.Thread))
	}
	switch {
	case b.OneShot:
		cmd += " -one-shot"
	case b.Thread == watcherstore.SlackReactionSubscribed:
		// THE INTAKE'S OWN CREATE NAMES ITS CHOICE, as every agent's does: only
		// the emoji-ack originator owes none.
		cmd += " -stays-open 'works with the user in its Slack thread'"
	}
	return cmd
}

// intakeValues composes the values BriefIntake is filled with for B's intake
// of the message at TS in CHANNEL: its directives, composed here from the
// binding's own briefs, and the fork command.
// Each brief is handed exactly the values its placeholders name.
func (w *Watcher) intakeValues(b watcherstore.SlackReactionBinding, channel, ts, link string) (map[string]string, error) {
	subscribed := ""
	if b.Thread == watcherstore.SlackReactionSubscribed {
		var err error
		if subscribed, err = w.deps.Briefs(BriefSubscribedStep, map[string]string{"link": link, "mode": string(b.Mode)}); err != nil {
			return nil, err
		}
	}
	pullBrief := BriefPullOffered
	if b.Thread == watcherstore.SlackReactionAnnounced {
		pullBrief = BriefPullAnnounced
	}
	pulls, err := w.deps.Briefs(pullBrief, map[string]string{"link": link})
	if err != nil {
		return nil, err
	}
	oneShot := ""
	if b.OneShot {
		if oneShot, err = w.deps.Briefs(BriefOneShotDirective, map[string]string{"emoji": b.Emoji}); err != nil {
			return nil, err
		}
	}
	directives, err := w.deps.Briefs(BriefDirectives, map[string]string{"link": link, "channel": channel, "ts": ts, "emoji": b.Emoji,
		"subscribed": subscribed, "pull_requests": pulls, "one_shot": oneShot})
	if err != nil {
		return nil, err
	}
	nameRule, err := w.deps.Briefs(BriefNameRule, nil)
	if err != nil {
		return nil, err
	}
	return map[string]string{"name_rule": nameRule, "link": link, "channel": channel, "ts": ts, "emoji": b.Emoji,
		"fork_command": ForkCommand(b, link), "directives": directives}, nil
}
