//go:build !integration && !e2e

package testsupport

// closeShared has nothing to close: without the integration or e2e tag no
// test can start the shared Postgres container.
func closeShared() {}
