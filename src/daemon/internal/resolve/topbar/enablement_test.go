package topbar

import (
	"strings"
	"testing"
)

func TestEnablementChipProjectsTheMark(t *testing.T) {
	tests := []struct {
		name     string
		disabled bool
		click    string
	}{
		{"enabled", false, "click to disable"},
		{"disabled", true, "click to enable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			chip := enablementChip(tt.disabled)

			// Assert.
			if (chip.GetDisabled() != nil) != tt.disabled || (chip.GetEnabled() != nil) == tt.disabled {
				t.Fatalf("chip = %v, want the %s arm alone", chip, tt.name)
			}
			if !strings.Contains(chip.GetTooltip().GetText(), tt.click) {
				t.Fatalf("tooltip %q does not say %q", chip.GetTooltip().GetText(), tt.click)
			}
		})
	}
}

func TestTheEnablementChipDrawsTheNamingsMarkWithNoSession(t *testing.T) {
	// Arrange.
	h := newHarness(t)

	// Act.
	h.r.SetNaming(testWS, Naming{Name: "topic", ConfigDir: "/Users/dev/.claude", Disabled: true})
	h.r.SetAccount(testWS, testAccount("dev@example.com"))

	// Assert.
	if chip := h.view(t).GetEnablement(); chip.GetDisabled() == nil {
		t.Fatalf("chip = %v, want disabled", chip)
	}
}

func TestADisabledChangeIsDrawn(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.r.SetNaming(testWS, Naming{Name: "topic", ConfigDir: "/Users/dev/.claude"})
	h.r.SetAccount(testWS, testAccount("dev@example.com"))

	// Act.
	h.r.SetDisabled(testWS, true)

	// Assert.
	if chip := h.view(t).GetEnablement(); chip.GetDisabled() == nil {
		t.Fatalf("chip = %v, want disabled after the change", chip)
	}
}
