package gomeasure

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/redundancy/gofault"
	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/redundancy/proc"
)

func TestMeasureGoesOnFromItsJournal(t *testing.T) {
	// Arrange: measurements of one package that break after so many runs, each
	// of a CPU hour.
	module := writeModule(t, shop)
	price := filepath.Join(module, "price", "price_test.go")
	// traces are those of the whole tests, before anything is broken: a table's
	// rows are traced again each time.
	run := func(t *testing.T, out string, after int) (x *measure.Matrix, said string, traces, runs int, err error) {
		broken := false
		xs, said, err := measureWith(t, module, out, proc.OSExec, func(ctx context.Context, c proc.Cmd) (proc.Result, error) {
			if runs++; runs > after {
				return proc.Result{}, errors.New("cut")
			}
			for _, kv := range c.Env {
				broken = broken || strings.HasPrefix(kv, gofault.EnvMutant+"=")
				if !broken && strings.HasPrefix(kv, gofault.EnvTrace+"=") {
					traces++
				}
			}
			res, err := proc.OSExec(ctx, c)
			res.CPU = time.Hour
			return res, err
		}, func(c *Config) { c.Jobs = 1 }, Suite{Package: "./price"})
		return xs["price"], said, traces, runs, err
	}
	journal := func(out string) string { return filepath.Join(measure.OutDir(out, "shop/price", "", false), "journal") }

	t.Run("of the same inputs", func(t *testing.T) {
		// Arrange: four traces, then five faulted runs.
		out := t.TempDir()
		_, _, _, _, stopped := run(t, out, 9)
		_, left := os.Stat(journal(out))

		// Act
		x, said, traces, runs, err := run(t, out, 1<<20)

		// Assert
		if stopped == nil || left != nil {
			t.Fatalf("the first ended with %v, its journal: %v", stopped, left)
		}
		if err != nil || traces != 0 || !strings.Contains(said, "going on where a measurement stopped, 5 processes in") {
			t.Fatalf("the second (%v) traced %d times:\n%s", err, traces, said)
		}
		if got := kept(x); got != "TestOf TestSkips" {
			t.Errorf("it keeps %q", got)
		}
		if hours := int(x.CPU / time.Hour); !x.Resumed || hours != runs+5 {
			t.Errorf("resumed: %t, for %d hours of CPU in %d runs and 5 recorded", x.Resumed, hours, runs)
		}
		if !strings.Contains(x.Summary(), "in several stretches, the last of") {
			t.Errorf("it says %q", x.Summary())
		}
		if _, err := os.Stat(journal(out)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("the journal of a whole measurement: %v", err)
		}
	})

	t.Run("not of a changed test", func(t *testing.T) {
		// Arrange
		out := t.TempDir()
		_, _, _, _, stopped := run(t, out, 9)
		if err := os.WriteFile(price, []byte(shop["price/price_test.go"]+"\n// changed\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		// Act
		x, said, traces, _, err := run(t, out, 1<<20)

		// Assert
		if stopped == nil || err != nil || traces != 4 || x.Resumed || strings.Contains(said, "going on where") {
			t.Fatalf("after %v, the second (%v) traced %d times:\n%s", stopped, err, traces, said)
		}
	})
}
