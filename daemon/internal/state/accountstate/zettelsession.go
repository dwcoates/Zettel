package accountstate

import (
	"errors"
	"fmt"
	"time"

	"zettel/daemon/internal/dlog"
)

// SessionBegan is what began Zettel's session.
type SessionBegan string

// The causes a session can have.
const (
	// SessionBeganLogin is a login made through Zettel's own login flow.
	SessionBeganLogin SessionBegan = "login"
	// SessionBeganEditorStart is this Emacs starting.
	SessionBeganEditorStart SessionBegan = "editor_start"
)

// ZettelSession is Zettel's session as it is persisted.
type ZettelSession struct {
	// StartedAt is when the session began.
	StartedAt time.Time
	// Began is what began it.
	Began SessionBegan
}

// LogContext is the session's structured context, the one shape every record
// about a session carries.
func (s ZettelSession) LogContext() dlog.Context {
	return dlog.Context{
		"started_at": s.StartedAt.UTC().Format(time.RFC3339Nano),
		"began":      string(s.Began),
	}
}

// Validate refuses a session the table could not hold faithfully.
func (s ZettelSession) Validate() error {
	switch {
	case s.StartedAt.IsZero():
		return errors.New("wsm: a session has the instant it began")
	case s.Began != SessionBeganLogin && s.Began != SessionBeganEditorStart:
		return fmt.Errorf("wsm: %q is not a cause a session can have", s.Began)
	}
	return nil
}
