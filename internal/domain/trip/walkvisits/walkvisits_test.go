package walkvisits

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCount(t *testing.T) {
	for _, tc := range Cases {
		t.Run(tc.Name, func(t *testing.T) {
			require.Equal(t, tc.Want, Count(tc.Days))
		})
	}
}

func TestCountDoesNotModifyInput(t *testing.T) {
	days := []time.Time{oct(3), oct(1), oct(2)}
	before := append([]time.Time(nil), days...)
	Count(days)
	require.Equal(t, before, days)
}
