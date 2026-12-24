package unitcmd

import (
	"strings"
	"testing"
)

func TestPackage(t *testing.T) {
	tests := []struct{ command, want string }{
		{"confine", "zettel/testrun/internal/confine"},
		{"build-tests", "zettel/testrun/internal/gobuild"},
		{"stash-test", "zettel/testrun/internal/gobuild"},
		{"exec-test", "zettel/testrun/internal/gobuild"},
		{"check-test", "zettel/testrun/internal/gobuild"},
		{"vet-module", "zettel/testrun/internal/govet"},
		{"vet-check", "zettel/testrun/internal/govet"},
		{"typecheck", "zettel/testrun/internal/typecheck"},
		{"lint", "zettel/testrun/internal/typecheck"},
	}
	for _, tt := range tests {
		t.Run(tt.command, func(t *testing.T) {
			// Act
			got, err := Package(tt.command)

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("Package = %q, %v; want %q, where the command is declared", got, err, tt.want)
			}
		})
	}
	if len(tests) != len(Commands) {
		t.Errorf("%d commands are checked of the %d in the table", len(tests), len(Commands))
	}
}

func TestPackageOfAnUnknownCommandIsAnError(t *testing.T) {
	// Act
	_, err := Package("plan")

	// Assert
	if err == nil || !strings.Contains(err.Error(), `"plan"`) {
		t.Fatalf("err = %v, want the command named: it runs in no unit", err)
	}
}
