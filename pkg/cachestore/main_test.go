package cachestore

import (
	"testing"

	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
)

// Every store runs a sweep goroutine; the run fails if a test leaves one behind.
func TestMain(m *testing.M) {
	testsupport.Main(m, nil)
}
