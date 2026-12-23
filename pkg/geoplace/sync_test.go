package geoplace

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTownRow(t *testing.T) {
	got, err := townRow("2267057\tLisbon\tPT\tLisbon\t38.7251\t-9.1498\t6.42\tfalse")
	require.NoError(t, err)
	assert.Equal(t, []any{int64(2267057), "Lisbon", "PT", "Lisbon", 38.7251, -9.1498, 6.42, false}, got)

	_, err = townRow("2267057\tLisbon")
	require.Error(t, err)
	_, err = townRow("x\tLisbon\tPT\tLisbon\t38.7251\t-9.1498\t6.42\tfalse")
	require.Error(t, err)
}
