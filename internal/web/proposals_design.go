package web

// A design the planner sends (#1974, docs/design/designdrafts/README.md,
// "Who opens the pull request" and "What Mergepace checks"): propose_change
// with kind design. Only a planner start made to write a design for that
// issue may send one (designdraft.StartIssue), and only where the planner is
// on. Mergepace checks the text (internal/designdraft), then opens the pull
// request from mergepace/design-<issue>, or updates the one open, through
// openRepoChange. Pull requests from mergepace/ branches are a person's to
// merge, whatever the rules for agents say, and Mergepace never merges them
// (mergerule.Facts.Setup). Nothing is kept as a waiting proposal. With the
// planner setting, the code host's permission or the branch unread, nothing
// is written (fail closed).
//
// The text, the title and the questions are outside text: data, put in a
// file for a person to read, never read as instructions.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/designdraft"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/proposals"
)

// msgDesignWho is the refusal of a design from a run that isn't a planner's.
const msgDesignWho = "Only a planner run Mergepace started to write a design sends one."

// msgDesignNotStarted is the refusal of a design from a start that wasn't
// made to write a design for that issue.
const msgDesignNotStarted = "This run wasn't started to write a design for that issue, so Mergepace takes no design from it. A person presses Write a design first on the issue to start one."

// msgDesignPlannerOff: the planner isn't on, or its setting can't be read.
const msgDesignPlannerOff = "The planner is off for this repository (or Mergepace can't read its setting just now), so it writes no design. Turn the planner on in Setup, then press Write a design first again."

// msgDesignMoved is the answer when the design's branch has moved since the
// planner read it: a person's edits are never overwritten.
const msgDesignMoved = "The design's branch has changed since you read it (a person may have edited it), so nothing was written. Read the branch again with its commit, keep those edits in your next version, and send it again."

// errDesignMoved is msgDesignMoved as the error openRepoChange stops with.
var errDesignMoved = &changeStop{msgDesignMoved}

// proposeOrDesign is propose for every kind but design, which it opens as a
// pull request. startID is the start the proposal comes from.
func (s *Server) proposeOrDesign(ctx context.Context, repo string, role launcher.Role, startID string, req proposalReq) (int, any, string) {
	if proposals.Kind(strings.TrimSpace(req.Change.Kind)) != proposals.KindDesign {
		return s.propose(ctx, repo, role, req)
	}
	return s.proposeDesign(ctx, repo, role, startID, req)
}

// proposeDesign checks the design req holds and opens or updates its pull
// request. It answers the HTTP status and either the answer or the
// refusal's words.
func (s *Server) proposeDesign(ctx context.Context, repo string, role launcher.Role, startID string, req proposalReq) (int, any, string) {
	in, err := proposalInput(repo, req)
	if err != nil {
		return http.StatusUnprocessableEntity, nil, err.Error()
	}
	if err := proposals.Check(in); err != nil {
		return http.StatusUnprocessableEntity, nil, err.Error()
	}
	if msg := proposeWho(role, in); msg != "" {
		return http.StatusForbidden, nil, msg
	}
	if !s.designStartFor(ctx, repo, startID, in.Change.Issue) {
		return http.StatusForbidden, nil, msgDesignNotStarted
	}
	cfg, ok := s.plannerSettingOf(repo)
	if !ok || !s.plannerOn(repo) {
		return http.StatusConflict, nil, msgDesignPlannerOff
	}
	host := s.changeHostOf()
	if host == nil || s.Setup == nil {
		return http.StatusServiceUnavailable, nil, changeNoApp
	}
	owner, name, _ := strings.Cut(repo, "/")
	files := &defaultFiles{ctx: ctx, host: host, owner: owner, name: name}
	if err := designdraft.Check(in.Change.Draft(), designdraft.Rules{Paths: cfg.DesignPaths(), Exists: files.exists}); err != nil {
		code := http.StatusUnprocessableEntity
		if errors.Is(err, designdraft.ErrUnread) {
			code = http.StatusServiceUnavailable
		}
		return code, nil, err.Error()
	}
	opened, err := s.openRepoChange(ctx, repo, designChange(in), "the planner")
	var stop *changeStop
	switch {
	case errors.Is(err, errDesignMoved):
		return http.StatusConflict, nil, msgDesignMoved
	case errors.As(err, &stop):
		return http.StatusServiceUnavailable, nil, stop.Why
	case err != nil:
		s.Log.Warn("proposals: opening a design", "repo", repo, "err", err)
		return http.StatusServiceUnavailable, nil, changeFailed
	}
	status := "opened"
	switch {
	case opened.Same:
		status = "unchanged"
	case opened.Updated:
		status = "updated"
	}
	return http.StatusCreated, map[string]any{"status": status, "repo": repo, "pull_request": opened.Number, "url": opened.URL,
		"note": "A person reads and merges the pull request. Mergepace never merges it, and nothing else happens until then."}, ""
}

// designStartFor reports whether startID is a start of repo made to write a
// design for issue. Anything it can't read says no (fail closed).
func (s *Server) designStartFor(ctx context.Context, repo, startID string, issue int) bool {
	r, ok := s.Launch.Store.(StartReader)
	if s.Launch.Store == nil || !ok || startID == "" {
		return false
	}
	st, found, err := r.Start(ctx, repo, startID)
	if err != nil || !found || st.Role != launcher.RolePlanner {
		return false
	}
	n, ok := designdraft.StartIssue(st.Rule, st.Task)
	return ok && n == issue
}

// designChange is the change that opens in's design as a pull request: one
// file, on mergepace/design-<issue>. The planner's head, when sent, must be
// the branch's commit while a pull request is open from it.
func designChange(in proposals.Input) repoChange {
	c := in.Change
	want := c.BranchHead
	return repoChange{
		Name:  designdraft.ChangeName(c.Issue),
		Title: "docs: " + designLine(in.Title),
		Body:  designBody(in),
		Files: []changeFile{{Path: c.Path, Edit: fileContent(c.Text)}},
		Expect: func(head string, open bool) error {
			if open && head != want {
				return errDesignMoved
			}
			return nil
		},
	}
}

// designBody is the pull request's description: what it is, who merges it,
// and the questions for the person, all as data the planner sent.
func designBody(in proposals.Input) string {
	c := in.Change
	var b strings.Builder
	fmt.Fprintf(&b, "A design for #%d, written by the planner. A person reads it and merges it; Mergepace never merges it.\n\n", c.Issue)
	if w := strings.TrimSpace(in.Why); w != "" {
		b.WriteString(w + "\n\n")
	}
	if len(c.Questions) > 0 {
		b.WriteString("Questions for you:\n\n")
		for i, q := range c.Questions {
			fmt.Fprintf(&b, "%d. %s\n", i+1, designLine(q.Text))
			for _, ch := range q.Choices {
				mark := ""
				if ch.Recommended {
					mark = " (recommended)"
				}
				fmt.Fprintf(&b, "   - %s%s\n", designLine(ch.Text), mark)
			}
		}
		b.WriteString("\n")
	}
	b.WriteString("Part of #" + fmt.Sprint(c.Issue) + ".\n")
	return b.String()
}

func designLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// treeHost is a code host that lists the files of a commit
// (*github.Client is one).
type treeHost interface {
	TreePaths(ctx context.Context, owner, name, commit string) (paths []string, complete bool, err error)
}

// defaultFiles answers whether a file is on the default branch, reading its
// files once.
type defaultFiles struct {
	ctx         context.Context
	host        changeHost
	owner, name string
	set         map[string]bool
	err         error
}

func (d *defaultFiles) exists(file string) (bool, error) {
	if d.set == nil && d.err == nil {
		d.read()
	}
	return d.set[file], d.err
}

func (d *defaultFiles) read() {
	th, ok := d.host.(treeHost)
	if !ok {
		d.err = designdraft.ErrUnread
		return
	}
	ctx, cancel := context.WithTimeout(d.ctx, changeTimeout)
	defer cancel()
	_, head, err := d.host.DefaultHead(ctx, d.owner, d.name)
	if err != nil {
		d.err = designdraft.ErrUnread
		return
	}
	paths, complete, err := th.TreePaths(ctx, d.owner, d.name, head)
	if err != nil || !complete {
		d.err = designdraft.ErrUnread
		return
	}
	d.set = make(map[string]bool, len(paths))
	for _, p := range paths {
		d.set[p] = true
	}
}
