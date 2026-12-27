# The footer tokens cell states the context growth beside the turn's new input

- The cell read as a context size while it is a cost: it counts all new input of
  the turn, compactions included, so it can pass 600k while the topbar's context
  chip says 300k.
- `frontend.v1.FooterTokensCell.context` is a new optional element message,
  `frontend.v1.FooterTokensCellContext`, drawn as `+82k context` before
  `667k new input`.
- It is the growth since the turn opened or was last cut, from the same reading
  as the topbar's chip. It is unset when no reading states one.
- A narrow footer drops the context element first: the chip already states the
  context's size, and the new input is stated nowhere else on screen.

The turn's accounting also outlives a handover or a restart. It adds no wire
message: the daemon reads the turn's usage back from the conversation's record
and keeps the rest in its state
(`daemon/internal/resolve/footer/turnrecord.go`).
