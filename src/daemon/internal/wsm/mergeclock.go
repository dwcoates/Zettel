package wsm

// mergeQueueClockDDL is the layout-180 addition: each merge queue entry's
// clock (MergeClock). Rows already queued take the clock their state and
// slot give them from what the file knows: an active row's stretch from its
// slot moment, a waiting row's from when it was put in line, with no waiting
// before it, since no earlier stretch was ever recorded. A fresh file and
// the 179 -> 180 migration write the one text.
//
// IT IS ADDITIVE: new columns with defaults the previous build never names.
const mergeQueueClockDDL = `
ALTER TABLE merge_queue ADD COLUMN clock_phase INTEGER NOT NULL DEFAULT 0;
ALTER TABLE merge_queue ADD COLUMN clock_since INTEGER NOT NULL DEFAULT 0;
ALTER TABLE merge_queue ADD COLUMN clock_waited INTEGER NOT NULL DEFAULT 0;
ALTER TABLE merge_queue ADD COLUMN clock_held INTEGER NOT NULL DEFAULT 0;
UPDATE merge_queue SET
  clock_phase = CASE
    WHEN slot IN (4, 5) THEN 2
    WHEN slot = 2 AND state = 1 THEN 2
    WHEN slot IN (1, 2, 6) THEN 1
    ELSE 0
  END,
  clock_since = CASE
    WHEN slot IN (4, 5) THEN slot_since
    WHEN slot = 2 AND state = 1 THEN slot_since
    WHEN slot IN (1, 2, 6) THEN enqueued_at
    ELSE 0
  END;
`
