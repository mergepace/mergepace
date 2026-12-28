package config

import (
	"fmt"
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"
)

// HostKind is a kind of code host the server file may list. Kinds are data,
// not a switch: a new host is one more entry in hostKinds, and later the
// adapter registers itself here (docs/design/hosts, "Connecting a host").
type HostKind struct {
	Name string
	// OAuth is true for a kind that signs people in with an OAuth app: its
	// entry then needs app_id and secret_env.
	OAuth bool
	// DefaultURL is the address used when the entry gives none; "" means
	// the entry must give one.
	DefaultURL string
}

// hostKinds are the kinds known today.
var hostKinds = []HostKind{
	{Name: "github", DefaultURL: "https://github.com"},
	{Name: "gitlab", OAuth: true},
}

// HostKindNames lists the kinds the server file accepts, in order.
func HostKindNames() []string {
	names := make([]string, len(hostKinds))
	for i, k := range hostKinds {
		names[i] = k.Name
	}
	return names
}

func hostKind(name string) (HostKind, bool) {
	for _, k := range hostKinds {
		if k.Name == name {
			return k, true
		}
	}
	return HostKind{}, false
}

// HostEntry is one code host in the server file's hosts: list.
type HostEntry struct {
	// Kind is the kind of host (HostKindNames).
	Kind string `yaml:"kind"`
	// URL is the host's address, https only.
	URL string `yaml:"url"`
	// AppID is the OAuth app's ID, for kinds that sign in with OAuth. It
	// isn't a secret.
	AppID string `yaml:"app_id"`
	// SecretEnv is the name of the environment variable that holds the
	// OAuth app's secret. The secret itself is never written in the file.
	SecretEnv string `yaml:"secret_env"`
	// Early says this host isn't open to everyone yet, for kinds that sign
	// in with OAuth: the Sign in page shows no button for it, only a link
	// for people who signed in with it before. Not set, nothing changes.
	Early bool `yaml:"early"`
}

// Host is a listed host, ready to use.
type Host struct {
	// ID is the stable config ID: the host name in lower case, without the
	// port, e.g. "gitlab.example.com". It is the first part of every stored
	// key ("github.com:<id>", the host column of each table), so stored
	// rows and tokens already carry it. Two entries never share one.
	ID string
	HostEntry
}

// secretKeys are keys that would put a secret in the file. They get their
// own message.
var secretKeys = map[string]bool{
	"secret": true, "client_secret": true, "app_secret": true, "token": true,
	"password": true, "key": true, "private_key": true,
}

// UnmarshalYAML refuses a secret written in the file and unknown keys, in
// plain words.
func (e *HostEntry) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: each host is a list of settings, e.g. {kind: gitlab, url: https://gitlab.com, app_id: ..., secret_env: GITLAB_SECRET}", n.Line)
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		switch {
		case secretKeys[k.Value]:
			return fmt.Errorf("line %d: hosts: never write a secret in the file (%q). Put it in an environment variable and name the variable: secret_env: NAME", k.Line, k.Value)
		case k.Value != "kind" && k.Value != "url" && k.Value != "app_id" && k.Value != "secret_env" && k.Value != "early":
			return fmt.Errorf("line %d: hosts: %q isn't a host setting. Use kind, url, app_id, secret_env or early", k.Line, k.Value)
		}
	}
	type plain HostEntry
	var p plain
	if err := n.Decode(&p); err != nil {
		return err
	}
	*e = HostEntry(p)
	return nil
}

// secretEnvName is what an environment variable name may look like.
func secretEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// normalize checks e (the i-th entry) and fills in what it can find out
// itself. The address is returned without a closing slash.
func (e HostEntry) normalize(i int) (Host, error) {
	where := fmt.Sprintf("hosts: entry %d", i+1)
	k, ok := hostKind(e.Kind)
	if !ok {
		if e.Kind == "" {
			return Host{}, fmt.Errorf("%s needs a kind. Use one of: %s", where, strings.Join(HostKindNames(), ", "))
		}
		return Host{}, fmt.Errorf("%s: %q isn't a kind of host Mergepace knows. Use one of: %s", where, e.Kind, strings.Join(HostKindNames(), ", "))
	}
	raw := strings.TrimSpace(e.URL)
	if raw == "" {
		raw = k.DefaultURL
	}
	if raw == "" {
		return Host{}, fmt.Errorf("%s (%s) needs a url, e.g. url: https://example.com", where, k.Name)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme == "" {
		return Host{}, fmt.Errorf("%s (%s): url %q isn't an address. Write it like https://example.com", where, k.Name, raw)
	}
	if u.Scheme != "https" {
		return Host{}, fmt.Errorf("%s (%s): url %q must start with https://. Mergepace talks to a host only over https", where, k.Name, raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return Host{}, fmt.Errorf("%s (%s): url %q must be just the address, with no login, query or #", where, k.Name, raw)
	}
	e.URL = strings.TrimRight(u.Scheme+"://"+u.Host+u.Path, "/")
	if k.OAuth {
		if strings.TrimSpace(e.AppID) == "" {
			return Host{}, fmt.Errorf("%s (%s) needs app_id, the ID of its OAuth app", where, k.Name)
		}
		if !secretEnvName(e.SecretEnv) {
			return Host{}, fmt.Errorf("%s (%s) needs secret_env: the name of the environment variable that holds the OAuth app's secret", where, k.Name)
		}
	} else if e.AppID != "" || e.SecretEnv != "" || e.Early {
		return Host{}, fmt.Errorf("%s (%s): app_id, secret_env and early don't apply to this kind. Remove them", where, k.Name)
	}
	return Host{ID: strings.ToLower(u.Hostname()), HostEntry: e}, nil
}

// hostList normalizes entries, refusing two with the same address or the
// same host name (their stored keys would be the same).
func hostList(entries []HostEntry) ([]Host, error) {
	out := make([]Host, 0, len(entries))
	seen := map[string]int{}
	seenID := map[string]int{}
	for i, e := range entries {
		h, err := e.normalize(i)
		if err != nil {
			return nil, err
		}
		key := strings.ToLower(h.URL)
		if j, dup := seen[key]; dup {
			return nil, fmt.Errorf("hosts: entries %d and %d both use %s. List each host once", j+1, i+1, h.URL)
		}
		if j, dup := seenID[h.ID]; dup {
			return nil, fmt.Errorf("hosts: entries %d and %d both use the host name %s. List each host once", j+1, i+1, h.ID)
		}
		seen[key] = i
		seenID[h.ID] = i
		out = append(out, h)
	}
	return out, nil
}

// Hosts are the hosts the server may use. Each Host.ID is the first part of
// every stored key for that host. Not set, it is one github entry
// for github.com. A host not listed here can't be used. Validate has
// already refused a bad list, so a bad one reads as github.com only here
// (fail closed: nothing else is usable).
func (c Config) Hosts() []Host {
	if len(c.HostList) == 0 {
		h, _ := HostEntry{Kind: "github"}.normalize(0)
		return []Host{h}
	}
	hs, err := hostList(c.HostList)
	if err != nil {
		return nil
	}
	return hs
}

// HostByID finds a listed host by its ID, in any case. An empty or unlisted
// ID gives false: a host that isn't listed can't be used.
func (c Config) HostByID(id string) (Host, bool) {
	if id == "" {
		return Host{}, false
	}
	for _, h := range c.Hosts() {
		if strings.EqualFold(h.ID, id) {
			return h, true
		}
	}
	return Host{}, false
}

func (c Config) validateHosts() error {
	_, err := hostList(c.HostList)
	return err
}
