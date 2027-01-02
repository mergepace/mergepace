package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// uninstallHome is a home folder as the install line and two setups leave
// it (#1899), with an agent's own files beside them.
type uninstallHome struct {
	sys    uninstallSys
	out    *bytes.Buffer
	ran    [][]string
	cancel []string // the tokens cancelled
	keep   []string // the agent's own files, which must stay
	gone   []string // what uninstall must take away
}

func newUninstallHome(t *testing.T, goos string) *uninstallHome {
	t.Helper()
	home := t.TempDir()
	keys := filepath.Join(home, ".config", "mergepace")
	second := filepath.Join(keys, setupsFolder, "acme-shop-reviewer-codex")
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	key := func(dir, role, token string) {
		b, _ := json.Marshal(workerKey{Server: "https://mp.example.com", Token: token, Role: role, Repos: []string{"acme/app"}})
		write(filepath.Join(dir, "worker-"+role+".json"), string(b))
	}
	key(keys, "builder", "tok-first")
	key(second, "reviewer", "tok-second")
	write(filepath.Join(keys, "work.json"), `{"agent":"claude"}`)
	program := filepath.Join(home, ".local", "bin", "mergepace")
	write(program, "#!/bin/sh\n")
	work := filepath.Join(home, ".cache", "mergepace")
	write(filepath.Join(work, "work", "s-1", "README"), "x")
	h := &uninstallHome{out: &bytes.Buffer{}}
	unit := filepath.Join(home, ".config", "systemd", "user", serviceUnit)
	if goos == "darwin" {
		unit = filepath.Join(home, "Library", "LaunchAgents", serviceLabel+".plist")
		log := filepath.Join(home, "Library", "Logs", "mergepace-worker.log")
		write(log, "")
		h.gone = append(h.gone, log)
	}
	write(unit, "[Unit]\n")
	h.keep = []string{filepath.Join(home, ".claude", "settings.json"), filepath.Join(home, ".codex", "auth.json"), filepath.Join(home, ".local", "bin", "claude")}
	for _, p := range h.keep {
		write(p, "the agent's own")
	}
	h.gone = append(h.gone, keys, unit, program, work)
	h.sys = uninstallSys{goos: goos, home: home, keys: keys, work: work, out: h.out, uid: "501",
		setups: []setupEntry{
			{name: "acme-app-builder-claude", dir: keys, setupFacts: setupFacts{repos: []string{"acme/app"}, roles: []string{"builder"}, agent: "claude"}},
			{name: "acme-shop-reviewer-codex", sub: "acme-shop-reviewer-codex", dir: second, setupFacts: setupFacts{repos: []string{"acme/shop"}, roles: []string{"reviewer"}, agent: "codex"}},
		},
		cancel: func(k workerKey) error { h.cancel = append(h.cancel, k.Token); return nil },
		run:    func(argv ...string) (string, error) { h.ran = append(h.ran, argv); return "", nil },
	}
	return h
}

func (h *uninstallHome) check(t *testing.T, removed bool) {
	t.Helper()
	for _, p := range h.keep {
		if !exists(p) {
			t.Errorf("the agent's own file %s was removed", p)
		}
	}
	for _, p := range h.gone {
		if exists(p) == removed {
			t.Errorf("%s: there %v, want removed %v", p, exists(p), removed)
		}
	}
}

// It asks first, says which setups it takes away, cancels every key,
// stops the service and removes only what Mergepace put there.
func TestUninstall(t *testing.T) {
	t.Parallel()
	for _, goos := range []string{"linux", "darwin"} {
		h := newUninstallHome(t, goos)
		h.sys.interactive, h.sys.in = true, strings.NewReader("y\n")
		if err := uninstall(h.sys); err != nil {
			t.Fatalf("%s: %v", goos, err)
		}
		out := h.out.String()
		for _, want := range []string{
			"the setup acme-app-builder-claude (Claude Code for acme/app): its access keys are cancelled",
			"the setup acme-shop-reviewer-codex (Codex for acme/shop)",
			"the program, ~/.local/bin/mergepace",
			"The agents' own files (their sign-in and settings) stay.",
			"Remove them? [y/N] ",
			"Removed Mergepace from this computer.",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("%s: no %q in\n%s", goos, want, out)
			}
		}
		h.check(t, true)
		if !slices.Equal(h.cancel, []string{"tok-first", "tok-second"}) {
			t.Errorf("%s: cancelled %v", goos, h.cancel)
		}
		want := [][]string{{"systemctl", "--user", "disable", "--now", serviceUnit}, {"systemctl", "--user", "daemon-reload"}}
		if goos == "darwin" {
			want = [][]string{{"launchctl", "bootout", "gui/501/" + serviceLabel}}
		}
		if !slices.EqualFunc(h.ran, want, slices.Equal[[]string]) {
			t.Errorf("%s: ran %v, want %v", goos, h.ran, want)
		}
	}
}

// Nothing goes without a yes: an answer other than yes, no person to ask
// without --yes, or a key that can't be cancelled (it would still work).
func TestUninstallRemovesNothingWithoutYes(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(h *uninstallHome){
		"no":               func(h *uninstallHome) { h.sys.interactive, h.sys.in = true, strings.NewReader("\n") },
		"no terminal":      func(h *uninstallHome) {},
		"key not canceled": func(h *uninstallHome) { h.sys.yes, h.sys.cancel = true, func(workerKey) error { return errors.New("offline") } },
	} {
		h := newUninstallHome(t, "linux")
		set(h)
		err := uninstall(h.sys)
		switch name {
		case "no":
			if err != nil || !strings.Contains(h.out.String(), "Nothing was removed.") {
				t.Errorf("%s: %v\n%s", name, err, h.out)
			}
		case "no terminal":
			if err == nil || !strings.Contains(err.Error(), "add --yes") {
				t.Errorf("%s: %v", name, err)
			}
		default:
			if err == nil || !strings.Contains(err.Error(), "nothing was removed and it still works") {
				t.Errorf("%s: %v", name, err)
			}
		}
		h.check(t, false)
		if len(h.ran) != 0 {
			t.Errorf("%s: ran %v", name, h.ran)
		}
	}
	// --yes removes without asking.
	h := newUninstallHome(t, "linux")
	h.sys.yes = true
	if err := uninstall(h.sys); err != nil {
		t.Fatal(err)
	}
	h.check(t, true)
}

// On a computer with nothing of Mergepace's it says so and asks nothing.
func TestUninstallNothingThere(t *testing.T) {
	t.Parallel()
	out := &bytes.Buffer{}
	home := t.TempDir()
	u := uninstallSys{goos: "linux", home: home, keys: filepath.Join(home, ".config", "mergepace"), work: filepath.Join(home, ".cache", "mergepace"), out: out}
	if err := uninstall(u); err != nil || !strings.Contains(out.String(), "nothing to remove") {
		t.Errorf("%v\n%s", err, out)
	}
}
