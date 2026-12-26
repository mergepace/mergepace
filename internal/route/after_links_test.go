package route

import (
	"slices"
	"testing"
)

func linked(ref, after string, links ...string) Task {
	t := Task{Ref: ref, SourceName: "tracker"}
	if after != "" {
		t.after = []string{after}
	}
	t.SetBlockedBy(links)
	return t
}

// SetBlockedBy adds the links beside the After refs, once each, and keeps
// them apart.
func TestSetBlockedByKeepsAfterFirst(t *testing.T) {
	t.Parallel()
	tk := linked("ENG-1", "ENG-2", "ENG-3", "eng-2", "", "bad ref", "ENG-3")
	if got := tk.AfterRefs(); !slices.Equal(got, []string{"ENG-2", "ENG-3"}) {
		t.Errorf("waits for %v, want ENG-2 then ENG-3", got)
	}
	if got := tk.BlockedByRefs(); !slices.Equal(got, []string{"ENG-3"}) {
		t.Errorf("link refs %v, want only ENG-3 (ENG-2 is the After line's)", got)
	}
	if got := linked("ENG-1", "").AfterRefs(); len(got) != 0 {
		t.Errorf("no links, waits for %v", got)
	}
}

// More refs than After lines may name hold the task, as they do there.
func TestSetBlockedByHoldsTooMany(t *testing.T) {
	t.Parallel()
	var links []string
	for i := range MaxAfter + 1 {
		links = append(links, "ENG-"+string(rune('a'+i))+"1")
	}
	tk := linked("ENG-1", "", links...)
	if !tk.afterMany || len(tk.AfterRefs()) != MaxAfter {
		t.Errorf("afterMany %v with %d refs, want held at %d", tk.afterMany, len(tk.AfterRefs()), MaxAfter)
	}
}

// A task waits for a linked task while it is open, and the text says the
// link holds it; an After line's ref says nothing of the kind.
func TestLinkedTaskWaitsAndSaysWhich(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		state string
		task  Task
		want  string
	}{
		{"open link", "open", linked("ENG-1", "", "ENG-2"), "ENG-2" + linkNote},
		{"closed link", "closed", linked("ENG-1", "", "ENG-2"), ""},
		{"link that can't be read", "down", linked("ENG-1", "", "ENG-2"), "ENG-2" + extCantRead + linkNote},
		{"link to a task that is gone", "missing", linked("ENG-1", "", "ENG-2"), "ENG-2" + missingNote + linkNote},
		{"After line and the link name one task", "open", linked("ENG-1", "ENG-2", "ENG-2"), "ENG-2"},
		{"both hold it", "open", linked("ENG-1", "ENG-2", "ENG-3"), "ENG-2, ENG-3" + linkNote},
	} {
		r := newRouter(t, baseFake())
		r.TaskSources = []TaskSource{&refTracker{name: "tracker", key: "ENG", states: map[string]string{"ENG-2": c.state, "ENG-3": "open"}}}
		if got := waitsAfterMarking(t, r, c.task)["ENG-1"]; got != c.want {
			t.Errorf("%s: waits for %q, want %q", c.name, got, c.want)
		}
	}
}

// A link to a ref no connected tracker holds holds the task and says so.
func TestLinkToUnknownTrackerHolds(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	r.TaskSources = []TaskSource{&refTracker{name: "tracker", key: "ENG", states: map[string]string{}}}
	if got := waitsAfterMarking(t, r, linked("ENG-1", "", "OPS-3"))["ENG-1"]; got != "OPS-3"+extNoSource+linkNote {
		t.Errorf("waits for %q", got)
	}
}

// Up next skips a task held by a link and names the task that holds it.
func TestNextHoldsATaskForItsLink(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	src := &refTracker{name: "tracker", key: "ENG", states: map[string]string{"ENG-2": "open"},
		tasks: []Task{func() Task {
			tk := linked("ENG-1", "", "ENG-2")
			tk.Title, tk.Paths = "Second", []string{"web/x.go"}
			return tk
		}()}}
	r.TaskSources = []TaskSource{src}
	cfg := r.Config
	cfg.Tasks.Sources = []string{"tracker"}
	r.Config = cfg
	res := next(t, r, "builder-1")
	if res.Status == Assigned {
		t.Fatalf("handed out %v while its link is open", res.Task)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Kind != SkipAfter || res.Skipped[0].With != "waits for ENG-2"+linkNote || !slices.Equal(res.Skipped[0].Blockers, []string{"ENG-2"}) {
		t.Fatalf("skipped %+v, want ENG-1 held by the link to ENG-2", res.Skipped)
	}
}
