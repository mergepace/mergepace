package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	docjira "github.com/mergepace/mergepace/internal/agentrules/sources/jira"
	githubqueue "github.com/mergepace/mergepace/internal/codehost/githubhost/mergequeue"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/mergequeue"
	taskjira "github.com/mergepace/mergepace/internal/route/sources/jira"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/claudecode"
	"github.com/mergepace/mergepace/internal/launcher/webhook"
)

// Every registered kind that takes a client gets the one shared client, so
// the per-host limit is shared and one Health records the launchers.
func TestLauncherKindsShareOneClient(t *testing.T) {
	if launcherClient == nil || launcherClient.Health == nil {
		t.Fatal("the shared launcher client has no Health")
	}
	for _, name := range []string{claudecode.Name, webhook.Name} {
		k, ok := launcher.KindFor(name)
		if !ok {
			t.Fatalf("kind %q isn't registered", name)
		}
		var c any
		switch k := k.(type) {
		case *claudecode.Kind:
			c = k.Client
		case *webhook.Kind:
			c = k.Client
		default:
			t.Fatalf("kind %q: unexpected type %T", name, k)
		}
		if c != launcherClient {
			t.Errorf("kind %q doesn't use the shared client", name)
		}
	}
}

// Every registered doc source that reads only through a connection can be
// connected (Confluence and Jira today): it is in the registry the
// integrations page and API read, as the same kind of source, and it uses
// the shared doc source client. kinds.go has no line for each.
func TestThroughSourcesAreConnectable(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, src := range sources.Default.All() {
		if _, ok := sources.ThroughOf(src); !ok {
			continue
		}
		seen[src.Name()] = true
		c, ok := integration.Connectables().Lookup(src.Name())
		if !ok {
			t.Errorf("%s reads through a connection but can't be connected", src.Name())
			continue
		}
		if reflect.TypeOf(c) != reflect.TypeOf(src) {
			t.Errorf("%s is connected as a %T, not as the doc source (%T)", src.Name(), c, src)
		}
		if f := reflect.ValueOf(c).Elem().FieldByName("Client"); !f.IsValid() || f.Interface() != docSourceClient {
			t.Errorf("%s doesn't use the shared doc source client", src.Name())
		}
	}
	for _, name := range []string{"confluence", docjira.Name, "notion", "googledocs"} {
		if !seen[name] {
			t.Errorf("%s isn't a registered doc source that reads through a connection", name)
		}
	}
}

// A doc source that reads through a connection but has no connection test
// isn't offered (it couldn't be tested), and one that reads with no
// connection isn't either.
func TestThroughConnectablesSkipsOthers(t *testing.T) {
	t.Parallel()
	var reg integration.Registry[sources.DocSource]
	reg.Register(&sources.Web{})
	reg.Register(&sources.Confluence{})
	got := throughConnectables(&reg, docSourceClient)
	if len(got) != 1 || got[0].Name() != "confluence" {
		t.Fatalf("connectables: %v", got)
	}
}

// Jira for documents and the Jira that hands out tasks are two
// integrations with two names, so a workspace's connection for documents
// and a repository's for tasks are never taken for each other.
func TestJiraForDocumentsIsNotJiraForTasks(t *testing.T) {
	t.Parallel()
	if docjira.Name == taskjira.Name {
		t.Fatalf("both are named %q", docjira.Name)
	}
	docs, ok := integration.Connectables().Lookup(docjira.Name)
	if !ok || docs.Spec().Area != integration.AreaDocSource {
		t.Errorf("%s: %v %v", docjira.Name, docs, ok)
	}
	tasks, ok := integration.Connectables().Lookup(taskjira.Name)
	if !ok || tasks.Spec().Area == integration.AreaDocSource {
		t.Errorf("%s: %v %v", taskjira.Name, tasks, ok)
	}
	if _, ok := sources.Default.Lookup(taskjira.Name); ok {
		t.Errorf("%s is also a doc source: a workspace could connect it", taskjira.Name)
	}
}

// The documented merge.queue value is a queue this server has, so Setup
// shows its row and not the "unknown queue" problem.
func TestRegisterMergeQueues(t *testing.T) {
	registerMergeQueues(nil)
	registerMergeQueues(nil) // twice must not panic
	q, ok := mergequeue.Queues().Lookup(githubqueue.GitHubName)
	if !ok || q.Event() != "merge_group" {
		t.Fatalf("github_merge_queue isn't registered: %v %v", q, ok)
	}
}

type loopResolver struct{ a netip.Addr }

func (r loopResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.a}, nil
}

// readThroughDocSourceClient reads a body of n bytes through a copy of
// docSourceClient that may reach the test server.
func readThroughDocSourceClient(t *testing.T, n int) int {
	t.Helper()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(make([]byte, n))
	}))
	defer ts.Close()
	u, _ := url.Parse(ts.URL)
	host, _, _ := net.SplitHostPort(u.Host)
	addr := netip.MustParseAddr(host)
	pool := x509.NewCertPool()
	pool.AddCert(ts.Certificate())
	c := &integration.Client{
		Name:    docSourceClient.Name,
		MaxBody: docSourceClient.MaxBody,
		HTTP: &safehttp.Client{
			TLS:       &tls.Config{RootCAs: pool},
			Resolver:  loopResolver{addr},
			AllowAddr: func(a netip.Addr) bool { return a == addr },
		},
	}
	resp, err := c.Do(context.Background(), integration.Request{URL: ts.URL})
	if err != nil {
		t.Fatal(err)
	}
	return len(resp.Body)
}

func TestDocSourceClientReadsWordFilesUpTo8MB(t *testing.T) {
	t.Parallel()
	if docSourceClient.MaxBody != 8<<20 {
		t.Fatalf("MaxBody = %d, want 8 MB", docSourceClient.MaxBody)
	}
	if got := readThroughDocSourceClient(t, 2<<20); got != 2<<20 {
		t.Fatalf("read %d bytes of a 2 MB body", got)
	}
}

// A body over 8 MB is not read past the limit.
func TestDocSourceClientStopsAt8MB(t *testing.T) {
	t.Parallel()
	if got := readThroughDocSourceClient(t, 9<<20); got != 8<<20 {
		t.Fatalf("read %d bytes of a 9 MB body, want %d", got, 8<<20)
	}
}
