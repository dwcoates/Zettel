package keepalivelines

import (
	"math"
	"slices"
	"strings"
	"testing"

	storev1 "zettel/proto/store/v1"
)

func TestOffsetsSurviveTheMessage(t *testing.T) {
	cases := []struct {
		name    string
		offsets []int64
		deltas  []uint64
	}{
		{name: "no line", offsets: []int64{}, deltas: nil},
		{name: "a line at the start of the file", offsets: []int64{0}, deltas: []uint64{0}},
		{name: "a group and a line far from it", offsets: []int64{100, 150, 9_000_000_000}, deltas: []uint64{100, 50, 8_999_999_850}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			lines, err := Encode(tc.offsets)
			if err != nil {
				t.Fatalf("Encode: %v", err)
			}
			got, err := Decode(lines, 9_000_000_001)

			// Assert.
			if err != nil {
				t.Fatalf("Decode: %v", err)
			}
			if !slices.Equal(lines.GetOffsetDeltas(), tc.deltas) {
				t.Errorf("deltas = %v, want %v", lines.GetOffsetDeltas(), tc.deltas)
			}
			if got == nil || !slices.Equal(got, tc.offsets) {
				t.Errorf("offsets = %#v, want %v", got, tc.offsets)
			}
		})
	}
}

func TestEncodeRefusesOffsetsNoFileCanHave(t *testing.T) {
	cases := []struct {
		name    string
		offsets []int64
	}{
		{name: "a negative offset", offsets: []int64{-1}},
		{name: "two lines at one offset", offsets: []int64{10, 10}},
		{name: "a line before the one ahead of it", offsets: []int64{10, 5}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			_, err := Encode(tc.offsets)

			// Assert.
			if err == nil || !strings.Contains(err.Error(), "ascending offsets") {
				t.Fatalf("Encode error = %v, want a refusal", err)
			}
		})
	}
}

func TestDecodeRefusesASetTheFileCannotHold(t *testing.T) {
	cases := []struct {
		name   string
		deltas []uint64
		end    int64
		want   string
	}{
		{name: "two lines at one offset", deltas: []uint64{10, 0}, end: 100, want: "where the line before it does"},
		{name: "a line at the end", deltas: []uint64{100}, end: 100, want: "not before offset 100"},
		{name: "a later line past the end", deltas: []uint64{10, 200}, end: 100, want: "not before offset 100"},
		{name: "a line in a file read to 0", deltas: []uint64{0}, end: 0, want: "not before offset 0"},
		{name: "a distance no offset can hold", deltas: []uint64{10, math.MaxUint64}, end: 100, want: "not before offset 100"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			_, err := Decode(&storev1.CursorKeepaliveLines{OffsetDeltas: tc.deltas}, tc.end)

			// Assert.
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Decode error = %v, want one saying %q", err, tc.want)
			}
		})
	}
}
