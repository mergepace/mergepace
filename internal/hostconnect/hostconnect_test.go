package hostconnect

import (
	"bytes"
	"errors"
	"testing"
	"time"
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
