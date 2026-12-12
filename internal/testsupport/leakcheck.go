package testsupport

import (
	"fmt"
	"os"
	"testing"

	"go.uber.org/goleak"
)

// Main runs a package's tests and then fails the run if a goroutine the tests
// started is still alive. Call it from TestMain and nowhere else; it exits.
//
// It exists because goleak.VerifyTestMain checks straight after m.Run, before
// its own cleanup callback, so nothing shared could be closed first. Here the
// order is: the tests, then cleanup (may be nil; stop whatever TestMain itself
// started), then the shared Postgres pool and container if this binary
// started them, then the check.
//
// The check is skipped when the tests already failed: a failed test often
// leaves goroutines behind and the first failure is the one worth reading.
//
// An ignore option needs a comment naming the goroutine and why it cannot be
// stopped. Do not pass goleak.IgnoreCurrent.
func Main(m *testing.M, cleanup func(), opts ...goleak.Option) {
	code := m.Run()
	if cleanup != nil {
		cleanup()
	}
	closeShared()
	if code == 0 {
		if err := goleak.Find(opts...); err != nil {
			fmt.Fprintf(os.Stderr, "goleak: goroutines still running after the tests:\n%v\n", err)
			code = 1
		}
	}
	os.Exit(code)
}
