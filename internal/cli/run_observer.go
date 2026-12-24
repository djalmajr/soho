package cli

// runObserver sees each finished call of Run. It is nil in the product: only
// a _test.go file of this package sets it, to measure which commands and exit
// codes the tests exercise (docs/usage-coverage.md).
var runObserver func(args []string, code int)

func observeRun(args []string, code *int) {
	if runObserver != nil {
		runObserver(args, *code)
	}
}
