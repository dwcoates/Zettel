package main

import (
	"bytes"
	"strings"
	"testing"

	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/run"
)

func TestAMeasurementSharesTheTestRunsSeats(t *testing.T) {
	// Arrange
	getenv := func(name string) string { return map[string]string{cores.EnvBackground: "nice-19"}[name] }
	dir := t.TempDir()
	var said bytes.Buffer

	// Act
	host, err := measurementHost(getenv, 16, dir, &run.Log{Out: &said, Err: &said})

	// Assert
	budget, budgetErr := cores.Budget(16)
	if err != nil || budgetErr != nil || host.Pool.Dir != dir || host.Pool.N != budget || host.Rank != 19 {
		t.Fatalf("pool %+v at rank %d (%v, %v); want the %d seats under %s at rank 19", host.Pool, host.Rank, err, budgetErr, budget, dir)
	}
}

func TestAMeasurementIsRefusedSeatsItMayNotTake(t *testing.T) {
	cases := []struct {
		name   string
		env    map[string]string
		numCPU int
		want   string
	}{
		{"inside another run's unit", map[string]string{cores.EnvBackground: "nice-19", cores.NestedEnv: "1"}, 16, "started inside another run's unit"},
		{"asked to run ungoverned", map[string]string{cores.EnvBackground: "nice-19", cores.UngovernedEnv: "1"}, 16, "never runs outside the seats"},
		{"with no rank", map[string]string{cores.EnvBackground: "yes"}, 16, "is not the nice-<niceness>"},
		{"on a host too small to share", map[string]string{cores.EnvBackground: "nice-19"}, 1, "not one whole core"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var said bytes.Buffer

			// Act
			_, err := measurementHost(func(name string) string { return tc.env[name] }, tc.numCPU, t.TempDir(), &run.Log{Out: &said, Err: &said})

			// Assert
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
