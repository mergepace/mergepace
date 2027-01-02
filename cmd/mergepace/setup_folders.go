package main

// Several setups on one computer (#1899): the line from Add an agent is
// always used, also on a computer that already runs an agent. The first
// setup keeps the keys folder as it is today (keyDir: worker-<role>.json,
// work.json); each other one gets its own folder inside it,
// setups/<name>, with its own keys, settings and the hash of the code
// that made it (setup-code), so only that same line starts it again
// without asking the server. setupKeyDir is where the picked one's files
// are: readKey, saveKey, readWorkSettings and setWorkSettings all go
// through it.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
)

const (
	// setupsFolder holds every setup but the first, one folder each.
	setupsFolder = "setups"
	// setupCodeFile is the hash of the code a setup was made with.
	setupCodeFile = "setup-code"
	// maxSetupName is the longest name a setup gets.
	maxSetupName = 48
)

// pickedSetup is the setup this process works with, picked once when the
// command starts (pickSetup): sub is its folder under setupsFolder, ""
// for the first; chosen says a setup was picked, so the worker setup
// starts doesn't ask again.
var pickedSetup struct {
	sub    string
	chosen bool
}

// setupKeyDir is the folder of the picked setup's keys and settings.
func setupKeyDir() (string, error) {
	root, err := keyDir()
	if err != nil || pickedSetup.sub == "" {
		return root, err
	}
	return filepath.Join(root, setupsFolder, pickedSetup.sub), nil
}

// keepSetupPick is what puts the pick back when a command ends: a real
// process ends with it, and in tests no command's pick reaches the next.
func keepSetupPick() func() {
	old := pickedSetup
	return func() { pickedSetup = old }
}

// usePickedSetup picks s for the rest of this process.
func usePickedSetup(s setupEntry) {
	pickedSetup.sub, pickedSetup.chosen = s.sub, true
}

// setupEntry is one setup on this computer.
type setupEntry struct {
	name string // what --setup takes
	sub  string // its folder under setupsFolder; "" for the first
	dir  string
	setupFacts
}

// setupFacts is what a setup serves: read from its key files and
// settings, or from a server's answer.
type setupFacts struct {
	server string
	roles  []string
	repos  []string
	agent  string
}

// okSetupName is a setup's name: lowercase letters and digits in words
// joined by single hyphens.
var okSetupName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

// setupNameFor is the name of a setup for f: its repositories, roles and
// agent, in letters, digits and hyphens. The parts come from the
// server's answer, so everything else is dropped before the name is part
// of a path.
func setupNameFor(f setupFacts) string {
	parts := append(append(slices.Clone(f.repos), f.roles...), f.agent)
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(strings.Join(parts, "-")) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			b.WriteRune(r)
			dash = false
			continue
		}
		dash = true
	}
	name := b.String()
	if len(name) > maxSetupName {
		name = strings.TrimRight(name[:maxSetupName], "-")
	}
	if name == "" {
		return "setup"
	}
	return name
}

// factsIn is what the setup in dir serves; ok is false when dir holds no
// key file (no setup there).
func factsIn(dir string) (f setupFacts, ok bool) {
	for _, r := range workerRoles {
		k, _, err := readKeyAt(filepath.Join(dir, "worker-"+r+".json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		ok = true
		if err != nil {
			continue // a broken file still counts: the worker says what's wrong
		}
		f.roles = append(f.roles, r)
		f.server = cmpOrStr(f.server, k.Server)
		for _, repo := range k.Repos {
			if !containsFold(f.repos, repo) {
				f.repos = append(f.repos, repo)
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "work.json")); err == nil {
		var s struct {
			Agent string `json:"agent"`
		}
		if json.Unmarshal(b, &s) == nil {
			f.agent = strings.TrimSpace(s.Agent)
		}
	}
	return f, ok
}

// listSetups is the setups on this computer: the first one (in the keys
// folder itself) first, then the others by name.
func listSetups() []setupEntry {
	root, err := keyDir()
	if err != nil {
		return nil
	}
	var out []setupEntry
	if f, ok := factsIn(root); ok {
		out = append(out, setupEntry{name: setupNameFor(f), dir: root, setupFacts: f})
	}
	entries, _ := os.ReadDir(filepath.Join(root, setupsFolder))
	for _, e := range entries {
		if !e.IsDir() || !okSetupName.MatchString(e.Name()) {
			continue
		}
		dir := filepath.Join(root, setupsFolder, e.Name())
		if f, ok := factsIn(dir); ok {
			out = append(out, setupEntry{name: e.Name(), sub: e.Name(), dir: dir, setupFacts: f})
		}
	}
	return out
}

// describeSetup is a setup as people read it: "Claude Code for acme/app".
func describeSetup(f setupFacts) string {
	who := "The worker"
	if f.agent != "" {
		who = f.agent
		if a, ok := agentpkg.For(f.agent); ok {
			who = agentTitle(a)
		}
	}
	return who + " for " + cleanRepos(f.repos)
}

// cleanRepos is repos as shown: from the server, so cleaned.
func cleanRepos(repos []string) string {
	clean := make([]string, len(repos))
	for i, r := range repos {
		clean[i] = serverText(r)
	}
	return strings.Join(clean, ", ")
}

// setupList is the setups as people read them, with the name to start
// each: "acme-app-builder-claude (Claude Code for acme/app)".
func setupList(list []setupEntry) string {
	var s []string
	for _, e := range list {
		s = append(s, fmt.Sprintf("%s (%s)", e.name, describeSetup(e.setupFacts)))
	}
	return andList(s)
}

// chooseSetup picks the setup a command works with: the one named
// (--setup), the one setup already picked in this process, the only
// one, or without a person to ask (ask false) the first one. With several
// and a person to ask it says which there are and how to start one.
// what is the command, for that answer ("work", "logout").
func chooseSetup(name, what string, ask bool) error {
	if name == "" && pickedSetup.chosen {
		return nil
	}
	list := listSetups()
	if name != "" {
		for _, e := range list {
			if strings.EqualFold(e.name, name) {
				usePickedSetup(e)
				return nil
			}
		}
		if len(list) == 0 {
			return fmt.Errorf("there's no setup named %q on this computer, and none other: run the line from Mergepace's Agents screen", shownRaw(name))
		}
		return fmt.Errorf("there's no setup named %q on this computer. Here there are %s: pick one with mergepace %s --setup <name>", shownRaw(name), setupList(list), what)
	}
	if len(list) == 0 {
		return nil
	}
	if len(list) > 1 && ask {
		return fmt.Errorf("this computer has %d setups: %s. Pick one with mergepace %s --setup <name>", len(list), setupList(list), what)
	}
	usePickedSetup(list[0])
	return nil
}

// codeHash is what a setup keeps of the code that made it: never the
// code itself.
func codeHash(u *url.URL, code string) string {
	h := sha256.Sum256([]byte(strings.ToLower(u.String()) + "\n" + strings.TrimSpace(code)))
	return hex.EncodeToString(h[:])
}

// setupWithHash is the setup this computer made with the same code, when
// its keys for u still work.
func setupWithHash(u *url.URL, hash string, now time.Time) (setupEntry, bool) {
	for _, e := range listSetups() {
		b, err := os.ReadFile(filepath.Join(e.dir, setupCodeFile))
		if err != nil || strings.TrimSpace(string(b)) != hash {
			continue
		}
		if len(setUpIn(e.dir, u, now)) > 0 {
			return e, true
		}
	}
	return setupEntry{}, false
}

// sameSetup says whether a and b serve the same server, repositories and
// roles with the same agent: a new answer with no agent named takes any.
func sameSetup(have, answer setupFacts) bool {
	hu, ok1 := parseServer(have.server)
	au, ok2 := parseServer(answer.server)
	if !ok1 || !ok2 || !strings.EqualFold(hu.String(), au.String()) {
		return false
	}
	if answer.agent != "" && !strings.EqualFold(answer.agent, have.agent) {
		return false
	}
	return sameFold(have.roles, answer.roles) && sameFold(have.repos, answer.repos)
}

// sameFold says whether a and b hold the same words, case and order
// aside.
func sameFold(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !containsFold(b, x) {
			return false
		}
	}
	return true
}

// answerFacts is what a setup answer serves, on server u.
func answerFacts(u *url.URL, a setupAnswer) setupFacts {
	f := setupFacts{server: u.String(), agent: strings.TrimSpace(a.Agent)}
	for _, k := range a.Keys {
		if !slices.Contains(f.roles, k.Role) {
			f.roles = append(f.roles, k.Role)
		}
		for _, r := range k.Repos {
			if !containsFold(f.repos, r) {
				f.repos = append(f.repos, r)
			}
		}
	}
	return f
}

// placeForAnswer is where a new setup's files go: the keys folder itself
// on a computer with no setup, the folder of a setup for exactly the same
// repositories, roles and agent (which it takes the place of), or a new
// folder named for it. others is every other setup, which stays as it is.
func placeForAnswer(f setupFacts) (place setupEntry, replaces bool, others []setupEntry) {
	list := listSetups()
	if len(list) == 0 {
		return setupEntry{name: setupNameFor(f), setupFacts: f}, false, nil
	}
	for i, e := range list {
		if sameSetup(e.setupFacts, f) {
			return e, true, slices.Delete(slices.Clone(list), i, i+1)
		}
	}
	root, _ := keyDir()
	base := setupNameFor(f)
	name := base
	for n := 2; ; n++ {
		taken := slices.ContainsFunc(list, func(e setupEntry) bool { return e.name == name })
		if _, err := os.Stat(filepath.Join(root, setupsFolder, name)); !taken && errors.Is(err, os.ErrNotExist) {
			break
		}
		name = fmt.Sprintf("%s-%d", base, n)
	}
	return setupEntry{name: name, sub: name, dir: filepath.Join(root, setupsFolder, name), setupFacts: f}, false, list
}

// saveCodeHash keeps the hash of the code beside the picked setup's keys.
func saveCodeHash(hash string) error {
	d, err := setupKeyDir()
	if err != nil {
		return err
	}
	return writePrivate(filepath.Join(d, setupCodeFile), []byte(hash+"\n"))
}

// addedLine says what setup added beside the setups that stay: "Added
// Codex as a builder for acme/app. Claude Code for acme/shop on this
// computer stays as it was."
func addedLine(f setupFacts, replaces bool, others []setupEntry) string {
	if len(others) == 0 && !replaces {
		return ""
	}
	who := "an agent"
	if a, ok := agentpkg.For(f.agent); ok && f.agent != "" {
		who = agentTitle(a)
	}
	line := fmt.Sprintf("Added %s as a %s for %s.", who, andList(f.roles), cleanRepos(f.repos))
	if replaces {
		line = fmt.Sprintf("Set %s up again as a %s for %s, in place of the setup for the same repositories.", who, andList(f.roles), cleanRepos(f.repos))
	}
	if len(others) > 0 {
		var kept []string
		for _, e := range others {
			kept = append(kept, describeSetup(e.setupFacts))
		}
		stays := "stays as it was"
		if len(kept) > 1 {
			stays = "stay as they were"
		}
		line += fmt.Sprintf(" %s on this computer %s. To start one later, in its own window: mergepace work --setup <name> (mergepace work lists them).", andList(kept), stays)
	}
	return line + "\n"
}

// writePrivate writes b to path, readable only by this user (0600, in a
// 0700 folder), replacing what was there: a half-written file is never
// in place.
func writePrivate(path string, b []byte) error {
	d := filepath.Dir(path)
	if err := os.MkdirAll(d, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(d, ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// setupSecrets is every setup's keys folder and key files, for the check
// that the agent users can open none of them.
func setupSecrets() []string {
	root, err := keyDir()
	if err != nil {
		return nil
	}
	out := []string{root}
	dirs := []string{root}
	if entries, err := os.ReadDir(filepath.Join(root, setupsFolder)); err == nil {
		out = append(out, filepath.Join(root, setupsFolder))
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, filepath.Join(root, setupsFolder, e.Name()))
			}
		}
	}
	for i, d := range dirs {
		if i > 0 {
			out = append(out, d)
		}
		for _, r := range workerRoles {
			out = append(out, filepath.Join(d, "worker-"+r+".json"))
		}
	}
	return out
}
