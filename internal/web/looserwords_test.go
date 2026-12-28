package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// #1578: a question opens with what happens, its button names the act, the
// exact lines are folded under it, and a panel closed there says what became
// of the change: nothing, or for an Undo that it is still on.
func TestLooserQuestionsInPlainWords(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	send := func(id string, form url.Values) string {
		t.Helper()
		code, _, body := p.hx(http.MethodPost, "/r/acme/app/panel/"+id, form)
		if code != http.StatusOK {
			t.Fatalf("%s: %d\n%s", id, code, panelText(body))
		}
		return body
	}
	for _, c := range []struct{ id, key, value, says, do string }{
		{"level", "merge", "tests_pass", "will merge with nobody reading them.", "Let agents merge"},
		{"speed", "merge.max_per_hour", "60", "More changes may merge each hour.", "Allow more"},
		{"atonce", "agents", "20", "More agents may work at the same time.", "Allow more"},
	} {
		form := panelForm(p.open(c.id))
		form.Set(c.key, c.value)
		body := send(c.id, form)
		if !strings.Contains(body, `class="ui-looser"`) {
			t.Fatalf("%s asked nothing:\n%s", c.id, panelText(body))
		}
		inOrder(t, body, `data-closed="Nothing was changed."`, c.says, "<summary>Details</summary>", "Looser: ", ">"+c.do+"</button>", ">Keep it as it is</a>")
		lacks(t, body, ">Use it<")
	}

	// Stricter saves at once; its Undo is looser, and asks in Undo's words.
	form := panelForm(p.open("speed"))
	form.Set("merge.max_per_hour", "1")
	saved := send("speed", form)
	m := panelUndoRe.FindStringSubmatch(saved)
	if m == nil {
		t.Fatalf("no Undo:\n%s", panelText(saved))
	}
	body := send("speed", url.Values{"undo": {m[1]}})
	inOrder(t, body, `data-closed="Nothing was undone: the change is still on."`, "More changes may merge each hour.", ">Undo it</button>", ">Leave it</a>")
}
