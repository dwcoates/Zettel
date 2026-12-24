package drain

import "zettel/logging/clock"

// Clock is the controller's view of time; see zettel/logging/clock.
type Clock = clock.Clock

// SystemClock is the production Clock.
type SystemClock = clock.System
