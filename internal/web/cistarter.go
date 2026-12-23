package web

// "Open a pull request with a test run" (#3921; Trust design §8): the Setup
// tests row, when Mergepace has seen no check but its own on any recent
// pull request, opens a pull request with the code host's starter test run
// (codehost.StarterTestRun: the adapter says the file's path and content,
// so no vendor is named here). It goes through openRepoChange: a
// mergepace/test-run branch, a pull request a person merges, never pushed
// to the default branch and never merged by Mergepace. Pressing it again
// updates the same pull request.

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

const (
	// setupStarterTests is the button's address under /r/{owner}/{name}/setup/.
	setupStarterTests = "starter-tests"
	// starterChangeName makes the branch: mergepace/test-run.
	starterChangeName = "test-run"
	// starterButton is the button's words.
	starterButton = "Open a pull request with a test run"
)

// starterTestRun is the starter test run of the code host; false when the
// host has none to offer (the row keeps "Show me how"). Without the
// code host's own adapter it is GitHub's, as every other link then is.
func (s *Server) starterTestRun() (path, content string, ok bool) {
	if h := s.codeHost(); h != nil {
		return codehost.StarterTestRun(h)
	}
	return codehost.StarterTestRun(hostWeb(s.webBase()))
}

// starterOffer is what the tests row offers: the button when Mergepace may
// write workflow files here, otherwise the host's pre-filled editor with the
// way to accept the missing permission. The zero value offers nothing, and
// the row keeps "Show me how".
type starterOffer struct {
	// Button: Mergepace opens the pull request.
	Button bool
	// Hand adds the file by hand in the host's editor, already filled in.
	Hand setupLink
	// Note and Accept say how to have Mergepace open it instead.
	Note   string
	Accept setupLink
}

// starterOfferFor says what the tests row offers: the person may change the
// setup, Mergepace can open pull requests here, and the host has a starter
// test run. A workflow file needs the host's Workflows permission (optional
// for the installation); without it the one action is the editor link, as on
// Agents › In my CI.
func (s *Server) starterOfferFor(ctx context.Context, repo string, rows []setupcheck.Row, canEdit bool) (o starterOffer) {
	// Only the tests row in the no_tests problem shows the offer, so only
	// then does it cost host reads (as labelAskFor does).
	if !canEdit || s.Setup == nil || s.changeHostOf() == nil || !slices.ContainsFunc(rows, func(r setupcheck.Row) bool {
		return r.Key == setupcheck.KeyTests && r.Problem == "no_tests"
	}) {
		return o
	}
	path, content, ok := s.starterTestRun()
	if !ok {
		return o
	}
	host := s.codeHost()
	w := codehost.Plan(ctx, host, repo, codehost.Workflows)
	if w.Ready() {
		o.Button = true
		return o
	}
	o.Hand = s.starterHandLink(ctx, repo, path, content)
	if o.Hand.Href != "" && len(w.Ask) > 0 && w.Link != "" {
		o.Note = starterAcceptNote
		o.Accept = setupLink{Text: w.Ask[0].Button + " ↗", Href: w.Link}
	}
	return o
}

// starterNoWrite is said when the host refuses the workflow file.
const starterNoWrite = "GitHub didn't let Mergepace write the workflow file. Accept the Workflows permission on GitHub, or add the file there by hand."

// starterAcceptNote says how to have Mergepace open the pull request.
const starterAcceptNote = "To open it for you, accept the Workflows permission."

// starterHandLink adds the starter file by hand in the host's editor,
// filled in; empty when the host has no such link.
func (s *Server) starterHandLink(ctx context.Context, repo, path, content string) setupLink {
	h := s.changeHostOf()
	if h == nil {
		return setupLink{}
	}
	owner, name, _ := strings.Cut(repo, "/")
	base, _, err := h.DefaultHead(ctx, owner, name)
	if err != nil {
		return setupLink{}
	}
	if l, ok := hostWeb(s.webBase()).NewFileLink(repo, base, path, content); ok {
		return setupLink{Text: "Add the file by hand ↗", Href: l}
	}
	return setupLink{}
}

// starterTestsChange is the pull request: the file as the host gives it.
// A file already there is kept as it is, so a person's edits on an open
// pull request survive pressing the button again.
func starterTestsChange(path, content, who string) repoChange {
	body := pressedBody("Mergepace saw no tests run on this repository's recent pull requests, so this adds a test run.", who, starterButton, "Set up",
		"`"+path+"`: runs the tests on every pull request. It picks how from the files in the repository; if yours isn't covered, put your own test command in its \"Run the tests\" step.",
		"Merge it to start running tests.")
	return newFileChange(starterChangeName, "Add a test run for pull requests", body, path, content)
}

// pressedBody is the text of a pull request opened by a button: what
// Mergepace saw, who pressed it (when known), the one file it adds and what
// to do next. It says Mergepace never merges it itself.
func pressedBody(saw, who, button, page, fileLine, next string) string {
	return openedPullBody(saw, who, button, page, next, fileLine)
}

// openedPullBody is pressedBody with any number of lines for engineers (the
// files it adds and what each does): the design's "Pull request opened by
// Mergepace", what changes and why, who asked, Next, then the fold.
func openedPullBody(saw, who, button, page, next string, details ...string) string {
	by := ""
	if who != "" {
		by = " " + who + " pressed **" + button + "** on Mergepace's " + page + " page."
	}
	lines := make([]string, len(details))
	for i, d := range details {
		lines[i] = "- " + d
	}
	m := message.Message{Why: saw + by, Next: next + " Mergepace never merges this pull request itself.", Detail: lines}
	return message.PullRequest(m).Body + "\n"
}

// newFileChange is a pull request that adds one file as the host gives it.
// A file already there is kept as it is, so a person's edits on an open pull
// request survive pressing the button again.
func newFileChange(name, title, body, path, content string) repoChange {
	return repoChange{
		Name:  name,
		Title: title,
		Body:  body,
		Files: []changeFile{{Path: path, Edit: func(old []byte, found bool) ([]byte, error) {
			if found {
				return old, nil
			}
			return []byte(content), nil
		}}},
	}
}

// addStarterTests opens (or updates) the starter test run's pull request.
func (s *Server) addStarterTests(ctx context.Context, repo, who string) (changeOpened, error) {
	path, content, ok := s.starterTestRun()
	if !ok {
		return changeOpened{}, &changeStop{"This code host has no starter test run to add. Follow the guide to add one by hand."}
	}
	return s.openRepoChange(ctx, repo, starterTestsChange(path, content, who), who)
}

// starterPress answers the button: the page after it shows the pull
// request, or one line saying why not, with a link that adds the file by
// hand in the host's own editor when it has one.
func (s *Server) starterPress(r *http.Request, repo, who string) (opened changeOpened, p setupProblem, status int) {
	p = setupProblem{Key: setupcheck.KeyTests}
	opened, err := s.addStarterTests(r.Context(), repo, who)
	if err == nil {
		p.Opened = &opened
		return opened, p, 0
	}
	var stop *changeStop
	if !errors.As(err, &stop) {
		s.Log.Warn("setup: adding the starter test run", "repo", repo, "err", err)
		err = &changeStop{changeFailed}
	}
	p.Text = err.Error()
	if p.Text == changeNoWrite {
		// A workflow file also needs the Workflows permission.
		p.Text = starterNoWrite
	}
	if path, content, ok := s.starterTestRun(); ok {
		if l := s.starterHandLink(r.Context(), repo, path, content); l.Href != "" {
			p.Links = []setupLink{l}
		}
	}
	return changeOpened{}, p, http.StatusUnprocessableEntity
}
