// Package rootmarker names the file a test finds the repository's root by.
// It is its own package so the runner can place that file for the tests that
// look for it (internal/reuse) without linking the testing package
// (internal/testdir).
package rootmarker

// File, relative to the repository's root, is a file only a Zettel checkout
// holds.
const File = "proto/vocab/home.json"

// FinderPackage is the import path of the package that looks for File above
// a test's directory. A test binary that links it reads File.
const FinderPackage = "zettel/testrun/internal/testdir"
