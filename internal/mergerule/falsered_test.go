package mergerule

import "testing"

func TestFalseRed(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		red, green string
		others     []string
		want       bool
	}{
		{"same", "abc123def456", "abc123def456", nil, true},
		{"different", "abc123def456", "0123456789ab", nil, false},
		{"empty", "", "", nil, false},
		{"empty green", "abc123def456", "", nil, false},
		{"one other red", "abc123def456", "abc123def456", []string{"0123456789ab"}, false},
	} {
		if got := FalseRed(c.red, c.green, c.others); got != c.want {
			t.Errorf("%s: FalseRed(%q, %q, %q) = %v, want %v", c.name, c.red, c.green, c.others, got, c.want)
		}
	}
}
