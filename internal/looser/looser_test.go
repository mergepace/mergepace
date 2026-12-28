package looser

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
)

// Every question is one plain sentence of at most MaxWords words, its
// button names the act, and the other one says what stays.
func TestEveryQuestionIsPlain(t *testing.T) {
	t.Parallel()
	all := map[string]Question{"unnamed": Unnamed, "several": several}
	for name := range words {
		all[name] = Of(name)
	}
	for name, q := range all {
		if n := len(strings.Fields(q.Says)); n > MaxWords || !strings.HasSuffix(q.Says, ".") || strings.Count(q.Says, ".") != 1 {
			t.Errorf("%s says %q (%d words), want one sentence of at most %d", name, q.Says, n, MaxWords)
		}
		for _, l := range []string{q.Do, q.Keep} {
			if l == "" || strings.EqualFold(l, "Use it") || strings.EqualFold(l, "Cancel") || len(strings.Fields(l)) > 6 {
				t.Errorf("%s has the button %q", name, l)
			}
		}
		if q.Closed() != "Nothing was changed." {
			t.Errorf("%s closed says %q", name, q.Closed())
		}
	}
}

func TestOfOneAndSeveral(t *testing.T) {
	t.Parallel()
	if q := Of("agents", "agents"); q.Do != "Allow more" || q.Keep != "Keep it as it is" {
		t.Errorf("one setting twice: %+v", q)
	}
	if q := Of("agents", "mode"); q != several {
		t.Errorf("two settings: %+v", q)
	}
	if Of("no such setting") != Unnamed || Of() != Unnamed || Has("no such setting") || !Has("merge") {
		t.Error("a name without words doesn't get the safe sentence")
	}
	u := Of("agents").Undo()
	if u.Do != "Undo it" || u.Keep != "Leave it" || u.Says != Of("agents").Says || u.Closed() != "Nothing was undone: the change is still on." {
		t.Errorf("undo: %+v, closed %q", u, u.Closed())
	}
}

// #1578: every setting there is has words of its own, so no question falls
// back on the safe sentence.
func TestEverySettingHasWords(t *testing.T) {
	t.Parallel()
	for _, d := range levels.Defs() {
		if !Has(string(d.Setting)) {
			t.Errorf("%s has no words", d.Setting)
		}
	}
}
