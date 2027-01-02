package main

// Slots, the settings file and the folder per start for `mergepace work`
// (#639). Design: docs/design/launch/README.md, "The agents you need, set up
// in one step" › "4. One worker, many slots". Worker side only: the server
// still offers one start per wait (#653).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
)

// maxSlots is the most starts one worker process runs at once.
const maxSlots = 8

// slots counts the starts a worker process runs at once. A nil *slots is
// one unlimited, untracked place (tests, CI).
type slots struct {
	mu      sync.Mutex
	n, used int
	changed chan struct{} // closed (and replaced) when a slot frees
}

func newSlots(n int) *slots { return &slots{n: n, changed: make(chan struct{})} }

// tryAcquire takes a free slot; false when all are busy.
func (s *slots) tryAcquire() bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used >= s.n {
		return false
	}
	s.used++
	return true
}

// freeCount is how many slots are free now, at least 1 (a caller that waits
// for a free slot first never sees less).
func (s *slots) freeCount() int {
	if s == nil {
		return 1
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return max(s.n-s.used, 1)
}

func (s *slots) release() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.used > 0 {
		s.used--
	}
	close(s.changed)
	s.changed = make(chan struct{})
}

// waitFree blocks until a slot is free (false when ctx ends first), so a
// worker with every slot busy keeps no wait open.
func (s *slots) waitFree(ctx context.Context) bool {
	if s == nil {
		return ctx.Err() == nil
	}
	for {
		s.mu.Lock()
		free, ch := s.used < s.n, s.changed
		s.mu.Unlock()
		if free {
			return ctx.Err() == nil
		}
		select {
		case <-ctx.Done():
			return false
		case <-ch:
		}
	}
}

// fork is a copy of w for one start: the same key, agent and tiers, with
// its own usage state, so starts running at once never share it.
func (w *workCmd) fork() *workCmd {
	return &workCmd{key: w.key, agent: w.agent, tiers: w.tiers, name: w.name, only: w.only, out: w.out,
		client: w.client, run: w.run, report: w.report, slots: w.slots, dir: w.dir, clone: w.clone, openPR: w.openPR,
		runAs: w.runAs, runner: w.runner, separate: w.separate, keyEnv: w.keyEnv, runnerSaves: w.runnerSaves, own: w.own, ready: w.ready, ff: w.ff, pre: w.pre, help: w.help, machine: w.machine, startLine: w.startLine}
}

// workSettings is the worker's settings file (work.json beside the keys, or
// --settings). A flag given on the command line wins over the file. Unknown
// fields are refused, so a misspelt setting isn't silently ignored.
type workSettings struct {
	Agent    string `json:"agent,omitempty"`
	Role     string `json:"role,omitempty"`
	Light    string `json:"light,omitempty"`
	Standard string `json:"standard,omitempty"`
	Strong   string `json:"strong,omitempty"`
	Tiers    string `json:"tiers,omitempty"`
	Args     string `json:"args,omitempty"`
	// AgentArgs replaces the agent's headless defaults when present, even
	// empty.
	AgentArgs *string `json:"agent-args,omitempty"`
	Repo      string  `json:"repo,omitempty"`
	Name      string  `json:"name,omitempty"`
	Slots     int     `json:"slots,omitempty"`
	Dir       string  `json:"dir,omitempty"`
	Clone     string  `json:"clone,omitempty"`
	OpenPR    string  `json:"open-pr,omitempty"`
}

// readWorkSettings reads the settings file at path; when path is "" it reads
// the default one and a missing file is no settings.
func readWorkSettings(path string) (workSettings, error) {
	var s workSettings
	explicit := path != ""
	if !explicit {
		d, err := setupKeyDir()
		if err != nil {
			return s, nil
		}
		path = filepath.Join(d, "work.json")
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) && !explicit {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("reading the settings file: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return s, fmt.Errorf("%s isn't a valid settings file (%v). Fix it or remove it", path, err)
	}
	return s, nil
}

// pickKeys is the signed-in worker keys for role, or every one when role is
// "": one process serves every role it has a key for.
func pickKeys(role string) ([]workerKey, error) {
	if role != "" {
		k, err := pickKey(role)
		return []workerKey{k}, err
	}
	var found []workerKey
	for _, r := range workerRoles {
		if k, _, err := readKey(r); err == nil {
			found = append(found, k)
		} else if loggedIn(r) {
			return nil, fmt.Errorf("the %s access key can't be read: %w. Run mergepace login --role %s again", r, err, r)
		}
	}
	if len(found) == 0 {
		return nil, errors.New("no worker is signed in on this computer: run mergepace login")
	}
	return found, nil
}

type dirKey struct{}

// withDir makes dir the folder the agent runs in.
func withDir(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, dirKey{}, dir)
}

// workBase is the folder the starts' folders are made in: w.dir, or
// mergepace/work in the user's cache folder.
func (w *workCmd) workBase() string {
	if w.dir != "" {
		return w.dir
	}
	if c, err := os.UserCacheDir(); err == nil {
		return filepath.Join(c, "mergepace", "work")
	}
	return filepath.Join(os.TempDir(), "mergepace-work")
}

// startDir makes a fresh private folder for one start, under w.dir (default:
// the user's cache folder), and puts a clone of repo in it when w.clone says
// where clones come from ("{repo}" is replaced by owner/name). The caller
// removes it after the start.
func (w *workCmd) startDir(ctx context.Context, repo, startID string) (string, error) {
	if w.clone != "" && !validRepoName(repo) {
		// Checked before anything is made: a template that is just
		// "{repo}" mustn't turn a repository name into an address of
		// Mergepace's choosing.
		return "", fmt.Errorf("%q isn't a repository name (owner/name), so it isn't cloned. Check the start Mergepace sent", repo)
	}
	base := w.workBase()
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", fmt.Errorf("making the work folder %s: %w. Pick another with --dir", base, err)
	}
	dir, err := os.MkdirTemp(base, startDirPrefix(startID))
	if err != nil {
		return "", fmt.Errorf("making a folder for this start in %s: %w. Pick another with --dir", base, err)
	}
	if w.clone == "" {
		return dir, nil
	}
	cctx, cancel := context.WithTimeout(ctx, cloneTimeout)
	defer cancel()
	to := dir
	if w.clonesBelow() {
		to = filepath.Join(dir, path.Base(repo))
	}
	// "--" ends git's options, so the address is never read as one.
	cmd := exec.CommandContext(cctx, "git", "clone", "--quiet", "--", strings.ReplaceAll(w.clone, "{repo}", repo), to)
	cmd.Env = agentEnv(os.Environ(), gitEnvFrom(ctx)) // no worker key reaches git; the run's own git access may (#6510)
	if out, err := cmd.CombinedOutput(); err != nil {
		os.RemoveAll(dir)
		return "", fmt.Errorf("cloning %s into the start's folder failed: %v: %s. Check --clone and that this computer can read the repository", repo, err, strings.TrimSpace(string(out)))
	}
	return dir, nil
}

// clonesBelow says whether a start's clone goes into a subfolder of its
// folder: for an agent that can't make a branch in the folder it starts in.
// With --open-pr the worker makes the branch itself, in the folder.
func (w *workCmd) clonesBelow() bool {
	return w.clone != "" && w.openPR == "" && agentpkg.KeepsTopGit(w.adapter())
}

// folderLine tells such an agent where its clone is, or goes.
func (w *workCmd) folderLine(repo string) string {
	switch {
	case !agentpkg.KeepsTopGit(w.adapter()) || w.openPR != "":
		return ""
	case w.clone != "" && w.runAs == "":
		return fmt.Sprintf("\n\nThe repository is cloned in the subfolder %s of this run's folder: work there.", path.Base(repo))
	}
	return "\n\nClone the repository into a subfolder of this run's folder and work there, never into the folder itself: you can't write a .git there, so you couldn't make a branch."
}

// cloneTimeout is the longest a start's clone may take.
const cloneTimeout = 10 * time.Minute

// staleStartDir is the age after which a start's folder can't belong to a
// run any more: longer than a clone and a run together.
const staleStartDir = cloneTimeout + workRun + 30*time.Minute

// startDirPrefix begins the name of every start's folder: the start ID and
// "-" (os.MkdirTemp adds random digits).
func startDirPrefix(startID string) string { return cleanName(startID) + "-" }

// isStartDirName says whether name is a folder startDir made for a start ID
// ("s-", hex, "-", digits), so a sweep never touches anything else in a
// --dir a person picked.
func isStartDirName(name string) bool {
	id, digits, ok := strings.Cut(strings.TrimPrefix(name, "s-"), "-")
	if !ok || !strings.HasPrefix(name, "s-") || id == "" || digits == "" {
		return false
	}
	for _, r := range id {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// maxSweep is the most old folders one sweep removes, so a start-up never
// spends long on it; the next start-up takes the rest.
const maxSweep = 50

// sweepStartDirs removes the starts' folders in base that a worker killed
// hard left behind: only folders startDir made, and only those older than
// any run can last, so a worker running at the same time on the same
// folder loses nothing. An interrupted run's folder has its own time and
// number (pruneKept). It returns how many it removed.
func sweepStartDirs(base string, now time.Time) int {
	entries, err := os.ReadDir(base)
	if err != nil {
		return 0
	}
	n := pruneKept(base, now)
	for _, e := range entries {
		if n >= maxSweep {
			break
		}
		// A start's folder, or the task file beside it.
		name, isPrompt := strings.CutSuffix(e.Name(), promptSuffix)
		if e.IsDir() == isPrompt || !isStartDirName(name) {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < staleStartDir {
			continue
		}
		if _, err := os.Stat(filepath.Join(base, name+keptSuffix)); err == nil {
			continue // kept for the run that goes on (work_resume.go)
		}
		if os.RemoveAll(filepath.Join(base, e.Name())) == nil {
			n++
		}
	}
	return n
}
