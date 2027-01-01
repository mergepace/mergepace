package runend

import (
	"strings"
	"testing"
)

func TestEnds(t *testing.T) {
	t.Parallel()
	for _, e := range Ends {
		if !Known(e) || !strings.Contains(Unknown, `"`+e+`"`) {
			t.Errorf("%q: want it known, and named to a run that sends another", e)
		}
		if a := Said("s-7f3c", e); a.StartID != "s-7f3c" || a.Ended != e || !strings.Contains(a.Next, "Stop now") {
			t.Errorf("%q: answer %+v, want the start, the end and to stop", e, a)
		}
	}
	if Known("") || Known("DONE") {
		t.Error("an unknown end is taken")
	}
	if Said("s-7f3c", Done).Next == Said("s-7f3c", NoCode).Next {
		t.Error("both ends say the same")
	}
}
