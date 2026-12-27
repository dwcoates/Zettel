# Emacs is told what the next prompt refers to

A prompt the daemon did not take is written to disk by Emacs and submitted later. What the person had selected, highlighted or asked about when they pressed send lived in the daemon alone, so the later submission had lost it.

Designed autonomously (no co-design was asked for).

## Assumptions

- Objective: a prompt tried again means what it meant the first time, and one whose reference can no longer be found is never delivered without it in silence.
- Systems: the daemon (server, chat, held-prompt ingress, feed), and the editor (host watch, composer, held entries). The webapp draws the held card and needs no change: its refused badge already has a detail of its own.
- The change is additive on the wire: one arm of one push.
- The held entry is a file format, not a proto message. It is described in `src/daemon/ARCHITECTURE.md`, "heldingress".

## Iteration sequence

1. The host push and its arms.
2. The comments of the selection push, which stated the same fact.
3. The held card's refused badge.

## Landed changes

### zettel.v1.WatchHostWorkspaceResponse.next_prompt_reference

- WHAT: a state arm carrying `zettel.v1.HostWorkspaceNextPromptReference`: nothing, the question about a card, the highlighted words of a final response, the selected bubble, or a chat thread's answer.
- WHY ONE PUSH: the daemon resolves the precedence between question, highlight and selection, so Emacs never does and the two cannot disagree. The rule stays where a sent prompt already applies it.
- WHY STATE: Emacs has to know it at the instant of the send, when the daemon may no longer answer. A late subscriber is sent the reference in force first.
- WHY EMACS ECHOES IT WHOLE: Emacs reads which arm is set, and the daemon reads the rest when it takes the held entry. An arm's fields can grow without a change in Emacs.
- THE CHAT THREAD'S ARM names the node and the highlighted words, not the answer's revision: the daemon reads the revision when it submits, as it does for a question sent directly.

### zettel.v1.HostWorkspaceSelection

- WHAT: the comments no longer say what the next prompt replies to. No field changed.
- WHY: a selection is outranked by a highlight and by a question, so the selection push could not say it truthfully. One push now states it.

### frontend.v1.HeldIngressPromptBadgeRefused

- WHAT: the comments also cover a prompt whose reference can no longer be found, which is not tried again. No field changed.
- WHY NOT A NEW ARM: the card has the same color and the same place, and the badge's detail carries the sentence that tells the two apart.

## An editor or a daemon of another build

- An Emacs of an older build never receives the arm. A daemon's first frame to each connecting Emacs is its verdict on that Emacs's Lisp (`deploy.Deployer.ElispVerdict`); a stale one reloads and dials again before it opens any workspace's stream (`src/emacs/lisp/daemon-link.el`). Its decoder would otherwise drop the push and log an error for each one, so this order is what the change rests on, and no field asks an editor whether it knows the arm.
- An Emacs of this build on an older daemon receives no push, and writes its entries as before.
- An older daemon does not read an entry that carries a reference: such an entry has a file name of its own, which the older ingress does not match, so it stays on disk for the daemon that can read it.

## Vetting

Nothing rests on an unverified assumption about an outside system, so there is no vetting register.
