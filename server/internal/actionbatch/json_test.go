package actionbatch

import "testing"

// gateJSONNumbersEqual's table: the exact decimal value decides, sign of zero aside, and an exponent past the bound is
// never equal, even to itself.
func TestGateJSONNumbersEqual(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"1", "1.0", true}, {"100", "1e2", true}, {"100", "1E+2", true}, {"0", "-0.0", true}, {"0", "0e-5", true},
		{"-1", "1", false}, {"0.5", "5e-1", true}, {"123.4500", "1.2345e2", true}, {"9007199254740992", "9007199254740993", false},
		{"1e1000", "1e1000", true}, {"1e1001", "1e1001", false}, {"1e-1001", "0", false}, {"1e99999999999999999999", "1", false},
		{"12e999", "1.2e1000", true},
	} {
		if got := gateJSONNumbersEqual(c.a, c.b); got != c.want {
			t.Errorf("%s == %s: %v, want %v", c.a, c.b, got, c.want)
		}
		if got := gateJSONNumbersEqual(c.b, c.a); got != c.want {
			t.Errorf("%s == %s: %v, want %v", c.b, c.a, got, c.want)
		}
	}
}
