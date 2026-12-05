package sites

import "testing"

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"1.10", "1.9", true}, {"1.4.2", "1.4.1", true}, {"1.0", "1.0.0", false}, {"2.0", "2.0.1", false},
		{"1.0.1", "1.0.beta", true}, {"1.4.1", "1.4.1", false},
	} {
		if got := newer(c.a, c.b); got != c.want {
			t.Errorf("newer(%s, %s) = %v", c.a, c.b, got)
		}
	}
}
