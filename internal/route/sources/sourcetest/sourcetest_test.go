package sourcetest_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
	"github.com/mergepace/mergepace/internal/taskform"
)

// madeUp is a made-up tracker ("Trackly") whose tasks have refs like
// TRK-12, a priority from 1 (urgent) to 4 (low), a body with a "Paths:"
// line, and 50 items to a page. It is one adapter written the way the docs
// say: a Spec, the shared helpers, calls through integration.Client.
type madeUp struct {
	client *integration.Client
	base   string
	token  string
}

var trkRef = taskhelp.MustPattern(`TRK-[1-9][0-9]{0,8}`)

func madeUpSpec() integration.Spec {
	return integration.Spec{
		Name: "trackly", Title: "Trackly", Area: integration.AreaTaskSource, Docs: "docs/tasks.md",
		Options: []integration.Option{{Key: "workspace", Label: "Workspace", Kind: integration.OptionText}},
		Secrets: []integration.SecretSpec{{Key: "token", Label: "Token"}},
	}
}

func (*madeUp) Name() string { return "trackly" }

func (m *madeUp) Owns(ref string) bool { return trkRef.Owns(ref) }

type tracklyItem struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Priority int    `json:"priority"`
}

func (m *madeUp) Tasks(ctx context.Context, repo string) ([]route.Task, error) {
	first := integration.Request{URL: m.base + "/items?page=1", Header: http.Header{"Authorization": {"Bearer " + m.token}}}
	page, err := integration.Pages(ctx, m.client, first, func(r *integration.Response) ([]tracklyItem, string, error) {
		var b struct {
			Items []tracklyItem `json:"items"`
			Next  string        `json:"next"`
		}
		if err := json.Unmarshal(r.Body, &b); err != nil {
			return nil, "", err
		}
		return b.Items, b.Next, nil
	})
	if err != nil {
		return nil, err
	}
	var out []route.Task
	for i, it := range page.Items {
		if !m.Owns(it.Key) {
			continue
		}
		paths := taskform.Read(it.Body).PathNames()
		task := route.Task{Ref: it.Key, Title: it.Title, Paths: paths, CheckText: route.CutCheckText(it.Body), SourceName: "trackly",
			Priority: taskhelp.Priority(it.Priority, 1, 4, true), Order: time.Unix(int64(i), 0).UTC()}
		task.SetAfter(it.Body)
		out = append(out, task)
	}
	return out, nil
}

func (m *madeUp) Done(ctx context.Context, repo, ref string) error {
	if !m.Owns(ref) {
		return nil
	}
	_, err := m.client.JSON(ctx, integration.Request{Method: http.MethodPost, URL: m.base + "/items/" + url.PathEscape(ref) + "/done",
		Header: http.Header{"Authorization": {"Bearer " + m.token}}, Idempotent: true}, nil, nil)
	return err
}

// tracklyServer is the fake Trackly: items, 50 to a page, and a done list.
type tracklyServer struct {
	mu    sync.Mutex
	items []tracklyItem
	done  map[string]bool
}

func (s *tracklyServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasSuffix(r.URL.Path, "/done") {
		s.done[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/items/"), "/done")] = true
		return
	}
	p, _ := strconv.Atoi(r.URL.Query().Get("page"))
	lo := min(max(p-1, 0)*50, len(s.items))
	hi := min(lo+50, len(s.items))
	next := ""
	if hi < len(s.items) {
		next = fmt.Sprintf("/items?page=%d", p+1)
	}
	json.NewEncoder(w).Encode(map[string]any{"items": s.items[lo:hi], "next": next})
}

type resolver struct{ addr netip.Addr }

func (r resolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.addr}, nil
}

// newTrackly starts the fake and a madeUp that reaches it the way the kit's
// own client does (TLS to a fake certificate, the loopback address allowed
// for the test only).
func newTrackly(t *testing.T) (*madeUp, *tracklyServer) {
	t.Helper()
	fake := &tracklyServer{done: map[string]bool{}}
	srv := httptest.NewTLSServer(fake)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	ap := netip.MustParseAddrPort(u.Host)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	hc := &safehttp.Client{TLS: &tls.Config{RootCAs: pool}, Resolver: resolver{ap.Addr()},
		AllowAddr: func(a netip.Addr) bool { return a == ap.Addr() }}
	return &madeUp{client: &integration.Client{Name: "trackly", Title: "Trackly", HTTP: hc},
		base: "https://example.com:" + u.Port(), token: "tok"}, fake
}

func TestMadeUpTrackerPassesTheKit(t *testing.T) {
	t.Parallel()
	sourcetest.Run(t, madeUpSpec(), func(t *testing.T) sourcetest.Fixture {
		m, fake := newTrackly(t)
		return sourcetest.Fixture{
			Source: m, Repo: "acme/app", DoneCloses: true, ReadsAfter: true, ReadsText: true, Foreign: []string{"#12", "mp-1a2b3c", "ENG-12"},
			Seed:   fake.seed,
			Closed: fake.closed,
			Calls: func(t *testing.T, f *integrationtest.Fake) integrationtest.Call {
				m := &madeUp{client: f.Client, base: f.URL, token: f.Secret}
				f.Answer = func(w http.ResponseWriter, r *http.Request) {
					json.NewEncoder(w).Encode(map[string]any{"items": []tracklyItem{{Key: "TRK-1", Title: "One", Priority: 2}}})
				}
				return func(ctx context.Context) (string, error) {
					tasks, err := m.Tasks(ctx, "acme/app")
					var titles []string
					for _, tk := range tasks {
						titles = append(titles, tk.Title)
					}
					return strings.Join(titles, ", "), err
				}
			},
		}
	})
}

// seed makes the fake hold exactly items and returns their refs.
func (s *tracklyServer) seed(items []sourcetest.Item) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items, s.done = nil, map[string]bool{}
	var refs []string
	for i, it := range items {
		key := fmt.Sprintf("TRK-%d", i+1)
		body := it.Description()
		prio := 3
		if it.Urgent {
			prio = 1
		}
		s.items = append(s.items, tracklyItem{Key: key, Title: it.Title, Body: body, Priority: prio})
		refs = append(refs, key)
	}
	return refs
}

func (s *tracklyServer) closed(ref string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done[ref]
}

// Source mistakes the kit has to catch, one wrapper each.
type ownsAll struct{ *madeUp }

func (ownsAll) Owns(string) bool { return true }

type closesAny struct{ *madeUp }

func (c closesAny) Done(ctx context.Context, repo, ref string) error {
	_, err := c.client.JSON(ctx, integration.Request{Method: http.MethodPost, URL: c.base + "/items/" + url.PathEscape(ref) + "/done", Idempotent: true}, nil, nil)
	return err
}

type firstPage struct{ *madeUp }

func (f firstPage) Tasks(ctx context.Context, repo string) ([]route.Task, error) {
	tasks, err := f.madeUp.Tasks(ctx, repo)
	return tasks[:min(len(tasks), 50)], err
}

// editTasks reads m's tasks and lets edit change each one: the base of the
// wrappers that get one field wrong.
func editTasks(ctx context.Context, m *madeUp, repo string, edit func(*route.Task)) ([]route.Task, error) {
	tasks, err := m.Tasks(ctx, repo)
	for i := range tasks {
		edit(&tasks[i])
	}
	return tasks, err
}

type flatPriority struct{ *madeUp }

func (f flatPriority) Tasks(ctx context.Context, repo string) ([]route.Task, error) {
	return editTasks(ctx, f.madeUp, repo, func(tk *route.Task) { tk.Priority = 0 })
}

type dropsText struct{ *madeUp }

func (d dropsText) Tasks(ctx context.Context, repo string) ([]route.Task, error) {
	return editTasks(ctx, d.madeUp, repo, func(tk *route.Task) { tk.CheckText = "" })
}

type hidesNoPaths struct{ *madeUp }

func (h hidesNoPaths) Tasks(ctx context.Context, repo string) ([]route.Task, error) {
	tasks, err := h.madeUp.Tasks(ctx, repo)
	var out []route.Task
	for _, tk := range tasks {
		if len(tk.Paths) > 0 {
			out = append(out, tk)
		}
	}
	return out, err
}

// losesNewMark is a source that cuts the "(new)" mark out of the text.
type losesNewMark struct{ *madeUp }

func (l losesNewMark) Tasks(ctx context.Context, repo string) ([]route.Task, error) {
	return editTasks(ctx, l.madeUp, repo, func(tk *route.Task) {
		tk.CheckText = strings.ReplaceAll(tk.CheckText, " (new)", "")
	})
}

type wrongName struct{ *madeUp }

func (wrongName) Name() string { return "tracker" }

// The kit has to be able to fail: each of these is caught by the check that
// is named, and the made-up tracker itself passes all of them.
func TestKitCatchesBrokenSources(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		check string
		wrap  func(*madeUp) route.TaskSource
	}{
		{"owns everything", "owns", func(m *madeUp) route.TaskSource { return ownsAll{m} }},
		{"ends a ref that isn't its own", "done", func(m *madeUp) route.TaskSource { return closesAny{m} }},
		{"reads only the first page", "paging", func(m *madeUp) route.TaskSource { return firstPage{m} }},
		{"hides an item with no Paths line", "no Paths line", func(m *madeUp) route.TaskSource { return hidesNoPaths{m} }},
		{"leaves the task text out", "task text", func(m *madeUp) route.TaskSource { return dropsText{m} }},
		{"gives urgent no higher priority", "mapping", func(m *madeUp) route.TaskSource { return flatPriority{m} }},
		{"loses the (new) mark of a file", "task format", func(m *madeUp) route.TaskSource { return losesNewMark{m} }},
		{"names itself differently from its Spec", "spec", func(m *madeUp) route.TaskSource { return wrongName{m} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m, fake := newTrackly(t)
			fx := sourcetest.Fixture{Source: tc.wrap(m), Repo: "acme/app", DoneCloses: true, ReadsText: true,
				Foreign: []string{"#12"}, Seed: fake.seed, Closed: fake.closed}
			if got := sourcetest.Check(context.Background(), tc.check, madeUpSpec(), fx); len(got) == 0 {
				t.Errorf("the %q check passed a source that %s", tc.check, tc.name)
			}
			if got := sourcetest.Check(context.Background(), "no such check", madeUpSpec(), fx); len(got) != 1 {
				t.Errorf("an unknown check name gave %v, want one problem saying so", got)
			}
		})
	}
	for _, name := range sourcetest.Checks() {
		m, fake := newTrackly(t)
		fx := sourcetest.Fixture{Source: m, Repo: "acme/app", DoneCloses: true, ReadsText: true, Foreign: []string{"#12"}, Seed: fake.seed, Closed: fake.closed}
		if got := sourcetest.Check(context.Background(), name, madeUpSpec(), fx); len(got) != 0 {
			t.Errorf("the made-up tracker fails %q: %v", name, got)
		}
	}
}
