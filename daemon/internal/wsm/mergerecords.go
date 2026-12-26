package wsm

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"zettel/daemon/internal/mergerecord"
	"zettel/shared/dlog"
)

// mergeRecordEventsDDL is the layout-280 addition: the append-only histories of
// merges (internal/mergerecord), one row per event. The primary key is what
// makes two writers of one record impossible: the second append of a number
// fails. IT IS ADDITIVE: a table the previous build never names.
const mergeRecordEventsDDL = `
CREATE TABLE merge_record_events (
  record_id TEXT NOT NULL,
  seq       INTEGER NOT NULL,
  ended     INTEGER NOT NULL,
  event     TEXT NOT NULL,
  PRIMARY KEY (record_id, seq)
);
`

// AppendMergeRecordEvent appends EVENT to the history of record ID. An event
// whose number the record holds already is refused.
func (s *store) AppendMergeRecordEvent(ctx context.Context, id string, event mergerecord.Event) error {
	const op = "daemon.wsm.append_merge_record_event"
	fields := dlog.Context{"record": id, "seq": event.Seq}
	doc, err := json.Marshal(event)
	if err == nil && (id == "" || event.Seq == 0) {
		err = fmt.Errorf("wsm: a merge record event names its record and its number")
	}
	if err != nil {
		s.log.Error(op, "refused a merge record event", withError(fields, err))
		return err
	}
	ended := 0
	if event.End != "" {
		ended = 1
	}
	return s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO merge_record_events (record_id, seq, ended, event) VALUES (?, ?, ?, ?)`,
			id, event.Seq, ended, string(doc))
		return err
	})
}

// MergeRecordHistory loads record ID's history, all-or-nothing; empty when the
// store holds no such record.
func (s *store) MergeRecordHistory(ctx context.Context, id string) (mergerecord.History, error) {
	var out mergerecord.History
	err := s.read(ctx, "daemon.wsm.merge_record_history", dlog.Context{"record": id}, func(ctx context.Context) error {
		rows, err := s.q(ctx).QueryContext(ctx, `SELECT seq, event FROM merge_record_events WHERE record_id = ? ORDER BY seq`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		var loaded mergerecord.History
		for rows.Next() {
			var (
				seq   uint64
				doc   string
				event mergerecord.Event
			)
			if err := rows.Scan(&seq, &doc); err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(doc), &event); err != nil {
				return &DecodeError{Table: "merge_record_events", Row: id, Field: "event", Err: err}
			}
			if event.Seq != seq || seq != uint64(len(loaded)+1) {
				return &DecodeError{Table: "merge_record_events", Row: id, Field: "seq",
					Err: fmt.Errorf("event %d of the history is numbered %d in row %d", len(loaded)+1, event.Seq, seq)}
			}
			loaded = append(loaded, event)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		out = loaded
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// LiveMergeRecords answers the ids of every record that has not ended, in id
// order.
func (s *store) LiveMergeRecords(ctx context.Context) ([]string, error) {
	var out []string
	err := s.read(ctx, "daemon.wsm.live_merge_records", nil, func(ctx context.Context) error {
		rows, err := s.q(ctx).QueryContext(ctx,
			`SELECT record_id FROM merge_record_events GROUP BY record_id HAVING MAX(ended) = 0 ORDER BY record_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var loaded []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			loaded = append(loaded, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		out = loaded
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
