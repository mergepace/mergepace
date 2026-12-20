package helperuse

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// memStore is Store in memory, recording every call that changes a
// suggestion's state.
type memStore struct {
	mu      sync.Mutex
	next    int64
	rows    []Suggestion
	runs    map[string]time.Time
	decides int
	failRun error
}

func (m *memStore) SaveSuggestion(_ context.Context, s Suggestion, _ time.Time) (Suggestion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	s.ID = m.next
	m.rows = append(m.rows, s)
	return s, nil
}

func (m *memStore) Suggestions(_ context.Context, repo string, use Use, state State, limit int) ([]Suggestion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Suggestion
	for i := len(m.rows) - 1; i >= 0 && len(out) < limit; i-- {
		if r := m.rows[i]; r.Repo == repo && r.Use == use && r.State == state {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memStore) DecideSuggestion(_ context.Context, repo string, id int64, state State, by string, now time.Time) (Suggestion, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.decides++
	for i, r := range m.rows {
		if r.ID == id && r.Repo == repo && r.State == StateWaiting {
			r.State, r.DecidedBy, r.DecidedAt = state, by, now
			m.rows[i] = r
			return r, nil
		}
	}
	return Suggestion{}, ErrDecided
}

func (m *memStore) LastRun(_ context.Context, repo string, use Use) (time.Time, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	at, ok := m.runs[repo+" "+string(use)]
	return at, ok, nil
}

func (m *memStore) MarkRun(_ context.Context, repo string, use Use, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failRun != nil {
		return m.failRun
	}
	if m.runs == nil {
		m.runs = map[string]time.Time{}
	}
	m.runs[repo+" "+string(use)] = at
	return nil
}

var now = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

func setting(name string, v any) Change {
	return Change{Kind: KindSetting, Setting: name, Value: v, Numbers: []Number{{Label: "runs that did nothing this week", Value: 7}}}
}

// #274: Mergepace never applies a suggestion itself, whatever
// suggestions.apply says. Every kept suggestion waits; nothing but a
// person's Apply or Skip moves it, and Mergepace, a bot or nobody can't.
func TestNeverAppliedByMergepace(t *testing.T) {
	t.Parallel()
	m := &memStore{}
	k := Keeper{Store: m}
	ctx := context.Background()
	// The kind of change suggestions.apply: auto would apply on its own
	// elsewhere (a setting): here it still waits.
	kept, err := k.Keep(ctx, "Acme/App", TokenReport, []Change{setting("suggestions.apply", "auto"), {Kind: KindRoleText, Role: "builder", Text: "Run the tests you touched first."}}, now)
	if err != nil || len(kept) != 2 {
		t.Fatalf("keep: %v %+v", err, kept)
	}
	for _, s := range kept {
		if s.State != StateWaiting || s.DecidedBy != "" || s.Repo != "acme/app" {
			t.Fatalf("kept %+v, want waiting in acme/app", s)
		}
	}
	if m.decides != 0 {
		t.Fatalf("keeping decided %d suggestions on its own", m.decides)
	}
	for _, by := range []string{"", "  ", "Mergepace", "mergepace", "Mergepace, after 24 hours", "mergepace-app[bot]", "github-actions[bot]"} {
		if _, err := k.Apply(ctx, "acme/app", kept[0].ID, by, now); !errors.Is(err, ErrNotAPerson) {
			t.Errorf("apply by %q: %v, want ErrNotAPerson", by, err)
		}
		if _, err := k.Skip(ctx, "acme/app", kept[0].ID, by, now); !errors.Is(err, ErrNotAPerson) {
			t.Errorf("skip by %q: %v, want ErrNotAPerson", by, err)
		}
	}
	if m.decides != 0 {
		t.Fatalf("a refused Apply reached the store %d times", m.decides)
	}
	waiting, err := k.Waiting(ctx, "acme/app", TokenReport)
	if err != nil || len(waiting) != 2 {
		t.Fatalf("still waiting: %v %+v", err, waiting)
	}

	// A person's Apply hands the suggestion back once, for the caller to
	// make the change; a second Apply (another copy) is refused.
	got, err := k.Apply(ctx, "ACME/app", kept[0].ID, "octo", now.Add(time.Minute))
	if err != nil || got.State != StateApplied || got.DecidedBy != "octo" || got.Change.Setting != "suggestions.apply" {
		t.Fatalf("apply by a person: %v %+v", err, got)
	}
	if _, err := k.Apply(ctx, "acme/app", kept[0].ID, "octo", now); !errors.Is(err, ErrDecided) {
		t.Fatalf("apply twice: %v, want ErrDecided", err)
	}
	if _, err := k.Skip(ctx, "acme/web", kept[1].ID, "octo", now); !errors.Is(err, ErrDecided) {
		t.Fatalf("skip in another repository: %v, want ErrDecided", err)
	}
	if got, err := k.Skip(ctx, "acme/app", kept[1].ID, "octo", now); err != nil || got.State != StateSkipped {
		t.Fatalf("skip: %v %+v", err, got)
	}
}

// #274: a weekly use is due when it never ran or last ran a week ago; the
// run is saved after its suggestions, and only for weekly uses.
func TestWeeklyRunSaved(t *testing.T) {
	t.Parallel()
	m := &memStore{}
	k := Keeper{Store: m}
	ctx := context.Background()
	if due, err := k.Due(ctx, "acme/app", TokenReport, now); err != nil || !due {
		t.Fatalf("never ran: due=%v err=%v", due, err)
	}
	if _, err := k.Keep(ctx, "acme/app", TokenReport, nil, now); err != nil {
		t.Fatalf("a run with nothing to suggest: %v", err)
	}
	for at, want := range map[time.Time]bool{now.Add(Week - time.Second): false, now.Add(Week): true} {
		if due, err := k.Due(ctx, "acme/app", TokenReport, at); err != nil || due != want {
			t.Errorf("at %v: due=%v err=%v, want %v", at, due, err, want)
		}
	}
	if due, _ := k.Due(ctx, "acme/app", PromptSuggestions, now); !due {
		t.Error("another use's run counted")
	}
	if due, _ := k.Due(ctx, "acme/app", TaskFiles, now); due {
		t.Error("task files isn't weekly: never due here")
	}
	if _, err := k.Keep(ctx, "acme/app", TaskFiles, []Change{{Kind: KindFiles, Target: "#40", Files: []string{"a.go"}}}, now); err != nil {
		t.Fatal(err)
	}
	if _, ok := m.runs["acme/app task_files"]; ok {
		t.Error("a run saved for a use that isn't weekly")
	}
	// A run whose save fails isn't marked: it is asked again.
	m.failRun = errors.New("down")
	if _, err := k.Keep(ctx, "acme/web", PromptSuggestions, nil, now); err == nil {
		t.Fatal("a failed run save answered no error")
	}
	if due, _ := k.Due(ctx, "acme/web", PromptSuggestions, now); !due {
		t.Error("a failed run counted as run")
	}
}

// #274: what each use may give, and the bounds.
func TestCheck(t *testing.T) {
	t.Parallel()
	five := []string{"1", "2", "3", "4", "5"}
	for _, tc := range []struct {
		use Use
		c   Change
	}{
		{TokenReport, setting("pace.max_agents", 3)},
		{TokenReport, Change{Kind: KindRoleText, Role: "builder", Text: ""}},
		{PromptSuggestions, Change{Kind: KindRule, Title: "Run the tests", Text: "Run them.\n\tAll of them."}},
		{TaskFiles, Change{Kind: KindFiles, Target: "#40", Files: []string{"internal/a.go"}}},
		{ApproverSummary, Change{Kind: KindSummary, Target: "#12", Lines: five}},
	} {
		if err := Check(tc.use, tc.c); err != nil {
			t.Errorf("%s %+v: %v", tc.use, tc.c, err)
		}
	}
	for want, tc := range map[string]struct {
		use Use
		c   Change
	}{
		"unknown":         {Use("reviews"), setting("x", 1)},
		"gives no":        {TaskFiles, setting("x", 1)},
		"new value":       {TokenReport, Change{Kind: KindSetting, Setting: "x"}},
		"setting is":      {TokenReport, Change{Kind: KindSetting, Value: 1}},
		"1 to 5 lines":    {ApproverSummary, Change{Kind: KindSummary, Target: "#1", Lines: append(five, "6")}},
		"files":           {TaskFiles, Change{Kind: KindFiles, Target: "#1"}},
		"can't be kept":   {ApproverSummary, Change{Kind: KindSummary, Target: "#1", Lines: []string{"a\nb"}}},
		"hidden":          {PromptSuggestions, Change{Kind: KindRule, Title: "x", Text: "a\u202eb"}},
		"longer than":     {PromptSuggestions, Change{Kind: KindRoleText, Role: "builder", Text: strings.Repeat("a", TextMax+1)}},
		"rule's text":     {PromptSuggestions, Change{Kind: KindRule, Title: "x"}},
		"at most 10":      {TokenReport, Change{Kind: KindSetting, Setting: "x", Value: 1, Numbers: make([]Number, MaxNumbers+1)}},
		"number's label":  {TokenReport, Change{Kind: KindSetting, Setting: "x", Value: 1, Numbers: []Number{{Value: 1}}}},
		"the task":        {TaskFiles, Change{Kind: KindFiles, Files: []string{"a"}}},
		"the pull reques": {ApproverSummary, Change{Kind: KindSummary, Lines: five}},
	} {
		err := Check(tc.use, tc.c)
		if want == "hidden" {
			want = "can't be kept"
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
	// Keep refuses the whole run on one bad suggestion, or too many.
	m := &memStore{}
	k := Keeper{Store: m}
	if _, err := k.Keep(context.Background(), "acme/app", TokenReport, []Change{setting("a", 1), {Kind: KindFiles}}, now); err == nil || len(m.rows) != 0 {
		t.Fatalf("a bad suggestion: %v, %d kept", err, len(m.rows))
	}
	four := []Change{setting("a", 1), setting("b", 1), setting("c", 1), setting("d", 1)}
	if _, err := k.Keep(context.Background(), "acme/app", TokenReport, four, now); err == nil || len(m.rows) != 0 {
		t.Fatalf("four suggestions: %v, %d kept", err, len(m.rows))
	}
	if _, err := k.Keep(context.Background(), "", TokenReport, nil, now); err == nil {
		t.Fatal("no repository")
	}
}

func TestUses(t *testing.T) {
	t.Parallel()
	for _, u := range Uses {
		if !Known(u) || u.Title() == "" {
			t.Errorf("%s: known=%v title=%q", u, Known(u), u.Title())
		}
	}
	if Known("reviews") || Use("reviews").Title() != "" {
		t.Error("an unknown use is known")
	}
	for by, want := range map[string]bool{"octo": true, "Mergepace fan": false, "mergepacefan": true, "a[bot]": false} {
		if Person(by) != want {
			t.Errorf("Person(%q) = %v", by, !want)
		}
	}
}
