package viewapi

// THE SHARED COLUMNS a parent's footer draws on its child's row
// (frontend.v1.FooterChildRow short_summary, tokens and model): the very text
// this strip draws for the child's own workspace, told to whoever draws it
// elsewhere.
//
// ONE COMPUTATION, TWO DRAWINGS. render builds the strip's title, context
// chip and model button from sharedColumns, and the sink is told the same
// output, so a footer row can never state a figure, a model or a summary the
// child's own topbar does not (2026-12-04: a row drew the session total
// through another formatter while the topbar's chip drew the live context).

// SharedColumns are the strings a workspace's topbar draws in the cells a
// footer child row repeats. Each is the drawn text verbatim, empty while the
// topbar draws nothing there.
type SharedColumns struct {
	// Title is the title line's text (frontend.v1.TopbarTitle.text).
	Title string
	// Tokens is the context chip's text (frontend.v1.TopbarContextChip.text).
	Tokens string
	// Model is the model button's text, the selection's display name
	// (frontend.v1.TopbarModelSelector.selected's display_name).
	Model string
}
