// Package layout resolves where Zettel's own files stand in its checkout, as
// the tracked file .zettel/layout.json names them. It is the Go resolver of
// src/proto/vocab/layout.json's contract, which every other runtime's resolver is
// asserted against too. No other Go code joins the path of a listed location
// (src/daemon/reposcans/checkoutscans).
//
// Nothing here has a default: a missing or malformed file, or a missing entry,
// is an error naming the file.
package layout

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"zettel/shared/atomicfile"
)

const (
	// File is the layout file, relative to the repository root. It never
	// moves, and it is what identifies a checkout of Zettel.
	File = ".zettel/layout.json"
	// InstalledFile is the record of where the installed artifacts are,
	// relative to the repository root. It is written by a build and a deploy,
	// never tracked.
	InstalledFile = ".zettel/installed.json"
)

// Source is a tracked location, read anew at each use: a landing moves it
// under a running process.
type Source string

// The sources Go reads.
const (
	Vocab                Source = "vocab"
	Prompts              Source = "prompts"
	Elisp                Source = "elisp"
	BuildScript          Source = "build_script"
	RequirementsScript   Source = "requirements_script"
	RequirementsManifest Source = "requirements_manifest"
	WifiHelperBuild      Source = "wifi_helper_build"
	LandDirectScript     Source = "land_direct_script"
	LogsScript           Source = "logs_script"
)

// Artifact is a built location, which exists where the layout names it only
// once a deploy has installed it there.
type Artifact string

// The artifacts.
const (
	Daemon Artifact = "daemon"
	Shim   Artifact = "shim"
	Webapp Artifact = "webapp"
)

// Places are the absolute paths of the three artifacts.
type Places struct {
	Daemon, Shim, Webapp string
}

// Holds reports whether root carries the layout file, and so is a checkout of
// Zettel.
func Holds(root string) bool {
	info, err := os.Stat(abs(root, File))
	return err == nil && info.Mode().IsRegular()
}

// SourcePath is where source S stands in root, as root's layout names it now.
func SourcePath(root string, s Source) (string, error) {
	return entry(root, "sources", string(s))
}

// Targets are where root's layout says its artifacts are to be installed.
func Targets(root string) (Places, error) {
	return places(func(a Artifact) (string, error) { return entry(root, "artifacts", string(a)) })
}

// Installed is where root's installed artifacts are: the record's answer when
// there is one, else the layout's targets. A record that is there and cannot
// be read in full is an error, never passed over for the layout.
func Installed(root string) (Places, error) {
	file := abs(root, InstalledFile)
	body, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return Targets(root)
	}
	if err != nil {
		return Places{}, fmt.Errorf("layout: read %s: %w", file, err)
	}
	var record map[string]json.RawMessage
	if err := json.Unmarshal(body, &record); err != nil {
		return Places{}, fmt.Errorf("layout: %s is not a JSON object: %w", file, err)
	}
	return places(func(a Artifact) (string, error) { return value(root, file, string(a), record) })
}

// WriteInstalled records that root's installed artifacts are at p, each of
// which lies beneath root.
func WriteInstalled(root string, p Places) error {
	record := map[Artifact]string{}
	for a, at := range map[Artifact]string{Daemon: p.Daemon, Shim: p.Shim, Webapp: p.Webapp} {
		rel, err := filepath.Rel(root, at)
		if err != nil {
			return fmt.Errorf("layout: record the installed %s: %w", a, err)
		}
		rel = filepath.ToSlash(rel)
		if err := valid(rel); err != nil {
			return fmt.Errorf("layout: record the installed %s %s beneath %s: %w", a, at, root, err)
		}
		record[a] = rel
	}
	body, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return fmt.Errorf("layout: encode the installed record: %w", err)
	}
	file := abs(root, InstalledFile)
	if err := atomicfile.Replace(file, append(body, '\n'), atomicfile.Options{Mode: 0o644, Sync: true}); err != nil {
		return fmt.Errorf("layout: write %s: %w", file, err)
	}
	return nil
}

func abs(root, rel string) string { return filepath.Join(root, filepath.FromSlash(rel)) }

func places(at func(Artifact) (string, error)) (Places, error) {
	var p Places
	for _, one := range []struct {
		artifact Artifact
		into     *string
	}{{Daemon, &p.Daemon}, {Shim, &p.Shim}, {Webapp, &p.Webapp}} {
		got, err := at(one.artifact)
		if err != nil {
			return Places{}, err
		}
		*one.into = got
	}
	return p, nil
}

// ArtifactEntry is artifact a as root's layout names it, relative to the
// repository root.
func ArtifactEntry(root string, a Artifact) (string, error) {
	file, body, err := read(root)
	if err != nil {
		return "", err
	}
	return ParseArtifactEntry(body, file, a)
}

// ParseArtifactEntry is ArtifactEntry of a layout file's bytes, read from
// somewhere other than a checkout on disk, such as a commit. File names those
// bytes in an error.
func ParseArtifactEntry(body []byte, file string, a Artifact) (string, error) {
	return parse(body, file, "artifacts", string(a))
}

// read is root's layout file, its path and its bytes.
func read(root string) (string, []byte, error) {
	file := abs(root, File)
	body, err := os.ReadFile(file)
	if err != nil {
		return "", nil, fmt.Errorf("layout: read %s: %w", file, err)
	}
	return file, body, nil
}

// entry reads root's layout file and resolves group's name in it.
func entry(root, group, name string) (string, error) {
	file, body, err := read(root)
	if err != nil {
		return "", err
	}
	rel, err := parse(body, file, group, name)
	if err != nil {
		return "", err
	}
	return abs(root, rel), nil
}

// parse is group's name among the bytes of the layout file named file.
func parse(body []byte, file, group, name string) (string, error) {
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", fmt.Errorf("layout: %s is not a JSON object: %w", file, err)
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(doc[group], &entries); err != nil {
		return "", fmt.Errorf("layout: %s holds no %q object: %w", file, group, err)
	}
	return relative(file, name, entries)
}

// value is name's path among entries, which file holds, beneath root.
func value(root, file, name string, entries map[string]json.RawMessage) (string, error) {
	rel, err := relative(file, name, entries)
	if err != nil {
		return "", err
	}
	return abs(root, rel), nil
}

// relative is name's path among entries, which file holds, as written.
func relative(file, name string, entries map[string]json.RawMessage) (string, error) {
	raw, ok := entries[name]
	if !ok {
		return "", fmt.Errorf("layout: %s has no %q entry", file, name)
	}
	var rel string
	if err := json.Unmarshal(raw, &rel); err != nil {
		return "", fmt.Errorf("layout: %s's %q entry is not a string: %w", file, name, err)
	}
	if err := valid(rel); err != nil {
		return "", fmt.Errorf("layout: %s's %q entry: %w", file, name, err)
	}
	return rel, nil
}

// valid holds rel to the one clean form of a path inside the checkout.
func valid(rel string) error {
	if rel == "" || rel == "." || rel == ".." || path.IsAbs(rel) || path.Clean(rel) != rel || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("%q is not a clean path relative to the repository root", rel)
	}
	return nil
}
