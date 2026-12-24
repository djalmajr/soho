# Usage coverage

This measurement says which commands of `soho` the tests run, and with which exit codes they end. It only informs: no CI job, release step or validation layer depends on it.

```bash
node tools/coverage/coverage.mjs run --only cli      # commands and exit codes: internal/cli and cmd/soho
node tools/coverage/coverage.mjs run --only packages # Go counters of every package
node tools/coverage/coverage.mjs report --missing    # what no test used
```

It needs Node 22 or later, Go and `sh`. Each source takes the time of a whole test suite; `run --only cli -- -run TestDispatch` measures a part, and runs add up. They stay in `.coverage-runs/`, outside Git, and expire when a Go file of the program changes. A change in a test does not expire them: after you change or remove one, delete `.coverage-runs/` and measure again. `report` exits 3 while anything is not measured.

- **`used`**: commands that a test ran through `Run` or through the built program. Calling the function of a command directly does not count.
- **`outcomes`**: pairs of a command and an exit code. That a code happened does not say that the test checked it.
- **`help`** also takes `<command> --help`; **`unknown-command`** takes any other word, whose text is never kept; **`no-code`** is a call that ended by a panic, and **`another-code`** a number that `coverage.config.json` does not name.
- **`functions` and `statements`**: Go counters, without the processes that a test starts. `packages` ends with 1, because Go prints `GOCOVERDIR not set` in those processes and some tests compare their output; what it counted still stands.

`TestCoverageList` prints the commands from `knownCommands`, so a new one appears by itself. Its codes come from `documentedCodes` (`internal/cli/coverage_list_test.go`), taken from the help, the skill and these documents; the run warns about a code that the list does not have. A command without documented codes has only 0 and 2, so a warning about another code can mean that a document is missing it.

Not seen: commands that the tests of other packages run through `cli.Run`; a process killed, or ended by `os.Exit` inside a command, as on a signal during `wait --wake`; and what `notMeasured` names. The recorder (`internal/cli/coverage_recorder_test.go`) works only with `COVERAGE_DIR` set, and writes names and codes, never arguments, paths or values of the environment. A test that gives a child its own environment passes it through `withCoverage`. The scripts are a [copy](../tools/coverage/README.md).
