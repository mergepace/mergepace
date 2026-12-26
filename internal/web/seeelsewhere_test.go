package web

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/hostsource"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

var _ repoSeer = (*hostsource.Repo)(nil)

// seenRepo is a reader on another host whose repository its session can open.
type seenRepo struct {
	route.Source
	session *string // set to the one it was asked for
	ok      bool
	err     error
}

func (r seenRepo) CanSee(_ context.Context, session string) (bool, error) {
	*r.session = session
	return r.ok, r.err
}

// Who can open a repository on another code host is asked there, with their own
// sign-in; the main host is never asked, whatever it would say.
func TestWhoCanOpenARepositoryElsewhere(t *testing.T) {
	t.Parallel()
	var asked string
	site, _, app := signinAppWith(t, fakeOAuth(t), nil)
	app.Log = slog.New(slog.DiscardHandler)
	c, _ := signIn(t, site, "good")
	app.canSeeFn = func(_ context.Context, _ *http.Request, repo string) (bool, error) {
		if repo != "acme/app" {
			t.Errorf("the main host was asked about %s", repo)
		}
		return true, nil
	}
	app.Router.SourceOf = func(repo string) route.Source {
		switch repo {
		case "forge.example:acme/mine":
			return seenRepo{session: &asked, ok: true}
		case "forge.example:acme/theirs":
			return seenRepo{session: &asked}
		case "forge.example:acme/away":
			return seenRepo{session: &asked, ok: true, err: errors.New("away")}
		case "forge.example:acme/plain":
			return onlyReads{}
		}
		return nil
	}
	req := func(client *http.Client) *http.Request {
		r := httptest.NewRequest(http.MethodGet, site.URL+"/", nil)
		for _, k := range client.Jar.Cookies(r.URL) {
			r.AddCookie(k)
		}
		return r
	}
	for repo, want := range map[string]bool{
		"acme/app": true, "forge.example:acme/mine": true, "forge.example:acme/theirs": false,
		"forge.example:acme/away": false, "forge.example:acme/plain": false,
	} {
		if got := app.canSee(req(c), repo); got != want {
			t.Errorf("%s: %v, want %v", repo, got, want)
		}
		if app.removedPage(httptest.NewRecorder(), req(c), repo) {
			t.Errorf("%s: answered as one the app was removed from", repo)
		}
	}
	asked = ""
	app.canSee(req(c), "forge.example:acme/mine")
	if asked != app.Auth.SessionHash(req(c)) || asked == "" {
		t.Errorf("asked for session %q", asked)
	}
	asked = ""
	if app.canSee(req(noFollowT(t)), "forge.example:acme/mine") || asked != "" {
		t.Errorf("signed out, it was opened or asked about (%q)", asked)
	}
}

var _ roleReader = (*hostsource.Repo)(nil)

// roleRepo is a reader on another host that gives one person a role.
type roleRepo struct {
	route.Source
	user int64
	role codehost.Role
	err  error
}

func (r roleRepo) Role(_ context.Context, user int64) (codehost.Role, error) {
	if user != r.user {
		return codehost.RoleNone, nil
	}
	return r.role, r.err
}

// What a person may do in a repository on another host is their role there. The
// main host is never asked, and someone known only by a login has none.
func TestWhoMayChangeARepositoryElsewhere(t *testing.T) {
	t.Parallel()
	app, hits := appCountingHost(t)
	roles := map[string]codehost.Role{"none": codehost.RoleNone, "read": codehost.RoleViewer, "write": codehost.RoleMember, "admin": codehost.RoleAdmin, "owner": codehost.RoleOwner, "odd": "chief"}
	app.Router = &route.Router{SourceOf: func(repo string) route.Source {
		name := strings.TrimPrefix(repo, "forge.example:acme/")
		if name == "away" {
			return roleRepo{user: 7, role: codehost.RoleOwner, err: errors.New("away")}
		}
		if role, ok := roles[name]; ok {
			return roleRepo{user: 7, role: role}
		}
		return onlyReads{}
	}}
	ctx := context.Background()
	for name, want := range map[string]string{"none": "none", "read": "read", "write": "write", "admin": "admin", "owner": "admin", "odd": "none", "plain": "none"} {
		repo := "forge.example:acme/" + name
		for _, fresh := range []bool{false, true} {
			if got, id, err := app.permissionWithID(ctx, "ana", 7, repo, fresh, false); err != nil || got != want || id != 7 {
				t.Errorf("%s, fresh %v: %s of %d, %v; want %s", name, fresh, got, id, err, want)
			}
		}
		if got, err := app.permission(ctx, "ben", 8, repo, true); err != nil || got != "none" {
			t.Errorf("%s: somebody else has %s, %v", name, got, err)
		}
		if got, err := app.permissionOf(ctx, "ana", 0, repo, true, true); err != nil || got != "none" {
			t.Errorf("%s: a login alone has %s, %v", name, got, err)
		}
	}
	if got, err := app.permission(ctx, "ana", 7, "forge.example:acme/away", true); err == nil || got != "" {
		t.Errorf("no answer: %q, %v", got, err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the main host was asked %d times", n)
	}
}

var _ github.HostRepo = (*hostsource.Repo)(nil)

// changeRepo is a reader on another host with one open change, #5, whose tests
// pass. Ana is user 7 on the main host, and can write to it.
type changeRepo struct{ roleRepo }

func (changeRepo) About(context.Context) (codehost.Repo, error) {
	return codehost.Repo{DefaultBranch: "main"}, nil
}

func (changeRepo) Change(context.Context, int) (codehost.ChangeDetail, error) {
	return codehost.ChangeDetail{Change: codehost.Change{Number: 5, HeadSHA: "abc123", Head: "feat", Base: "main", State: codehost.ChangeOpen, AuthorLogin: "octo"}}, nil
}

func (changeRepo) Patches(context.Context, int) (codehost.Patches, error) {
	return codehost.Patches{Complete: true, Files: []codehost.FilePatch{{Path: "main.go", Additions: 1}}}, nil
}

func (changeRepo) Runs(context.Context, int, string) ([]codehost.Run, error) {
	return []codehost.Run{{Status: codehost.RunFinished, Result: codehost.RunPassed}}, nil
}

func (changeRepo) DefaultBranch(context.Context, string, string) (string, error) {
	return "", errors.New("the router reads nothing here")
}
func (changeRepo) BaseChanges(context.Context, int) ([]time.Time, error) { return nil, nil }
func (changeRepo) AheadOf(context.Context, string, string) (codehost.Ahead, error) {
	return codehost.Ahead{Complete: true}, nil
}
func (changeRepo) Reviews(context.Context, int) ([]codehost.Review, error) { return nil, nil }
func (changeRepo) Notes(context.Context, int) ([]codehost.Note, error)     { return nil, nil }

// RoleOf: everybody's login can write there, so one of the main host that is
// asked about there is seen.
func (changeRepo) RoleOf(context.Context, string) (codehost.Role, error) {
	return codehost.RoleMember, nil
}
func (changeRepo) Makers(context.Context, int) ([]string, error) {
	return []string{"octo"}, codehost.ErrMakersUnknown
}
func (changeRepo) Writers(context.Context) ([]string, error) { return []string{"octo"}, nil }

// Whether a change on another host may merge is decided from that host alone. A
// reviewer is asked about by their account on the main host, not by a login that
// someone else can have there.
func TestAMergeDecisionElsewhere(t *testing.T) {
	t.Parallel()
	app, hits := appCountingHost(t)
	const repo = "forge.example:acme/web"
	store, _ := lease.Open("")
	app.Router = &route.Router{Src: app.GitHub, Leases: store, Config: app.Config, Now: time.Now}
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = app.AgentClaimed
	app.Router.SourceOf = func(name string) route.Source {
		if name == repo {
			return changeRepo{roleRepo{user: 7, role: codehost.RoleMember}}
		}
		return nil
	}
	ctx := context.Background()
	approve := func(login string, id int64) {
		t.Helper()
		if _, _, err := app.Approvals.Record(ctx, approvals.Approval{Repo: repo, PR: 5, SHA: "abc123", Agent: login + "/reviewer", MakerID: id, Base: "main", At: app.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	decide := func(want bool) {
		t.Helper()
		app.forgetPR(repo, 5)
		app.forgetMerge(repo)
		if ans, err := app.decideMerge(ctx, repo, 5); err != nil || ans.Allowed != want || ans.CI != github.ChecksPassing || ans.Head != "abc123" {
			t.Errorf("allowed %v, CI %s, head %s, %v; want %v (%s)", ans.Allowed, ans.CI, ans.Head, err, want, ans.Why)
		}
	}
	decide(false)
	approve("ben", 8) // no access there, though his login has
	decide(false)
	approve("ana", 7)
	decide(true)
	if _, posted := app.postCheck(ctx, repo, 5, 0, true); posted != checkNotTried {
		t.Errorf("its check was posted (%v)", posted)
	}
	b, err := app.prBuildersOf(ctx, repo, builtFrom{})
	if err != nil || !b.unknown {
		t.Errorf("who built it is known (%v), %v", b, err)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the main host was asked %d times", n)
	}
}

var _ hostActs = (*hostsource.Repo)(nil)

// openRepo is changeRepo with the open changes an event can be about.
type openRepo struct{ changeRepo }

func (openRepo) OpenChanges(context.Context, string, string) ([]codehost.Change, error) {
	return []codehost.Change{{Number: 5, HeadSHA: "abc123"}, {Number: 6, HeadSHA: "def456"}, {Number: 7, HeadSHA: "abc123"}}, nil
}

// An event checks the change it is about, or those with the commit whose runs it
// tells of, and no other.
func TestAnEventElsewhere(t *testing.T) {
	t.Parallel()
	const repo = "forge.example:acme/web"
	for name, c := range map[string]struct {
		about codehost.Event
		want  []int
	}{
		"a change":       {codehost.Event{Change: 6}, []int{6}},
		"both":           {codehost.Event{Change: 6, SHA: "abc123"}, []int{6}},
		"a commit":       {codehost.Event{SHA: "abc123"}, []int{5, 7}},
		"another commit": {codehost.Event{SHA: "none"}, nil},
		"neither":        {codehost.Event{}, nil},
	} {
		app, hits := appCountingHost(t)
		leases, _ := lease.Open("")
		app.Router = &route.Router{Src: app.GitHub, Leases: leases, Config: app.Config, Now: time.Now, SourceOf: func(string) route.Source { return openRepo{} }}
		app.App = &ghapp.App{ID: 1} // checks are on
		HostEvent(app, repo, c.about)
		app.waitBackground()
		var got []int
		for n := 5; n <= 7; n++ {
			if app.checkWaiting(repo, n) {
				got = append(got, n)
			}
		}
		if !slices.Equal(got, c.want) || hits.Load() != 0 {
			t.Errorf("%s: checks %v, want %v; the main host was asked %d times", name, got, c.want, hits.Load())
		}
	}
}

// What the main host's client does for merge trains and approvals carried over
// is off for a repository elsewhere: it would be asked about one it hasn't.
func TestOnlyOnTheMainHost(t *testing.T) {
	t.Parallel()
	trains, _, _, _ := trainSite(t)
	carries, _, host := carrySite(t, true)
	from := carryFrom{on: true, base: "main", baseSHA: strings.Repeat("9", 40)}
	const repo = "acme/app"
	ctx := context.Background()
	if _, over := carries.carriedOver(ctx, repo, 42, carryHead, from); !trains.trainOn(ctx, repo) || !over {
		t.Fatal("neither is on for the main host's repository, so this shows nothing")
	}
	reads := host.readsMade()
	for _, app := range []*Server{trains, carries} {
		app.Router.SourceOf = func(string) route.Source { return changeRepo{} }
	}
	if trains.trainOn(ctx, repo) {
		t.Error("trains are on elsewhere")
	}
	if _, over := carries.carriedOver(ctx, repo, 42, carryHead, from); over || host.readsMade() != reads {
		t.Errorf("an approval is carried over elsewhere (%v), after %d reads", over, host.readsMade()-reads)
	}
}

// What a hold says names the main host only for its own repositories.
func TestWordsForAnotherHost(t *testing.T) {
	t.Parallel()
	const why = "GitHub refused Mergepace's merge: give the app Contents and Pull requests: Read and write. Mergepace tries again with the next check after 12:00."
	if got := hostWords("acme/web", why); got != why {
		t.Errorf("changed for the main host: %s", got)
	}
	for _, msg := range []string{why, heldUnreachedWhy, "GitHub didn't merge this commit when Mergepace tried.", "Couldn't read the pull request from GitHub just now."} {
		if got := hostWords("forge.example:acme/web", msg); strings.Contains(got, "GitHub") || strings.Contains(got, "the app") {
			t.Errorf("still says: %s", got)
		}
	}
}

// appCountingHost is an app whose main host counts what it is asked.
func appCountingHost(t *testing.T) (*Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(host.Close)
	app, err := New(&github.Client{BaseURL: host.URL, HTTP: host.Client()}, config.Default(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return app, &hits
}
