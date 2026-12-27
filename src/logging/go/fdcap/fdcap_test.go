package fdcap

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestCappedLowersBothBoundsAndNeverRaisesOne(t *testing.T) {
	for _, tt := range []struct {
		name     string
		in, want syscall.Rlimit
	}{
		{"above the cap", syscall.Rlimit{Cur: 256, Max: 65536}, syscall.Rlimit{Cur: PerProcess, Max: PerProcess}},
		{"below the cap", syscall.Rlimit{Cur: 256, Max: 1024}, syscall.Rlimit{Cur: 1024, Max: 1024}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := capped(tt.in)

			// Assert
			if got != tt.want {
				t.Fatalf("capped(%+v) = %+v, want %+v", tt.in, got, tt.want)
			}
		})
	}
}

// applyHelper marks the test binary run again as the process that applies the
// cap, so the test's own limit is never lowered.
const applyHelper = "ZETTEL_TEST_FDCAP_HELPER"

func TestApplyHandsTheCapToEveryChild(t *testing.T) {
	if os.Getenv(applyHelper) != "" {
		if err := Apply(); err != nil {
			t.Fatal(err)
		}
		out, err := exec.Command("/bin/sh", "-c", "ulimit -Sn; ulimit -Hn").Output()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout.Write(out)
		os.Exit(0)
	}
	// Arrange
	var own syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &own); err != nil {
		t.Fatal(err)
	}
	want := strconv.FormatUint(uint64(min(own.Max, PerProcess)), 10)
	cmd := exec.Command(os.Args[0], "-test.run=^TestApplyHandsTheCapToEveryChild$")
	cmd.Env = append(os.Environ(), applyHelper+"=1")

	// Act
	out, err := cmd.Output()

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(out)); len(got) != 2 || got[0] != want || got[1] != want {
		t.Fatalf("a child's soft and hard open-file limits = %q, want %s and %s", got, want, want)
	}
}
