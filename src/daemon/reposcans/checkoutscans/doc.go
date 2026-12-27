// Package checkoutscans holds the checks of the whole checkout that a shell
// harness once walked it for: that every test entry point runs at background
// priority, that no file but the resolvers spells a default path of Zettel's
// home, that no file names a person, that nothing the
// lifecycle runs pushes a release, that every system's manifest and every
// npm package is accounted for, and that neither the daemon nor the webapp
// reads the store's own half of a record.
//
// They are apart from the harness of the script they concern because a harness
// that walks the checkout has the checkout for its input, so every change
// reran the script's own cases too (2026-12-23: five harnesses reused nothing
// in a day of gates, 82 CPU-seconds a gate between them). They are a package
// of their own, linking none of the daemon's, so a change that reruns them
// costs the scans alone.
//
// EVERY SCAN FAILS WHEN IT FINDS NOTHING TO READ. A listing the unit's
// profile refuses comes back empty rather than failing, and a scan of nothing
// would pass.
package checkoutscans
