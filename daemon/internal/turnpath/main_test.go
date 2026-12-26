package turnpath_test

import (
	"os"
	"testing"

	"zettel/daemon/internal/tempdirs/tempdirstest"
)

// TestMain runs this package's tests under ONE exempt temporary root, so the
// state client a turnpathtest driver opens registers the directories it makes
// and refuses every other temporary folder.
func TestMain(m *testing.M) { os.Exit(tempdirstest.Main(m)) }
