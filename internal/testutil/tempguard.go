package testutil

import "github.com/djalmajr/soho/internal/testutil/testenv"

// RefuseTempInRepository ends the test binary before any test runs when the
// temporary folder is inside a repository (SOH-977). A package TestMain calls
// it after its helper-process dispatch and before it creates anything. The
// guard lives in the leaf testenv package so that the platform tests, which
// cannot import this package, call the same function.
func RefuseTempInRepository() {
	testenv.RefuseTempInRepository()
}
