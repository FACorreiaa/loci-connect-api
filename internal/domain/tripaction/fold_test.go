package tripaction

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFoldName(t *testing.T) {
	want := FoldName("Belém Tower")
	require.Equal(t, "belem tower", want)
	for _, s := range []string{"The Belém Tower", "belem  tower", "BELÉM TOWER", "  the   Belém\tTower "} {
		require.Equal(t, want, FoldName(s), s)
	}
	require.NotEqual(t, FoldName("Belém"), FoldName("Belém Tower"))
	require.Equal(t, "theatro", FoldName("Theatro"), "only a leading word the is dropped")
	require.Equal(t, "", FoldName("  "))
	require.Equal(t, "time out market lisboa", FoldName("Time Out Market, Lisboa"), "punctuation separates words")
	require.Equal(t, FoldName("St. George's Castle"), FoldName("St George's Castle"))
	for _, s := range []string{"Hell's Kitchen", "Hell’s Kitchen", "Hellʼs Kitchen"} {
		require.Equal(t, FoldName("Hells Kitchen"), FoldName(s), "an apostrophe is dropped, not a word break: %s", s)
	}
}

func TestPickNamed(t *testing.T) {
	names := []string{"Mercado da Ribeira Food Hall", "Time Out Market Lisboa", "Time Out Market"}
	require.Equal(t, 2, pickNamed("Time Out Market", names), "an exact name beats one containing it")
	require.Equal(t, 1, pickNamed("time out market", names[:2]), "then a name containing it")
	require.Equal(t, -1, pickNamed("Time Out Market", names[:1]), "never the first result")
	require.Equal(t, 0, pickNamed("Belem Tower", []string{"Belém Tower"}))
	require.Equal(t, -1, pickNamed("Belem", []string{"Belemville Café"}), "contains means whole words")
	require.Equal(t, -1, pickNamed("", names), "no name names nothing")
	require.Equal(t, -1, pickNamed("the", names))
	require.Equal(t, 0, pickNamed("Time Out Market", []string{"Time Out Market, Lisboa"}))
	require.Equal(t, -1, pickNamed("Joe", []string{"Joe's Bar"}), "no stray word from an apostrophe")
	require.Equal(t, -1, pickNamed("Avenue", []string{"L'Avenue"}))
}
