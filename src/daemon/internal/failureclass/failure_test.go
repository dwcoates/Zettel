package failureclass

import (
	"testing"
)

func TestFailureClassNamesEveryClass(t *testing.T) {
	cases := []struct {
		class FailureClass
		want  string
	}{
		{class: NoFailure, want: "none"},
		{class: VendorBlocked, want: "vendor_blocked"},
		{class: VendorFailed, want: "vendor_failed"},
		{class: ZettelFailed, want: "zettel_failed"},
		{class: NetworkFailed, want: "network_failed"},
		{class: ExpectedStop, want: "expected_stop"},
		{class: FailureClass(99), want: "unknown"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			// Act
			got := tc.class.String()

			// Assert
			if got != tc.want {
				t.Fatalf("String() = %q, want %q", got, tc.want)
			}
		})
	}
}
