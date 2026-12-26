package turnpathtest

import (
	"os"
	"testing"

	"zettel/daemon/internal/tempdirs/tempdirstest"
)

// TestMain runs this package's tests under ONE exempt temporary root, as every
// package that uses the driver does.
func TestMain(m *testing.M) { os.Exit(tempdirstest.Main(m)) }
