<!-- used by: src/daemon/internal/workspace/gatepass.go (TellColdGatePassFailed, the notice a workspace's agent is told when the pass of a cold gate its `zettel workspace prompt` or create started began its compaction and failed); placeholders: {{workspace}}, {{why}} -->
The prompt you sent `{{workspace}}` met its cold gate, and Zettel passed the gate for you by compacting `{{workspace}}`'s whole context with Haiku. The compaction, or opening the session after it, failed, so the gate stands again and your prompt still waits at it, undelivered:

{{why}}

Zettel does not retry the compaction for this prompt. The user answers the gate on its card, and your prompt is delivered once the session comes up. Notice only; act only if your work depends on that prompt being delivered.
