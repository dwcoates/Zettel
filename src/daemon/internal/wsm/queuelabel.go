package wsm

// queueLabelDDL is the layout-269 addition: the word the sidebar once drew a
// workspace's merge at work with, and when it was given that word. Both columns
// stand unread and unwritten since the sidebar draws a merge's record
// (merge_record_events); an older daemon still writes them through a handover.
const queueLabelDDL = `
ALTER TABLE workspaces ADD COLUMN queue_label TEXT;
ALTER TABLE workspaces ADD COLUMN queue_label_since INTEGER;
`
