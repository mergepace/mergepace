package config

import (
	"slices"
	"strings"
	"testing"
)

func hostsParse(body string) (Config, error) {
	return parse(Default(), FileName, []byte(body))
}

func TestHostsDefaultIsGitHubCom(t *testing.T) {
	t.Parallel()
	hs := Default().Hosts()
	if len(hs) != 1 || hs[0].Kind != "github" || hs[0].URL != "https://github.com" || hs[0].ID != "github.com" {
		t.Fatalf("%+v", hs)
	}
}

func TestHostsListed(t *testing.T) {
	t.Parallel()
	c, err := hostsParse("hosts:\n  - kind: github\n  - kind: gitlab\n    url: https://GitLab.com/\n    app_id: abc\n    secret_env: GL_SECRET\n")
	if err != nil {
		t.Fatal(err)
	}
	hs := c.Hosts()
	if len(hs) != 2 || hs[1].ID != "gitlab.com" || hs[1].URL != "https://GitLab.com" || hs[1].SecretEnv != "GL_SECRET" {
		t.Fatalf("%+v", hs)
	}
	if hs[1].Early {
		t.Error("a host is early without saying so")
	}
	early, err := hostsParse("hosts:\n  - kind: gitlab\n    url: https://gitlab.com\n    app_id: abc\n    secret_env: GL_SECRET\n    early: true\n")
	if err != nil || !early.Hosts()[0].Early {
		t.Errorf("early: true read as %+v, %v", early.Hosts(), err)
	}
	// Listing only gitlab leaves github.com unusable.
	c, err = hostsParse("hosts:\n  - kind: gitlab\n    url: https://gl.example.com\n    app_id: a\n    secret_env: S\n")
	if err != nil || len(c.Hosts()) != 1 || c.Hosts()[0].Kind != "gitlab" {
		t.Fatalf("%+v %v", c.Hosts(), err)
	}
}

func TestHostsRefused(t *testing.T) {
	t.Parallel()
	gl := "  - kind: gitlab\n    url: https://gl.example.com\n    app_id: a\n    secret_env: S\n"
	for name, tc := range map[string]struct{ body, want string }{
		"unknown kind":          {"hosts:\n  - kind: nope\n", "isn't a kind of host"},
		"no kind":               {"hosts:\n  - url: https://x.example.com\n", "needs a kind"},
		"http url":              {"hosts:\n  - kind: github\n    url: http://git.example.com\n", "https://"},
		"no url":                {"hosts:\n  - kind: gitlab\n    app_id: a\n    secret_env: S\n", "needs a url"},
		"same url twice":        {"hosts:\n" + gl + gl, "List each host once"},
		"same url, case":        {"hosts:\n  - kind: github\n  - kind: github\n    url: https://GITHUB.com/\n", "List each host once"},
		"same name, other path": {"hosts:\n  - kind: github\n    url: https://git.example.com/a\n  - kind: github\n    url: https://git.example.com/b\n", "both use the host name git.example.com. List each host once"},
		"same name, other kind": {"hosts:\n  - kind: github\n    url: https://git.example.com\n  - kind: gitlab\n    url: https://GIT.example.com:8443\n    app_id: a\n    secret_env: S\n", "both use the host name git.example.com. List each host once"},
		"secret in file":        {"hosts:\n  - kind: gitlab\n    url: https://gl.example.com\n    app_id: a\n    client_secret: hunter2\n", "never write a secret"},
		"missing app id":        {"hosts:\n  - kind: gitlab\n    url: https://gl.example.com\n    secret_env: S\n", "needs app_id"},
		"missing secret":        {"hosts:\n  - kind: gitlab\n    url: https://gl.example.com\n    app_id: a\n", "needs secret_env"},
		"bad env name":          {"hosts:\n  - kind: gitlab\n    url: https://gl.example.com\n    app_id: a\n    secret_env: a-b c\n", "needs secret_env"},
		"unknown key":           {"hosts:\n  - kind: github\n    colour: red\n", "isn't a host setting"},
		"url with login":        {"hosts:\n  - kind: github\n    url: https://me:pw@git.example.com\n", "no login"},
		"oauth on github":       {"hosts:\n  - kind: github\n    app_id: a\n", "don't apply"},
		"early on github":       {"hosts:\n  - kind: github\n    early: true\n", "don't apply"},
		"early not yes or no":   {"hosts:\n  - kind: gitlab\n    url: https://gl.example.com\n    app_id: a\n    secret_env: S\n    early: soon\n", "soon"},
	} {
		_, err := hostsParse(tc.body)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v (want %q)", name, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: error repeats the secret: %v", name, err)
		}
	}
}

func TestHostKindNames(t *testing.T) {
	t.Parallel()
	if n := HostKindNames(); !slices.Contains(n, "github") || !slices.Contains(n, "gitlab") {
		t.Fatal(n)
	}
}

func TestHostIDIsHostName(t *testing.T) {
	t.Parallel()
	c, err := hostsParse("hosts:\n  - kind: github\n    url: https://ghe.example.com:8443\n")
	if err != nil {
		t.Fatal(err)
	}
	if id := c.Hosts()[0].ID; id != "ghe.example.com" {
		t.Fatal(id)
	}
}

func TestHostByID(t *testing.T) {
	t.Parallel()
	c, err := hostsParse("hosts:\n  - kind: github\n  - kind: gitlab\n    url: https://GitLab.example.com\n    app_id: a\n    secret_env: S\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"gitlab.example.com", "GITLAB.Example.com"} {
		if h, ok := c.HostByID(id); !ok || h.Kind != "gitlab" {
			t.Errorf("%q: %+v %v", id, h, ok)
		}
	}
	for _, id := range []string{"", "nope.example.com", "gitlab:gitlab.example.com"} {
		if _, ok := c.HostByID(id); ok {
			t.Errorf("%q found", id)
		}
	}
}
