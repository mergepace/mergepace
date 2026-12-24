package taskhelp

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestParseAfterRefs(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body string
		want []string
	}{
		"github refs":          {"After: #12, #3", []string{"#12", "#3"}},
		"tracker ref colon":    {"After: ENG-4, #12", []string{"ENG-4", "#12"}},
		"tracker ref no colon": {"After ENG-4", nil},
		"sentence":             {"After UTF-8 decoding", nil},
		"note skipped":         {"After: #1 (see #99)", []string{"#1"}},
		"depends on":           {"- Depends on: #7", []string{"#7"}},
	}
	for name, c := range cases {
		if got := ParseAfterRefs(c.body); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", name, got, c.want)
		}
	}
}

func TestParseAfterRefsCap(t *testing.T) {
	t.Parallel()
	var refs []string
	for i := 1; i <= MaxAfter+2; i++ {
		refs = append(refs, "#"+strconv.Itoa(100+i))
	}
	body := "After: " + strings.Join(refs, ", ")
	if got := ParseAfterRefs(body); len(got) != MaxAfter {
		t.Errorf("got %d refs, want %d", len(got), MaxAfter)
	}
	if !TooManyAfterRefs(body) || TooManyAfterRefs("After: #1") {
		t.Error("TooManyAfterRefs does not tell more than the cap from fewer")
	}
}
