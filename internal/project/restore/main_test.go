package restore

import (
	"os"
	"testing"

	"github.com/condatainer/condatainer/internal/testenv"
)

func TestMain(m *testing.M) {
	cleanup := testenv.Isolate()
	checkApptainer = func() error { return nil }
	code := m.Run()
	cleanup()
	os.Exit(code)
}
