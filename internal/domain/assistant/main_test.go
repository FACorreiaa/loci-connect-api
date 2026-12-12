//go:build !integration

package assistant

import (
	"testing"

	"github.com/FACorreiaa/loci-connect-api/internal/testsupport"
)

// The integration build has its own TestMain, which also starts Postgres.
// This twin keeps the leak check running in the ordinary build.
func TestMain(m *testing.M) {
	testsupport.Main(m, nil)
}
