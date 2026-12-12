package achievements

import (
	"testing"

	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
)

// This package starts goroutines; the run fails if a test leaves one behind.
func TestMain(m *testing.M) {
	testsupport.Main(m, nil)
}
