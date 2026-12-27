<!-- used by: src/daemon/internal/workspace/gatepass.go (TellColdGatePassFailed, the notice a workspace's agent is told when the pass of a cold gate its `zettel workspace prompt` or create started failed before any compaction began); placeholders: {{workspace}}, {{why}} -->
The prompt you sent `{{workspace}}` met its cold gate, and Zettel tried to pass the gate for you by compacting `{{workspace}}`'s whole context with Haiku. It could not begin the compaction, so nothing was compacted, the gate still stands, and your prompt waits at it, undelivered:

{{why}}

The user answers the gate on its card, and your prompt is delivered once the session comes up. Notice only; act only if your work depends on that prompt being delivered.
