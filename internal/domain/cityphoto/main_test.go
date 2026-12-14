package cityphoto

import (
	"testing"

	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
)

// This package starts goroutines (httptest servers in the pipeline tests); the
// run fails if a test leaves one behind.
func TestMain(m *testing.M) {
	testsupport.Main(m, nil)
}
