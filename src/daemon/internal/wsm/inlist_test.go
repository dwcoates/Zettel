package wsm

import (
	"reflect"
	"testing"
)

func TestInListMarksEveryValue(t *testing.T) {
	tests := []struct {
		name   string
		values []WorkspaceID
		list   string
		args   []any
	}{
		{name: "one value", values: []WorkspaceID{"a"}, list: "(?)", args: []any{WorkspaceID("a")}},
		{name: "several values, in order", values: []WorkspaceID{"b", "a", "c"}, list: "(?, ?, ?)", args: []any{WorkspaceID("b"), WorkspaceID("a"), WorkspaceID("c")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			list, args := inList(tc.values)

			// Assert
			if list != tc.list || !reflect.DeepEqual(args, tc.args) {
				t.Fatalf("inList(%v) = %q, %v; want %q, %v", tc.values, list, args, tc.list, tc.args)
			}
		})
	}
}

func TestInListRefusesNoValues(t *testing.T) {
	// Arrange
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("inList of no values did not panic")
		}
	}()

	// Act
	inList([]WorkspaceID(nil))
}
