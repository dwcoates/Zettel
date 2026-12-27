package displaystate

import (
	"testing"
)

func TestOnlyANamedFooterPanelIsTellable(t *testing.T) {
	for _, panel := range FooterPanels {
		if !panel.Tellable() {
			t.Errorf("%q is not tellable, want every choice of a page's to be", panel)
		}
	}
	for _, panel := range []FooterPanel{FooterPanelNeverTold, "merges"} {
		if panel.Tellable() {
			t.Errorf("%q is tellable, want it refused", panel)
		}
	}
}
