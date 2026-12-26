package wsm

import (
	"database/sql"
	"fmt"

	"zettel/daemon/internal/semver"
)

// versionIncrementDDL is the layout-49 addition. It adds:
//
//   - merge_queue.source_version_part: the part a merge's increment moves
//     (semver.Part); NULL on a merge that carries none, which is every
//     existing row.
//   - merge_queue.source_changelog_line: the increment's changelog line, set
//     exactly when source_version_part is.
//
// IT IS ADDITIVE: the previous build's INSERTs name neither column, so a row
// it writes takes NULL, a merge with no increment, which is exactly what that
// build asked for. The fresh-file schema appends this same text (schemareplay_test.go),
// so a migrated file and a created one cannot differ.
const versionIncrementDDL = `
ALTER TABLE merge_queue ADD COLUMN source_version_part INTEGER;
ALTER TABLE merge_queue ADD COLUMN source_changelog_line TEXT;
`

// versionPart and versionLine spell an increment as its two columns: NULL and
// NULL for none.
func versionPart(v *VersionIncrement) any {
	if v == nil {
		return nil
	}
	return int64(v.Part)
}

func versionLine(v *VersionIncrement) any {
	if v == nil {
		return nil
	}
	return v.ChangelogLine
}

// scanVersion reads the two columns back. Exactly both or neither is set: a
// row with one alone was not written by insertRequest, and is refused rather
// than read as no increment.
func scanVersion(part sql.NullInt64, line sql.NullString) (*VersionIncrement, error) {
	if part.Valid != line.Valid {
		return nil, fmt.Errorf("a version increment's part and changelog line are set together, not part %v and line %v", part.Valid, line.Valid)
	}
	if !part.Valid {
		return nil, nil
	}
	return &VersionIncrement{Part: semver.Part(part.Int64), ChangelogLine: line.String}, nil
}
