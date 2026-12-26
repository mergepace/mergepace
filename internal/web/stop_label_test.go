package web

import (
	"html"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// The task label Mergepace made, carried by no open item, is removed after
// the status issue and before the launchers, and leaves the list of what
// it can't remove.
func TestStopUsingRemovesItsLabel(t *testing.T) {
	t.Parallel()

	srv, app, _, c, _, fl, _ := stopSite(t)
	lf := &labelFake{found: true, desc: taskLabelDescription}
	withLabel(t, app, lf)
	_, body := get(t, c, srv+"/settings?repo=acme/app&open=leave")
	inOrder(t, body, "Closes the status issue", "Removes its task label", "Removes 1 connection", keptLabelLine)
	if lf.deleted() != 0 {
		t.Fatal("showing the page removed the label")
	}
	code, body := postStop(t, c, srv)
	if code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	inOrder(t, body, "status issue:", "The task label:", `Removed &#34;agent-ready&#34;`, "Connections and their secrets:", "Done.")
	if lf.deleted() != 1 {
		t.Fatalf("%d deletes, want 1", lf.deleted())
	}
	if strings.Contains(body, keptLabelLine) {
		t.Fatalf("a removed label is still listed\n%s", body)
	}
	if len(fl.saved) != 1 {
		t.Fatal("the launchers weren't removed")
	}
	// Again: the label is gone, nothing more is removed.
	if code, body := postStop(t, c, srv); code != http.StatusOK || !strings.Contains(body, `No task label &#34;agent-ready&#34;`) || lf.deleted() != 1 {
		t.Fatalf("again: %d (%d deletes)\n%s", code, lf.deleted(), body)
	}
}

// A label someone else made or changed, one an open item carries, and one
// Mergepace may not remove are kept and stay listed; the steps after it
// still run. One Mergepace can't read stops the rest (fail closed).
func TestStopUsingKeepsALabel(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		label  *labelFake
		want   string
		failed bool
	}{
		"changed":       {&labelFake{found: true, desc: "Ready for agents"}, "Mergepace didn&#39;t make it", false},
		"in use":        {&labelFake{found: true, desc: taskLabelDescription, inUse: true}, "open issues or pull requests still carry it", false},
		"no permission": {&labelFake{found: true, desc: taskLabelDescription, deleteErr: http.StatusForbidden}, "may not manage labels here", false},
		"delete fails":  {&labelFake{found: true, desc: taskLabelDescription, deleteErr: http.StatusBadGateway}, "Couldn&#39;t remove the task label", true},
		"unread":        {&labelFake{readErr: http.StatusBadGateway}, "Couldn&#39;t read the task label", true},
	} {
		t.Run(name, func(t *testing.T) {
			srv, app, _, cl, _, fl, _ := stopSite(t)
			lf := c.label
			withLabel(t, app, lf)
			code, body := postStop(t, cl, srv)
			if !strings.Contains(body, c.want) {
				t.Fatalf("%d, want %q\n%s", code, c.want, body)
			}
			if !strings.Contains(body, keptLabelLine) {
				t.Fatalf("a kept label isn't listed\n%s", body)
			}
			if c.failed {
				if code != http.StatusUnprocessableEntity || len(fl.saved) != 2 {
					t.Fatalf("%d, %d launchers: the steps after the failure ran", code, len(fl.saved))
				}
				return
			}
			if code != http.StatusOK || len(fl.saved) != 1 || !strings.Contains(body, "Done.") {
				t.Fatalf("%d, %d launchers\n%s", code, len(fl.saved), body)
			}
			wantDeletes := 0
			if lf.deleteErr != 0 {
				wantDeletes = 1
			}
			if lf.deleted() != wantDeletes {
				t.Fatalf("%d deletes, want %d", lf.deleted(), wantDeletes)
			}
		})
	}
}

// Removing the task label drops only its line from what is left: the
// others stay listed (stopUsing finds it by its key, not its place): the
// test moves the label's line to the end first.
func TestStopLeftLabelByKey(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _, _ := stopSite(t)
	app.reorderStopLeft = func(l []leaveLeft) []leaveLeft {
		i := slices.IndexFunc(l, func(x leaveLeft) bool { return x.key == leftTaskLabel })
		if i < 0 {
			t.Error("stopLeft has no label line")
			return l
		}
		label := l[i]
		return append(slices.Delete(l, i, i+1), label)
	}
	withLabel(t, app, &labelFake{found: true, desc: taskLabelDescription})
	code, body := postStop(t, c, srv)
	if code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	if strings.Contains(body, keptLabelLine) {
		t.Fatalf("the label line is still there\n%s", body)
	}
	all := app.stopLeft("acme/app")
	if all[len(all)-1].key != leftTaskLabel {
		t.Fatal("the hook didn't move the label line to the end")
	}
	for _, l := range all {
		if l.key != leftTaskLabel && !strings.Contains(body, html.EscapeString(l.What)) {
			t.Errorf("the line %q was dropped with the label\n%s", l.What, body)
		}
	}
}
