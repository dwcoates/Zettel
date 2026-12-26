# Refusing a subscription to a finished workspace

A workspace subscription now ends by itself once the workspace it follows has
finished and nothing more of it is left to tell. Subscribing to a workspace
already in that state would store a row that never tells anything and that only
the next boot removes, so it is refused. Designed autonomously.

## Assumptions

- The only reader of the refusal is the `zettel` command, which says it to the
  agent that asked.
- The change is additive: an older command reads the new arm as a cause it does
  not know, and still fails.
- The footer needs no wire change. It already draws the stored subscriptions,
  so a subscription's end leaves it by the push that exists.

## Iteration sequence

One package, one stage: the refusal's arm.

## Landed changes

### `SubscribeWorkspaceError` gains `followed_finished`

- WHAT: an arm saying the followed workspace has finished with nothing left to
  tell, holding how its work ended as a nested choice (landed, delivered,
  abandoned).
- WHY: the caller asked for news that already happened, so the refusal carries
  the news itself. The three outcomes are arms and not text, since the state
  records exactly these three. An unset choice is a finish recorded before the
  daemon recorded outcomes.
- CONSEQUENCES: a finished workspace whose landing still awaits its deploy's end
  is not refused. The server asks before it stores and again after, because the
  workspace can finish in between; the second refusal ends what was stored.

### The subscription's lifetime is stated on the endpoint

- WHAT: the endpoint's comment lists every way a subscription ends.
- WHY: it named only the subscriber's own acts and a forgotten workspace.
- CONSEQUENCES: a daemon taking over ends nothing until it writes the state
  alone. In one rare order it can end a subscription early: the daemon before it
  still holds an untold edge of a workspace that finishes under the new one. The
  subscriber then misses that notice, and nothing else.
