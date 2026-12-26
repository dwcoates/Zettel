package displaystate

// DefaultFeedTextScale is the feed text zoom multiplier when no preference has
// ever been set. An ABSENT feed_text_scale row means exactly this — "nobody has
// zoomed yet", a legitimate value rather than a missing one — so FeedTextScale
// answers it without an error. The daemon's clamp range is defined in the
// server package (which owns the step and the bounds); this is only the
// persistence default.
const DefaultFeedTextScale = 1.0
