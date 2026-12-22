package job

import (
	"fmt"
	"os"
	"testing"

	"github.com/djalmajr/soho/internal/platform"
	"github.com/djalmajr/soho/internal/testutil"
	"github.com/djalmajr/soho/internal/testutil/fakecli"
)

func TestMain(m *testing.M) {
	managedHelperMain()
	fakecli.Main()
	testutil.RefuseTempInRepository()
	home, homeCleanup, err := testutil.NewTestHome()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	restore := platform.SetCurrentUserHomeForTest(func() (string, error) { return home, nil })
	fakecli.RunTests(m, func() {
		restore()
		homeCleanup()
	})
}
