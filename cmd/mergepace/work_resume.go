package main

// Going on with a run that was interrupted (docs/design/resume/README.md,
// section 4; #1474). A builder's run that ends with an error while it works
// on a task (out of credits, a time limit, a crash) leaves its folder on this
// computer. When Mergepace hands its task to this worker again, and no other
// run worked on it since, the worker starts the agent in that folder, on the
// same session where the agent can (agent.Resumer): it has everything the
// run knew, and the edits that were never saved. When that fails, the task
// starts in a fresh folder with the resume note, as on any other computer.

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
)

const (
	// keptSuffix names the file beside a kept folder that says whose it is
	// (keptRun).
	keptSuffix = ".kept"
	// keepRun is how long an interrupted run's folder is kept: as long as
	// its saved branch.
	keepRun = 7 * 24 * time.Hour
	// maxKept is how many are kept at once, the newest: as many as a worker
	// runs at once.
	maxKept = maxSlots
	// resumeFailFast is how soon an agent asked to go on with a session
	// ends when it can't: one that got to work runs longer, and its end is
	// a run's end like any other.
	resumeFailFast = 30 * time.Second
)

// keptRun is whose folder is kept: a run of Agent on Repo, started as Start.
type keptRun struct {
	Repo  string `json:"repo"`
	Start string `json:"start"`
	Agent string `json:"agent"`
}

// resumeRun is what a builder's run on a task it was handed knows of the run
// before it.
type resumeRun struct {
	// last is the start of the run that stopped last on the task ("": none,
	// or a server that doesn't say).
	last string
	// over says that the run was ended on purpose (a person stopped it, it
	// reached its limit, its work is no longer needed): its folder isn't
	// kept.
	over func() bool
}

type resumeKey struct{}

func withResume(ctx context.Context, r resumeRun) context.Context {
	return context.WithValue(ctx, resumeKey{}, &r)
}

// withoutLast is ctx for the same run in a fresh folder.
func withoutLast(ctx context.Context) context.Context {
	r, ok := ctx.Value(resumeKey{}).(*resumeRun)
	if !ok {
		return ctx
	}
	return withResume(ctx, resumeRun{over: r.over})
}

// resumer is the worker's agent when it can go on with a session, nil when
// it can't. Runs of a separate agent user are in that user's own folder,
// which its runner removes.
func (w *workCmd) resumer() agentpkg.Resumer {
	if w.runAs != "" {
		return nil
	}
	r, _ := w.adapter().(agentpkg.Resumer)
	return r
}

// takeKept is the kept folder of the run that stopped last on the task this
// run was handed, now this run's own, with whose it was; "" when there is
// none.
func (w *workCmd) takeKept(ctx context.Context, repo string, now time.Time) (string, keptRun) {
	r, _ := ctx.Value(resumeKey{}).(*resumeRun)
	if r == nil || r.last == "" || w.resumer() == nil {
		return "", keptRun{}
	}
	for _, k := range keptIn(w.workBase()) {
		if !strings.EqualFold(k.run.Repo, repo) || !strings.EqualFold(k.run.Start, r.last) || k.run.Agent != w.adapter().Name() {
			continue
		}
		// Only one of the runs of this computer gets to remove the file.
		if st, err := os.Stat(k.dir); err != nil || !st.IsDir() || os.Remove(k.dir+keptSuffix) != nil {
			continue
		}
		_ = os.Chtimes(k.dir, now, now) // in use: no sweep takes it
		return k.dir, k.run
	}
	return "", keptRun{}
}

// endDir ends the folder of a run that ended at now with err: it is kept for the
// run that goes on, or removed. was is whose kept folder it was (takeKept).
func (w *workCmd) endDir(ctx context.Context, dir, repo, startID string, was keptRun, err error, now time.Time) {
	r, _ := ctx.Value(resumeKey{}).(*resumeRun)
	if a := w.resumer(); a != nil && r != nil && err != nil && !r.over() {
		k := keptRun{Repo: repo, Start: startID, Agent: w.adapter().Name()}
		if w.fastEnd {
			// The agent did nothing: the run before it is still the one to
			// go on with, and with none there is nothing to keep.
			k = was
		}
		if k.Start != "" && keepDir(dir, k) == nil {
			pruneKept(w.workBase(), now)
			return
		}
	}
	os.RemoveAll(dir)
}

// keepDir says whose the folder dir is, so it stays.
func keepDir(dir string, k keptRun) error {
	b, err := json.Marshal(k)
	if err != nil {
		return err
	}
	return os.WriteFile(dir+keptSuffix, b, 0o600)
}

// keptDir is one kept folder, since at.
type keptDir struct {
	dir string
	run keptRun
	at  time.Time
}

// keptIn is the folders kept in base, the newest first. Only folders startDir
// made count.
func keptIn(base string) []keptDir {
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil
	}
	var out []keptDir
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), keptSuffix)
		if !ok || e.IsDir() || !isStartDirName(name) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		k := keptDir{dir: filepath.Join(base, name), at: info.ModTime()}
		if b, err := os.ReadFile(k.dir + keptSuffix); err == nil {
			_ = json.Unmarshal(b, &k.run) // unread: nobody's, so it only waits to be removed
		}
		out = append(out, k)
	}
	slices.SortFunc(out, func(a, b keptDir) int { return cmp.Or(b.at.Compare(a.at), cmp.Compare(a.dir, b.dir)) })
	return out
}

// pruneKept removes the folders kept in base for longer than keepRun, and
// those past the newest maxKept. It returns how many it removed.
func pruneKept(base string, now time.Time) int {
	n := 0
	for i, k := range keptIn(base) {
		if i < maxKept && now.Sub(k.at) < keepRun {
			continue
		}
		// The file first: whoever removes it has the folder (takeKept).
		if os.Remove(k.dir+keptSuffix) == nil && os.RemoveAll(k.dir) == nil {
			n++
		}
	}
	return n
}

// resumedLine follows the start text of a run that goes on in the folder and
// session of the one that stopped.
const resumedLine = "\n\nThis is the folder and the session of the run that stopped, so its edits are still here, the ones that were never saved too. Go on from them: don't switch to the saved branch resume_note names, which may hold less. The claim ID and the start ID above are new: use these.\n"

// resumeLineFor and resumeFailedLine are what the worker prints about it.
func resumeLineFor(last string) string {
	return "Going on with the run that stopped (start " + serverText(last) + "), in its own folder and session.\n"
}

const resumeFailedLine = "The agent couldn't go on with that session: the task starts in a fresh folder, from what that run saved.\n"
