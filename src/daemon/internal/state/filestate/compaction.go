package filestate

import (
	"time"
)

// CompactionBound bounds one compaction, from its ask for the turn to its emptied
// log. Measured on 2026-12-24 on clones of the live file, 3,355 MB before and 113
// MB after: 1.4, 2.3, 2.9, 3.3 and 7.6 s at host load 30 to 44, and 2.2 to 3.6 s
// over eight earlier runs. What varies is the host's disk. The bound is 2.6 times
// the longest.
//
// THE BOUND IS LONGER THAN WHAT WAITS ON AN ORDINARY WRITE. Each of these gives up
// after 10 s: a unary call of Emacs's (zettel-workspace-connect-unary-timeout-seconds),
// one submission of the held-prompt ingress (heldingress.DefaultSubmitBound) and a
// report of the Watcher's (reportBound). The longest compaction measured is inside
// them; one that runs past 10 s fails the calls that wait for it.
//
// THE WORDS OF A PROMPT AMONG THEM ARE LATE, NOT LOST. Emacs writes it to the
// ingress, which submits it again under the same idempotency key. What it referred
// to is not in the ingress's entry (heldingress.Entry): the quote or card it was
// about, or the ask it answered. An update of a response and an edit of a held
// prompt are not written there at all: the user is told, keeps the words and sends
// them again.
const CompactionBound = 20 * time.Second

// FreeSpaceKept is how much free space the file keeps. SQLite fills free pages
// before it grows the file, so ordinary deletes and writes give nothing back.
const FreeSpaceKept = 16 << 20

// LogBytesKept is how large the write-ahead log's file may stay. Its ordinary
// high-water mark is 4 MiB, the 1000 pages at which a commit copies it.
const LogBytesKept = 16 << 20
