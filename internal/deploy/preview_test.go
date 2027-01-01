package deploy

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var head = strings.Repeat("ab", 20)

// An address counts only from a finished deploy of an exact commit, over
// https, with no user name or password in it.
func TestPreviewFrom(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		r  Report
		ok bool
	}{
		"ready over https":      {Report{Commit: head, State: PreviewReady, URL: "https://pr-7.example.com/"}, true},
		"ready, upper-case sha": {Report{Commit: strings.ToUpper(head), State: PreviewReady, URL: "https://pr-7.example.com"}, true},
		"building":              {Report{Commit: head, State: PreviewBuilding}, true},
		"failed":                {Report{Commit: head, State: PreviewFailed}, true},
		"over http":             {Report{Commit: head, State: PreviewReady, URL: "http://pr-7.example.com"}, false},
		"with a user":           {Report{Commit: head, State: PreviewReady, URL: "https://me@pr-7.example.com"}, false},
		"with a password":       {Report{Commit: head, State: PreviewReady, URL: "https://me:pw@pr-7.example.com"}, false},
		"ready, no address":     {Report{Commit: head, State: PreviewReady}, false},
		"not an address":        {Report{Commit: head, State: PreviewReady, URL: "javascript:alert(1)"}, false},
		"short commit":          {Report{Commit: head[:7], State: PreviewReady, URL: "https://pr-7.example.com"}, false},
		"a branch":              {Report{Commit: "feature/x", State: PreviewReady, URL: "https://pr-7.example.com"}, false},
		"unknown state":         {Report{Commit: head, State: "done", URL: "https://pr-7.example.com"}, false},
	}
	for name, c := range cases {
		p, ok := From("acme/app", "test", c.r, t0)
		if ok != c.ok {
			t.Errorf("%s: ok %v, want %v (%+v)", name, ok, c.ok, p)
			continue
		}
		if ok && (p.Commit != head || p.Repo != "acme/app" || !p.At.Equal(t0)) {
			t.Errorf("%s: %+v", name, p)
		}
		if ok && c.r.State != PreviewReady && p.URL != "" {
			t.Errorf("%s: an address without a finished deploy: %+v", name, p)
		}
	}
}

// An older commit's preview is never used, and only a ready one gives an
// address.
func TestPreviewReady(t *testing.T) {
	t.Parallel()
	p := Preview{Commit: head, State: PreviewReady, URL: "https://pr-7.example.com"}
	if got := p.Ready(strings.ToUpper(head)); got != "https://pr-7.example.com" {
		t.Fatalf("its own commit: %q", got)
	}
	if got := p.Ready(strings.Repeat("cd", 20)); got != "" {
		t.Fatalf("a newer commit got the older one's preview: %q", got)
	}
	p.State = PreviewBuilding
	if got := p.Ready(head); got != "" {
		t.Fatalf("still building: %q", got)
	}
	p = Preview{Commit: head, State: PreviewReady, URL: "http://pr-7.example.com"}
	if got := p.Ready(head); got != "" {
		t.Fatalf("a saved http address: %q", got)
	}
}

// A preview still being made holds the run for PreviewWait from when it was
// first reported; ready, failed or none at all start it.
func TestPreviewWaits(t *testing.T) {
	t.Parallel()
	building := Preview{Commit: head, State: PreviewBuilding, At: t0}
	if !building.Waits(t0.Add(PreviewWait - time.Second)) {
		t.Fatal("a preview being made didn't hold the run")
	}
	if building.Waits(t0.Add(PreviewWait)) {
		t.Fatal("a preview that never came held the run for good")
	}
	for _, s := range []PreviewState{PreviewReady, PreviewFailed, ""} {
		if (Preview{Commit: head, State: s, At: t0}).Waits(t0) {
			t.Fatalf("%q held the run", s)
		}
	}
}

// A ready preview stays once reported; a deploy reporting progress keeps its
// first time; a failed one can be tried again.
func TestPreviewMerge(t *testing.T) {
	t.Parallel()
	ready := Preview{Commit: head, State: PreviewReady, URL: "https://a.example.com", At: t0}
	building := Preview{Commit: head, State: PreviewBuilding, At: t0}
	failed := Preview{Commit: head, State: PreviewFailed, At: t0}
	later := func(p Preview) Preview { p.At = t0.Add(time.Minute); return p }
	cases := []struct {
		name      string
		old       Preview
		found     bool
		next      Preview
		want      Preview
		wantSaved bool
	}{
		{"none yet", Preview{}, false, building, building, true},
		{"building, then ready", building, true, later(ready), later(ready), true},
		{"building again", building, true, later(building), building, false},
		{"ready, then failed", ready, true, later(failed), ready, false},
		{"ready, then another ready", ready, true, later(Preview{Commit: head, State: PreviewReady, URL: "https://b.example.com"}), ready, false},
		{"failed, then tried again", failed, true, later(building), later(building), true},
		{"building, then failed", building, true, later(failed), later(failed), true},
	}
	for _, c := range cases {
		got, saved := Merge(c.old, c.found, c.next)
		if got != c.want || saved != c.wantSaved {
			t.Errorf("%s: %+v %v, want %+v %v", c.name, got, saved, c.want, c.wantSaved)
		}
	}
}

// fakePreviews is a PreviewStore in memory.
type fakePreviews struct {
	saved map[string]Preview
	err   error
	saves int
}

func (f *fakePreviews) Preview(_ context.Context, repo, commit string) (Preview, bool, error) {
	p, ok := f.saved[strings.ToLower(repo+"@"+commit)]
	return p, ok, f.err
}

func (f *fakePreviews) SavePreview(_ context.Context, p Preview) error {
	if f.saved == nil {
		f.saved = map[string]Preview{}
	}
	f.saves++
	f.saved[strings.ToLower(p.Repo+"@"+p.Commit)] = p
	return f.err
}

// Note saves what changed, nothing that counts for nothing, and says so.
func TestPreviewNote(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := &fakePreviews{}
	if changed, err := Note(ctx, st, "acme/app", "test", Report{Commit: head, State: PreviewReady, URL: "http://x.example.com"}, t0); changed || err != nil || st.saves != 0 {
		t.Fatalf("an http address: %v %v %d", changed, err, st.saves)
	}
	if changed, err := Note(ctx, st, "acme/app", "test", Report{Commit: head, State: PreviewBuilding}, t0); !changed || err != nil {
		t.Fatalf("building: %v %v", changed, err)
	}
	if changed, _ := Note(ctx, st, "acme/app", "test", Report{Commit: head, State: PreviewBuilding}, t0.Add(time.Minute)); changed {
		t.Fatal("the same state again was saved")
	}
	if changed, _ := Note(ctx, st, "acme/app", "test", Report{Commit: head, State: PreviewReady, URL: "https://x.example.com"}, t0.Add(2*time.Minute)); !changed {
		t.Fatal("ready wasn't saved")
	}
	if p := st.saved["acme/app@"+head]; p.Ready(head) != "https://x.example.com" || p.Source != "test" {
		t.Fatalf("saved: %+v", p)
	}
	st.err = errors.New("down")
	if _, err := Note(ctx, st, "acme/app", "test", Report{Commit: strings.Repeat("cd", 20), State: PreviewFailed}, t0); err == nil {
		t.Fatal("a store that is down gave no error")
	}
}

// listPreviews is fakePreviews that reads several at once.
type listPreviews struct {
	*fakePreviews
	reads int
}

func (l *listPreviews) Previews(_ context.Context, repo string, commits []string) (map[string]Preview, error) {
	l.reads++
	out := map[string]Preview{}
	for _, c := range commits {
		if p, ok := l.saved[strings.ToLower(repo+"@"+c)]; ok {
			out[strings.ToLower(c)] = p
		}
	}
	return out, l.err
}

// OfHeads reads every head's preview in one read, by pull request; ReadyOf
// gives only a ready preview's address of the exact commit.
func TestPreviewOfHeadsAndReadyOf(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	other := strings.Repeat("cd", 20)
	st := &listPreviews{fakePreviews: &fakePreviews{}}
	st.SavePreview(ctx, Preview{Repo: "acme/app", Commit: head, State: PreviewReady, URL: "https://pr-7.example.com"}) //nolint:errcheck
	got, err := OfHeads(ctx, st, "acme/app", map[int]string{7: strings.ToUpper(head), 8: other})
	if err != nil || len(got) != 1 || got[7].State != PreviewReady || st.reads != 1 {
		t.Fatalf("heads: %+v %v, %d reads", got, err, st.reads)
	}
	if got, _ := OfHeads(ctx, st.fakePreviews, "acme/app", map[int]string{7: head}); got != nil {
		t.Fatalf("a store that reads one at a time: %+v", got)
	}
	if url, err := ReadyOf(ctx, st, "acme/app", head); url != "https://pr-7.example.com" || err != nil {
		t.Fatalf("ready: %q %v", url, err)
	}
	if url, _ := ReadyOf(ctx, st, "acme/app", other); url != "" {
		t.Fatalf("another commit: %q", url)
	}
	if url, _ := ReadyOf(ctx, nil, "acme/app", head); url != "" {
		t.Fatalf("no store: %q", url)
	}
	st.err = errors.New("down")
	if _, err := OfHeads(ctx, st, "acme/app", map[int]string{7: head}); err == nil {
		t.Fatal("a read that failed gave no error")
	}
}
