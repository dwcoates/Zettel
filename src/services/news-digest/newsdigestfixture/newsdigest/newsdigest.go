// Package newsdigest re-exports what the daemon's tests take from the service's
// newsdigest package. Only tests import it.
package newsdigest

import src "zettel/services/news-digest/internal/newsdigest"

const (
	EnvStartDelay = src.EnvStartDelay
)
