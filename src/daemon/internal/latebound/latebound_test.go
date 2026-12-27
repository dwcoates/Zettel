package latebound_test

import (
	"testing"

	"zettel/daemon/internal/latebound"
)

func TestLoadAnswersWhatWasBound(t *testing.T) {
	cases := []struct {
		name   string
		bind   []string
		want   string
		wantOK bool
	}{
		{name: "unbound answers the zero value and false", want: "", wantOK: false},
		{name: "bound answers the collaborator", bind: []string{"target"}, want: "target", wantOK: true},
		{name: "bound twice answers the last binding", bind: []string{"first", "second"}, want: "second", wantOK: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var ref latebound.Ref[string]
			for _, target := range tc.bind {
				ref.Bind(target)
			}

			// Act
			got, ok := ref.Load()

			// Assert
			if got != tc.want || ok != tc.wantOK {
				t.Fatalf("Load = %q, %v, want %q, %v", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
