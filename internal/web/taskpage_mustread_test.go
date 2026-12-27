package web

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// readStore is what a restart leaves of what agents of acme/app received:
// its references (the handbook, 7, a public page, and the guides, 8, a
// private folder, both must-read), the versions its tasks keep and the
// receipts.
type readStore struct {
	refs *refsDB
	kept *keptVersions
}

func newReadStore() readStore {
	handbook, guides := refHandbook, refGuide
	handbook.MustRead, guides.MustRead = true, true
	return readStore{&refsDB{repo: []store.StoredReference{
		pinnedRepoRef(7, handbook, "aaa1110", "Ship small."), pinnedRepoRef(8, guides, "bbb2220", "## docs/a.md\n\nFirst guide."),
	}}, newKeptVersions()}
}

// received saves a receipt of reference id at version for task #50.
func (d readStore) received(t *testing.T, id int64, version string) {
	t.Helper()
	r := store.ReferenceReceipt{Repo: "acme/app", Run: mustReadUsedBy("#50"), ReferenceID: id, Version: version, How: store.ReadByCall, At: time.Now()}
	if err := d.refs.SaveReferenceReceipt(context.Background(), r); err != nil {
		t.Fatal(err)
	}
}

// readSite is a new server on d, as after a restart, with pull request 42
// of task #50 open, or merged; pull is its page.
type readSite struct {
	app *Server
	h   *prHost
	// pull is the pull request's page as octo sees it.
	pull func() string
}

func (d readStore) site(t *testing.T, merged bool) readSite {
	t.Helper()
	srv, app, h, browser := signedInMergeSite(t)
	h.body = "Closes #50"
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Host, st.RepoID, st.AgentReferences = app.GitHub.Host(), "9", nil
		for _, r := range d.refs.repo {
			st.AgentReferences = append(st.AgentReferences, r.Reference)
		}
	}); err != nil {
		t.Fatal(err)
	}
	app.Launch.Store = mustReadCheckDB{mustReadDB{skillStartsDB{newStartsDB(), d.refs}, d.kept}}
	at := time.Now().Add(-time.Hour)
	evs := []events.Event{
		{At: at, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b1", Task: "#50"},
		{At: at.Add(time.Minute), Repo: "acme/app", Kind: events.PROpened, Task: "#50", PR: 42},
	}
	if merged {
		evs = append(evs, events.Event{At: at.Add(2 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, Task: "#50", PR: 42})
	}
	app.Why = fakeWhy{evs: evs}
	seedCards(app, liveData{Repo: "acme/app"})
	return readSite{app, h, func() string {
		t.Helper()
		code, body := whyPage(t, browser, srv.URL, "/r/acme/app/pr/42")
		if code != http.StatusOK {
			t.Fatalf("the pull request's page: %d\n%s", code, body)
		}
		return body
	}}
}

// readPart is the page's "What its agent read" as its lines; nil when it
// isn't there.
func readPart(body string) []string {
	_, part, ok := strings.Cut(body, "What its agent read")
	if !ok {
		return nil
	}
	part, _, _ = strings.Cut(part, "</ul>")
	var out []string
	for _, li := range strings.Split(part, "<li>")[1:] {
		line, _, _ := strings.Cut(li, "</li>")
		out = append(out, line)
	}
	return out
}

// After a restart no check has run on the new server: the page of an open
// and of a merged pull request still lists what its agent received, higher
// levels first and then by name, and never that it was followed.
func TestPullPageListsWhatItsAgentReadAfterARestart(t *testing.T) {
	t.Parallel()
	for name, merged := range map[string]bool{"open": false, "merged": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newReadStore()
			d.received(t, 7, "aaa1110")
			d.received(t, 8, "bbb2220")
			s := d.site(t, merged)
			s.app.keepRepoFacts("acme/app", true, 5)
			body := s.pull()
			if got := readPart(body); !slices.Equal(got, []string{"✓ Read: Guides bbb2220", "✓ Read: Handbook aaa1110"}) {
				t.Fatalf("lines %q\n%s", got, body)
			}
			if strings.Contains(body, "Merged: it is on main.") != merged {
				t.Errorf("merged is %v, and the page says otherwise", merged)
			}
			if !strings.Contains(body, "That doesn't show it was followed.") {
				t.Error("the page doesn't say what a receipt can't show")
			}
		})
	}
}

// Saved receipts show only what was received: a must-read with no receipt
// isn't named, even when its task keeps a version of it, and with no
// receipt at all there is no section.
func TestSavedReceiptsNeverSayOneIsMissing(t *testing.T) {
	t.Parallel()
	d := newReadStore()
	uses := []store.VersionUse{{ReferenceID: 7, Version: "aaa1110", Text: "Ship small."}, {ReferenceID: 8, Version: "bbb2220", Text: "x"}}
	if _, err := d.kept.KeepReferenceVersions(context.Background(), "acme/app", mustReadUsedBy("#50"), uses, time.Now()); err != nil {
		t.Fatal(err)
	}
	s := d.site(t, false)
	s.app.keepRepoFacts("acme/app", true, 5)
	if got := readPart(s.pull()); got != nil {
		t.Fatalf("a section with nothing received: %q", got)
	}
	d.received(t, 7, "aaa1110")
	body := s.pull()
	if got := readPart(body); !slices.Equal(got, []string{"✓ Read: Handbook aaa1110"}) {
		t.Fatalf("lines %q", got)
	}
	if strings.Contains(body, "Not received") || strings.Contains(body, "Guides") {
		t.Fatalf("the page says one is missing:\n%s", body)
	}
}

// The version shown is the one the agent received: the version its task
// keeps when it got that one, else the newest it got, never the
// document's version now.
func TestSavedReceiptsShowTheVersionReceived(t *testing.T) {
	t.Parallel()
	d := newReadStore()
	d.received(t, 7, "old0001")
	d.received(t, 7, "old0002")
	d.received(t, 8, "old0003")
	d.received(t, 8, "old0004")
	use := store.VersionUse{ReferenceID: 8, Version: "old0003", Text: "x"}
	if _, err := d.kept.KeepReferenceVersions(context.Background(), "acme/app", mustReadUsedBy("#50"), []store.VersionUse{use}, time.Now()); err != nil {
		t.Fatal(err)
	}
	s := d.site(t, false)
	s.app.keepRepoFacts("acme/app", true, 5)
	if got := readPart(s.pull()); !slices.Equal(got, []string{"✓ Read: Guides old0003", "✓ Read: Handbook old0002"}) {
		t.Fatalf("lines %q", got)
	}
}

// Where the last check's lines are kept, the page shows those: they can
// say that one wasn't received, which receipts never do.
func TestPullPageShowsItsLastChecksLines(t *testing.T) {
	t.Parallel()
	d := newReadStore()
	d.received(t, 7, "aaa1110")
	uses := []store.VersionUse{{ReferenceID: 7, Version: "aaa1110", Text: "Ship small."}, {ReferenceID: 8, Version: "bbb2220", Text: "x"}}
	if _, err := d.kept.KeepReferenceVersions(context.Background(), "acme/app", mustReadUsedBy("#50"), uses, time.Now()); err != nil {
		t.Fatal(err)
	}
	s := d.site(t, false)
	s.app.keepRepoFacts("acme/app", true, 5)
	if got := readPart(s.pull()); len(got) != 1 {
		t.Fatalf("before a check: %q", got)
	}
	if wait := s.app.runCheck(context.Background(), "acme/app", 42, 0); wait != 0 {
		t.Fatalf("the check wasn't posted: %v", wait)
	}
	got := readPart(s.pull())
	if len(got) != 2 || !strings.Contains(got[0], "Not received: Guides (version bbb2220)") || got[1] != "✓ Read: Handbook aaa1110" {
		t.Fatalf("after a check: %q", got)
	}
}

// A document taken off the repository's list, no longer must-read, or
// stopped by its last read is left out, and the page still opens.
func TestSavedReceiptsLeaveOutWhatIsGone(t *testing.T) {
	t.Parallel()
	for name, gone := range map[string]func(t *testing.T, d readStore, s readSite){
		"removed": func(t *testing.T, _ readStore, s readSite) {
			if _, _, err := s.app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = st.AgentReferences[:1] }); err != nil {
				t.Fatal(err)
			}
		},
		"not must-read now": func(t *testing.T, _ readStore, s readSite) {
			if _, _, err := s.app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences[1].MustRead = false }); err != nil {
				t.Fatal(err)
			}
		},
		"can't be read": func(_ *testing.T, d readStore, _ readSite) {
			d.refs.mu.Lock()
			defer d.refs.mu.Unlock()
			d.refs.repo[1].State = agentrules.StateStopped
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newReadStore()
			d.received(t, 7, "aaa1110")
			d.received(t, 8, "bbb2220")
			s := d.site(t, false)
			s.app.keepRepoFacts("acme/app", true, 5)
			if got := readPart(s.pull()); len(got) != 2 {
				t.Fatalf("before: %q", got)
			}
			gone(t, d, s)
			if got := readPart(s.pull()); !slices.Equal(got, []string{"✓ Read: Handbook aaa1110"}) {
				t.Fatalf("after: %q", got)
			}
		})
	}
}

// repoByIDHost answers the read of the repository by its ID as private and
// owned by account 5, once open is closed; every other read goes on.
type repoByIDHost struct {
	next http.RoundTripper
	open chan struct{}
	down bool // answer it with 502
	// asked gets one value for each read.
	asked chan struct{}
}

func (h *repoByIDHost) RoundTrip(r *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(r.URL.Path, "/repositories/9") {
		return h.next.RoundTrip(r)
	}
	h.asked <- struct{}{}
	select {
	case <-h.open:
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
		Body: io.NopCloser(strings.NewReader(`{"id":9,"full_name":"acme/app","private":true,"owner":{"id":5,"login":"acme"}}`))}
	if h.down {
		res.StatusCode, res.Body = http.StatusBadGateway, io.NopCloser(strings.NewReader(`{}`))
	}
	return res, nil
}

func (h *repoByIDHost) on(app *Server) {
	c := *app.GitHub.HTTP
	h.next = c.Transport
	if h.next == nil {
		h.next = http.DefaultTransport
	}
	c.Transport = h
	app.GitHub.HTTP = &c
}

// Whether the repository is private isn't kept after a restart. The page
// doesn't wait for the code host to say it: it names what is public, says
// it is still reading, and lists the rest once the read behind it is done.
func TestPullPageNeverWaitsForTheHostToListWhatWasRead(t *testing.T) {
	t.Parallel()
	d := newReadStore()
	d.received(t, 7, "aaa1110")
	d.received(t, 8, "bbb2220")
	s := d.site(t, true)
	s.app.RepoIDs = createdAt(t, time.Now().Add(-24*time.Hour))
	h := &repoByIDHost{open: make(chan struct{}), asked: make(chan struct{}, 20)}
	h.on(s.app)
	for range 2 { // the second view joins the read of the first
		body := s.pull()
		if got := readPart(body); !slices.Equal(got, []string{"✓ Read: Handbook aaa1110"}) || strings.Contains(body, "Guides") {
			t.Fatalf("while the host doesn't answer: %q", got)
		}
		if !strings.Contains(body, `hx-trigger="load delay:3s"`) {
			t.Fatal("the page doesn't ask again")
		}
	}
	close(h.open)
	s.app.waitBackground()
	body := s.pull()
	if got := readPart(body); len(got) != 2 || got[0] != "✓ Read: Guides bbb2220" {
		t.Fatalf("once it answered: %q", got)
	}
	if strings.Contains(body, `hx-trigger="load delay:3s"`) {
		t.Error("the page still asks again")
	}
}

// While the code host can't be read, the page names only what is public,
// stops asking, and starts no read on every view.
func TestPullPageStopsAskingAHostThatIsDown(t *testing.T) {
	t.Parallel()
	d := newReadStore()
	d.received(t, 7, "aaa1110")
	d.received(t, 8, "bbb2220")
	s := d.site(t, true)
	s.app.RepoIDs = createdAt(t, time.Now().Add(-24*time.Hour))
	h := &repoByIDHost{open: make(chan struct{}), asked: make(chan struct{}, 100), down: true}
	close(h.open)
	h.on(s.app)
	s.pull()
	s.app.waitBackground()
	before := len(h.asked)
	for range 3 {
		body := s.pull()
		if got := readPart(body); !slices.Equal(got, []string{"✓ Read: Handbook aaa1110"}) {
			t.Fatalf("lines %q", got)
		}
		if strings.Contains(body, `hx-trigger="load delay:3s"`) {
			t.Fatal("the page asks again and again")
		}
	}
	s.app.waitBackground()
	if before == 0 || len(h.asked) != before {
		t.Fatalf("%d reads of the host, then %d", before, len(h.asked))
	}
}
