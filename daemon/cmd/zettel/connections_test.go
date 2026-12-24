package main

import "testing"

func TestRequireConnections(t *testing.T) {
	tests := []struct {
		name        string
		connections []connection
		want        string
	}{
		{name: "none asked for"},
		{name: "every one made", connections: []connection{{"the merge drain", true}, {"the cold gates", true}}},
		{name: "one never made", connections: []connection{{"the merge drain", true}, {"the cold gates", false}},
			want: "zettel: the graph was built without the cold gates"},
		{name: "two never made name the first", connections: []connection{{"the merge drain", false}, {"the cold gates", false}},
			want: "zettel: the graph was built without the merge drain"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := requireConnections(tt.connections...)

			// Assert
			if (err == nil) != (tt.want == "") || (err != nil && err.Error() != tt.want) {
				t.Fatalf("requireConnections = %v, want %q", err, tt.want)
			}
		})
	}
}
