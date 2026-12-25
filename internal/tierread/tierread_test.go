package tierread

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/usage"
)

func n(v int64) *int64 { return &v }

// byName is a tierOf that knows two models.
func byName(m string) string {
	return map[string]string{"small-model": Light, "big-model": Strong, "odd-model": "huge"}[m]
}

// The size comes from the model with the most tokens; a report naming no
// model says nothing; an unknown model reads as "" (standard).
func TestFromModels(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		models []usage.ModelTokens
		tier   string
		model  string
		ok     bool
	}{
		{"none", nil, "", "", false},
		{"no name", []usage.ModelTokens{{Tokens: usage.Tokens{Read: n(9)}}}, "", "", false},
		{"one", []usage.ModelTokens{{Model: "big-model", Tokens: usage.Tokens{Read: n(1)}}}, Strong, "big-model", true},
		{"most tokens wins", []usage.ModelTokens{
			{Model: "small-model", Tokens: usage.Tokens{Read: n(10), CacheRead: n(5)}},
			{Model: "big-model", Tokens: usage.Tokens{Written: n(100)}},
		}, Strong, "big-model", true},
		{"helper model counts less", []usage.ModelTokens{
			{Model: "small-model", Tokens: usage.Tokens{Read: n(1000)}},
			{Model: "big-model", Tokens: usage.Tokens{Written: n(100)}},
		}, Light, "small-model", true},
		{"unknown", []usage.ModelTokens{{Model: "new-model", Tokens: usage.Tokens{Read: n(1)}}}, "", "new-model", true},
		{"not a tier", []usage.ModelTokens{{Model: "odd-model"}}, "", "odd-model", true},
	} {
		tier, model, ok := FromModels(c.models, byName)
		if tier != c.tier || model != c.model || ok != c.ok {
			t.Errorf("%s: got %q %q %v, want %q %q %v", c.name, tier, model, ok, c.tier, c.model, c.ok)
		}
	}
}

type saver struct {
	calls []string
	err   error
}

func (s *saver) NoteTierRead(_ context.Context, repo, startID, tier, model string, _ time.Time) (bool, error) {
	s.calls = append(s.calls, repo+" "+startID+" "+tier+" "+model)
	return true, s.err
}

// A report with a start and a model saves its size; one without either
// saves nothing.
func TestNote(t *testing.T) {
	t.Parallel()
	ctx, at := context.Background(), time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	s := &saver{}
	big := []usage.ModelTokens{{Model: "big-model"}}
	for _, r := range []usage.Report{
		{Repo: "acme/app", Models: big},                                               // no start
		{Repo: "acme/app", StartID: "s-1"},                                            // no model
		{Repo: "acme/app", StartID: "s-2", Models: big},                               // saved
		{Repo: "acme/app", StartID: "s-3", Models: []usage.ModelTokens{{Model: "x"}}}, // saved as unknown
	} {
		if err := Note(ctx, s, r, at, byName); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"acme/app s-2 strong big-model", "acme/app s-3  x"}
	if len(s.calls) != len(want) || s.calls[0] != want[0] || s.calls[1] != want[1] {
		t.Fatalf("calls %q, want %q", s.calls, want)
	}
	s.err = errors.New("down")
	if err := Note(ctx, s, usage.Report{StartID: "s-4", Models: big}, at, byName); err == nil {
		t.Fatal("the save's error was lost")
	}
	if err := Note(ctx, nil, usage.Report{StartID: "s-4", Models: big}, at, byName); err != nil {
		t.Fatal(err)
	}
}

type reader struct {
	read map[string]string
	err  error
	ids  []string
}

func (r *reader) TiersRead(_ context.Context, ids []string) (map[string]string, error) {
	r.ids = ids
	return r.read, r.err
}

// A connection with no size gets the one read; a picked size is never
// changed; until a report arrives, and for an unknown model, it stays
// without one, which counts as standard. When the sizes can't be read,
// every unset one counts as standard (fail closed).
func TestReadApply(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	ls := []launcher.Launcher{
		{ID: "unset-light"}, {ID: "unset-strong", Tier: Standard}, {ID: "picked", Tier: Light},
		{ID: "unknown-model"}, {ID: "no-report"},
	}
	r := &reader{read: map[string]string{"unset-light": Light, "unset-strong": Strong, "picked": Strong, "unknown-model": ""}}
	got, err := Read(ctx, r, ls)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"unset-light": Light, "unset-strong": Strong, "picked": Light, "unknown-model": Standard, "no-report": Standard}
	for _, l := range got {
		if tier := launcher.TierOf(l); tier != want[l.ID] {
			t.Errorf("%s: tier %q, want %q", l.ID, tier, want[l.ID])
		}
	}
	if len(r.ids) != 4 {
		t.Errorf("asked for %q: only the unset ones are read", r.ids)
	}
	if ls[0].Tier != "" {
		t.Error("Read changed the list it was given")
	}

	r.err = errors.New("down")
	got, err = Read(ctx, r, ls)
	if err == nil {
		t.Fatal("no error")
	}
	for _, l := range got {
		if l.ID != "picked" && launcher.TierOf(l) != Standard {
			t.Errorf("unreadable sizes: %s counted as %q", l.ID, launcher.TierOf(l))
		}
	}
	if got, _ := Read(ctx, nil, ls); len(got) != len(ls) {
		t.Fatal("no reader")
	}
}

// The suggestion shows only after a week of reports, while not dismissed,
// with no light builder connection, and when light tasks are at least a
// quarter of the week's builder starts; its number is the per-run
// difference times the light starts.
func TestSuggest(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	week := Week{
		Starts:      map[string]int{Light: 10, Standard: 30},
		Reported:    map[string]int{Light: 8, Standard: 20},
		Tokens:      map[string]int64{Light: 8 * 200_000, Standard: 20 * 500_000},
		FirstReport: now.Add(-8 * 24 * time.Hour),
	}
	s, ok := Suggest(week, []string{Standard}, time.Time{}, now)
	if !ok || s.Tokens != 300_000*10 {
		t.Fatalf("got %+v %v, want 3M", s, ok)
	}
	if s.Line() != "Small tasks could run on a lighter model: about 3M tokens a week" {
		t.Errorf("line %q", s.Line())
	}

	young := week
	young.FirstReport = now.Add(-6 * 24 * time.Hour)
	fewLight := week
	fewLight.Starts = map[string]int{Light: 9, Standard: 30} // 9 of 39: under a quarter
	noLightRuns := week
	noLightRuns.Reported = map[string]int{Standard: 20}
	cheaper := week
	cheaper.Tokens = map[string]int64{Light: 8 * 600_000, Standard: 20 * 500_000}
	for name, c := range map[string]struct {
		w         Week
		builders  []string
		dismissed time.Time
	}{
		"before a week":         {young, []string{Standard}, time.Time{}},
		"no reports":            {Week{Starts: week.Starts}, []string{Standard}, time.Time{}},
		"dismissed":             {week, []string{Standard}, now.Add(time.Hour)},
		"a light one exists":    {week, []string{Strong, Light}, time.Time{}},
		"no builder connection": {week, nil, time.Time{}},
		"under a quarter":       {fewLight, []string{Standard}, time.Time{}},
		"no light runs":         {noLightRuns, []string{Standard}, time.Time{}},
		"light costs more":      {cheaper, []string{Standard}, time.Time{}},
	} {
		if s, ok := Suggest(c.w, c.builders, c.dismissed, now); ok {
			t.Errorf("%s: suggested %+v", name, s)
		}
	}
	// Exactly a quarter counts; a strong-only team compares with strong
	// work; a dismissal that ended shows it again.
	quarter := week
	quarter.Starts = map[string]int{Light: 10, Standard: 20, Strong: 10}
	quarter.Reported = map[string]int{Light: 8, Strong: 2}
	quarter.Tokens = map[string]int64{Light: 8 * 200_000, Strong: 2 * 1_000_000}
	if s, ok := Suggest(quarter, []string{Strong}, now.Add(-time.Minute), now); !ok || s.Tokens != 800_000*10 {
		t.Errorf("strong-only, a quarter: %+v %v", s, ok)
	}
}
