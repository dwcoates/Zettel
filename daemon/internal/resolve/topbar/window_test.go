package topbar

import (
	"testing"

	frontendv1 "zettel/proto/frontend/v1"
	"zettel/shared/ids"
)

func TestTheChipWearsTheColorOfItsOwnFigure(t *testing.T) {
	tests := []struct {
		name string
		act  func(h *harness)
		want frontendv1.TokenHeatBand
	}{
		{
			name: "the vendor's reading, whatever its window",
			act: func(h *harness) {
				h.r.OnSessionUpdate(testWS, contextUsage(300_000, 1_000_000, 30, "claude-opus-5"))
			},
			want: frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_ORANGE,
		},
		{
			name: "the standing cold gate's count",
			act: func(h *harness) {
				h.r.SetColdGate(testWS, ColdGate{Standing: true, ContextTokens: 500_000})
			},
			want: frontendv1.TokenHeatBand_TOKEN_HEAT_BAND_RED,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.ready(t)

			// Act.
			tt.act(h)

			// Assert.
			if got := h.view(t).GetContext().GetHeat().GetBand(); got != tt.want {
				t.Errorf("heat band = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestContextTokensAreTheVendorsLastReportedTotal(t *testing.T) {
	tests := []struct {
		name   string
		report bool
		want   int64
	}{
		{name: "a stated usage answers its total", report: true, want: 50_000},
		{name: "no usage stated answers zero"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			if tt.report {
				h.ready(t)
				h.r.OnSessionUpdate(testWS, contextUsage(50_000, 200_000, 25, "claude-opus-5"))
			}

			// Act.
			got := h.r.ContextTokens(testWS)

			// Assert.
			if got != tt.want {
				t.Errorf("ContextTokens = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestContextTokensAreTheColdGatesCountWhileAGateStands(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.r.SetNaming(testWS, Naming{Name: "w", ConfigDir: "/root"})
	h.r.SetAccount(testWS, testAccount("dev@example.com"))
	h.r.SetColdGate(testWS, ColdGate{Standing: true, ContextTokens: 100_000})

	// Act.
	got := h.r.ContextTokens(testWS)

	// Assert.
	if got != 100_000 {
		t.Errorf("ContextTokens = %d, want the gate's 100000", got)
	}
}

type contextTokensCall struct {
	ws     ids.WorkspaceID
	tokens int64
}

func TestBindContextTokensCatchesUpAWorkspaceTheStripAlreadyHolds(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.r.SetColdGate(testWS, ColdGate{Standing: true, ContextTokens: 500_000})
	var calls []contextTokensCall

	// Act.
	h.r.BindContextTokens(func(ws ids.WorkspaceID, tokens int64) {
		calls = append(calls, contextTokensCall{ws, tokens})
	})

	// Assert.
	want := contextTokensCall{testWS, 500_000}
	if len(calls) != 1 || calls[0] != want {
		t.Fatalf("catch-up calls = %+v, want [%+v]", calls, want)
	}
}

func TestBoundContextTokensSinkHearsEveryFactTheStripTakes(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	var calls []contextTokensCall
	h.r.BindContextTokens(func(ws ids.WorkspaceID, tokens int64) {
		calls = append(calls, contextTokensCall{ws, tokens})
	})

	// Act.
	calls = nil
	h.r.SetColdGate(testWS, ColdGate{Standing: true, ContextTokens: 400_000})

	// Assert.
	want := contextTokensCall{testWS, 400_000}
	if len(calls) != 1 || calls[0] != want {
		t.Fatalf("calls = %+v, want [%+v]", calls, want)
	}
}
