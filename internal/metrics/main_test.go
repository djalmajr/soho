package metrics

import (
	"os"
	"testing"

	"github.com/djalmajr/soho/internal/testutil"
)

func TestMain(m *testing.M) {
	testutil.RefuseTempInRepository()
	os.Exit(m.Run())
}
