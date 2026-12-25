package hostconnect

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/sign"
)

func TestHookSecret(t *testing.T) {
	t.Parallel()

	a, b := NewHookKey(), NewHookKey()
	if a == b || len(a) < 32 {
		t.Fatalf("keys %d and %d long, equal: %v", len(a), len(b), a == b)
	}
	one := HookSecret(a, "7")
	if len(one) != 64 || !bytes.Equal(one, HookSecret(a, "7")) {
		t.Error("a repository's secret must stay the same")
	}
	if bytes.Equal(one, HookSecret(a, "8")) || bytes.Equal(one, HookSecret(b, "7")) {
		t.Error("another repository, or another connection, has the same secret")
	}
	if !sign.Verify([]byte(a), hookPayload("7"), sign.Prefix+string(one)) {
		t.Error("the secret isn't the shared signature of the repository")
	}
	if HookSecret("", "7") != nil || HookSecret(a, "") != nil {
		t.Error("a secret from nothing")
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()

	good := func() Connection {
		return Connection{Host: "forge.example", GroupID: "5", GroupPath: "acme/apps", OwnerID: "4", Account: 9, Login: "ana",
			Made: time.Unix(1, 0), Repos: []Repo{{"7", "acme/apps/web"}}}
	}
	if err := good().Check(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(c *Connection){
		"no host":    func(c *Connection) { c.Host = "" },
		"no group":   func(c *Connection) { c.GroupID = "" },
		"no owner":   func(c *Connection) { c.OwnerID = "" },
		"no account": func(c *Connection) { c.Account = 0 },
		"no login":   func(c *Connection) { c.Login = "" },
	} {
		c := good()
		change(&c)
		if c.Check() == nil {
			t.Errorf("%s: saved", name)
		}
	}
	for name, repos := range map[string][]Repo{
		"none": nil, "no ID": {{"", "a/b"}}, "no path": {{"7", ""}}, "twice": {{"7", "a/b"}, {"7", "a/b"}}, "too many": make([]Repo, MaxRepos+1),
	} {
		c := good()
		c.Repos = repos
		if err := c.Check(); !errors.Is(err, ErrRepos) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestNamesFromAnotherHost(t *testing.T) {
	t.Parallel()

	for path, want := range map[string]string{"acme": "acme", "acme/apps/web": "acme"} {
		if got := (Connection{GroupPath: path}).Top(); got != want {
			t.Errorf("top of %s: %q", path, got)
		}
	}
	// No name or number the main host gives has a colon.
	if OwnerName("forge.example", "acme") != "forge.example:acme" || PersonID("forge.example", "77") != "forge.example:77" {
		t.Error("a name without its host")
	}
}

// The name a repository on another host goes by has one slash, is never one of
// the main host's, and leads back to its path.
func TestRepoName(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{
		"acme/web":          "forge.example:acme/web",
		"acme/apps/web":     "forge.example:acme/apps:web",
		"acme/a/b/web.site": "forge.example:acme/a:b:web.site",
	} {
		got := RepoName("forge.example", path)
		if got != want {
			t.Errorf("%s is named %s, want %s", path, got, want)
		}
		if host, back, ok := SplitRepo(got); !ok || host != "forge.example" || back != path {
			t.Errorf("%s leads to %s on %s, %v", got, back, host, ok)
		}
		if !ValidRepo(got) {
			t.Errorf("%s isn't taken for a name", got)
		}
	}
	for _, name := range []string{"", "acme/web", "acme", "forge.example:acme", "forge.example:acme/", "forge.example:/web", ":acme/web",
		"forge.example:acme/apps/web", "forge.example:acme/apps::web", "forge.example:acme/..:web", "forge.example:a:b/web"} {
		if host, path, ok := SplitRepo(name); ok || ValidRepo(name) {
			t.Errorf("%q is taken for %s on %s", name, path, host)
		}
	}
	for _, name := range []string{"forge example:acme/web", "forge.example:ac me/web", "forge.example:acme/we\nb", "forge.example:acme/<b>", "forge.example:acme/a:%2e%2e",
		"forge.example:acme/web?x", "forge.example:acme/web#1", "forge.example:acme/" + strings.Repeat("a", 256), "forge.example:acme" + strings.Repeat("/a", 1) + strings.Repeat(":a", 600)} {
		if ValidRepo(name) {
			t.Errorf("%.60q is taken for a name", name)
		}
	}
}
