package api

import "testing"

func TestEnvInt(t *testing.T) {
	t.Setenv("MC_TEST", "")
	if got := envInt("MC_TEST", 2); got != 2 {
		t.Fatalf("unset = %d, want default 2", got)
	}
	t.Setenv("MC_TEST", "3")
	if got := envInt("MC_TEST", 2); got != 3 {
		t.Fatalf("3 = %d", got)
	}
	for _, bad := range []string{"0", "-1", "two"} {
		t.Setenv("MC_TEST", bad)
		if got := envInt("MC_TEST", 2); got != 2 {
			t.Fatalf("%q = %d, want default", bad, got)
		}
	}
}

// A daily cap may be 0 or less, which refuses every request: only an unset
// or unreadable value falls back to the default.
func TestEnvCap(t *testing.T) {
	for _, tc := range []struct {
		val  string
		want int
	}{
		{"", 20},
		{"  ", 20},
		{"twenty", 20},
		{"1.5", 20},
		{"7", 7},
		{" 7 ", 7},
		{"0", 0},
		{"-1", -1},
	} {
		t.Setenv("MC_CAP", tc.val)
		if got := envCap("MC_CAP", 20); got != tc.want {
			t.Fatalf("%q = %d, want %d", tc.val, got, tc.want)
		}
	}
}
