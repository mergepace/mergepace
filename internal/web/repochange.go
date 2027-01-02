package web

// Open a change as a pull request (#2993): everywhere Mergepace would ask
// people to copy text and commit it to their repository, one button opens
// the pull request instead, and a person merges it. The usage report is
// the first user; .mergepace.yml changes (#3024) and the CI workflow file
// (#3025) follow.
//
// The change goes on a mergepace/<name> branch made from the default
// branch, never on the default branch itself, and Mergepace never merges
// it: the merge rules count a pull request from such a branch as a
// person's to merge (mergerule.Facts.Setup). Pressing the button again
// while its pull request is open updates that pull request instead of
// opening another. Only people who may change the setup press it (the
// handlers check); when the code host refuses the write, or anything
// fails, the person gets one line saying why and the copy steps.

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// repoChange is one change Mergepace opens as a pull request.
type repoChange struct {
	// Name makes the branch: mergepace/<Name> (lower-case letters, digits
	// and dashes).
	Name string
	// Title is the pull request's title and the commits' message; Body its
	// description.
	Title, Body string
	Files       []changeFile
	// Expect, when set, is asked once the change's branch is read and before
	// anything is written: head is the branch's commit ("" when there is no
	// branch), open whether a pull request is open from it. An error stops
	// the change with nothing written (a *changeStop says it in words). It is
	// how a change that must not overwrite what people put on the branch
	// (a design's) compares first.
	Expect func(head string, open bool) error
}

// changeFile is one file of a change.
type changeFile struct {
	Path string
	// Edit gives the file's new content from its current one (found false:
	// there is none yet). An error stops the whole change before anything
	// is written; its text is shown to the person (a changeStop says it in
	// plain words). Edit must give the same content when run again on its
	// own result, so pressing the button twice adds nothing twice. Never
	// put a secret in a file: the pull request is there for everyone with
	// read access to see.
	Edit func(old []byte, found bool) ([]byte, error)
}

// fileContent is an Edit that makes the file content, whatever was there.
func fileContent(content string) func([]byte, bool) ([]byte, error) {
	return func([]byte, bool) ([]byte, error) { return []byte(content), nil }
}

// changeStop is why a change can't be opened, in words for the person
// (one line, saying what to do instead).
type changeStop struct{ Why string }

func (e *changeStop) Error() string { return e.Why }

// changeOpened is a change's pull request.
type changeOpened struct {
	Number int
	URL    string
	// Updated: it was already open, and the press updated it.
	Updated bool
	// Same: the default branch already has every file as the change would
	// make it, so no pull request was needed.
	Same bool
}

// changeHost is what opening a change needs from the code host
// (*github.Client is one).
type changeHost interface {
	DefaultHead(ctx context.Context, owner, name string) (branch, head string, err error)
	BranchRef(ctx context.Context, owner, name, branch string) (string, bool, error)
	CreateBranch(ctx context.Context, owner, name, branch, sha string) error
	ResetBranch(ctx context.Context, owner, name, branch, sha string) error
	FileAt(ctx context.Context, owner, name, ref, path string) ([]byte, string, bool, error)
	PutFile(ctx context.Context, owner, name, branch, path, message string, content []byte, sha string) error
	OpenPullFrom(ctx context.Context, owner, name, branch string) (github.OpenedPull, bool, error)
	CreatePull(ctx context.Context, owner, name, branch, base, title, body string) (github.OpenedPull, error)
}

// changeName is what a change's name may be.
var changeName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

// changeTimeout bounds one press: a handful of reads and writes.
const changeTimeout = 30 * time.Second

// The lines a person sees when a change can't be opened. Each says what
// to do instead (the copy steps sit under it).
const (
	changeNoWrite = "Mergepace may not open pull requests here: the GitHub App needs Contents and Pull requests set to read and write. Accept them on GitHub, or copy the files by hand below."
	changeFailed  = "Couldn't reach GitHub just now. Try again in a minute, or copy the files by hand below."
	changeBusy    = "Mergepace is opening this change already. Reload the page in a moment."
	changeNoApp   = "This server reads GitHub with a token, so it can't open pull requests. Copy the files by hand below, or ask whoever runs it to set up the GitHub App."
)

// changeLocks keeps one press per repository and change at a time, across
// the presses this server copy is handling: a second press waits for
// nothing and says so. Only the presses in flight are kept.
type changeLocks struct {
	mu   sync.Mutex
	busy map[string]bool
}

func (l *changeLocks) take(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.busy[key] {
		return false
	}
	if l.busy == nil {
		l.busy = map[string]bool{}
	}
	l.busy[key] = true
	return true
}

func (l *changeLocks) give(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.busy, key)
}

// changeHostOf is the code host changes are opened through: ChangeHost
// when set (tests), else the GitHub client; nil when there is none.
func (s *Server) changeHostOf() changeHost {
	if s.ChangeHost != nil {
		return s.ChangeHost
	}
	if s.GitHub == nil {
		return nil
	}
	return s.GitHub
}

// openRepoChange opens ch in repo as a pull request from mergepace/<Name>,
// or updates the one already open from that branch, and logs it with who
// pressed. Every file's Edit runs on the default branch first, so an Edit
// that refuses stops the change before anything is written. A *changeStop
// says in words why nothing was opened.
func (s *Server) openRepoChange(ctx context.Context, repo string, ch repoChange, who string) (changeOpened, error) {
	host := s.changeHostOf()
	if host == nil || s.Setup == nil {
		return changeOpened{}, &changeStop{changeNoApp}
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || !changeName.MatchString(ch.Name) || len(ch.Files) == 0 {
		return changeOpened{}, errors.New("web: a change needs a repository, a name and files")
	}
	branch := mergerule.SetupBranchPrefix + ch.Name
	if !s.changeLocks.take(strings.ToLower(repo) + "\n" + branch) {
		return changeOpened{}, &changeStop{changeBusy}
	}
	defer s.changeLocks.give(strings.ToLower(repo) + "\n" + branch)
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()

	base, head, err := host.DefaultHead(ctx, owner, name)
	if err != nil {
		return changeOpened{}, s.changeError(repo, "reading the default branch", err)
	}
	if base == branch {
		// Never write to the default branch, whatever it is called.
		return changeOpened{}, &changeStop{"The default branch is " + branch + ", which Mergepace keeps for its own changes, so it can't open this change. Copy the files by hand below."}
	}
	// The change on the default branch as it is now: an Edit that refuses
	// stops it here, before any write; when nothing would change, no pull
	// request is needed.
	same := true
	for _, f := range ch.Files {
		old, _, found, err := host.FileAt(ctx, owner, name, head, f.Path)
		if err != nil {
			return changeOpened{}, s.changeError(repo, "reading "+f.Path, err)
		}
		next, err := f.Edit(old, found)
		if err != nil {
			return changeOpened{}, err
		}
		if !found || !bytes.Equal(old, next) {
			same = false
		}
	}
	pr, open, err := host.OpenPullFrom(ctx, owner, name, branch)
	if err != nil {
		return changeOpened{}, s.changeError(repo, "looking for the change's pull request", err)
	}
	if ch.Expect != nil {
		bhead, _, err := host.BranchRef(ctx, owner, name, branch)
		if err != nil {
			return changeOpened{}, s.changeError(repo, "reading the change's branch", err)
		}
		if err := ch.Expect(bhead, open); err != nil {
			return changeOpened{}, err
		}
	}
	if same && !open {
		return changeOpened{Same: true}, nil
	}
	if !open {
		// The branch is Mergepace's own: one left from a merged or closed
		// pull request starts again from the default branch.
		_, exists, err := host.BranchRef(ctx, owner, name, branch)
		if err != nil {
			return changeOpened{}, s.changeError(repo, "reading the change's branch", err)
		}
		if exists {
			err = host.ResetBranch(ctx, owner, name, branch, head)
		} else {
			err = host.CreateBranch(ctx, owner, name, branch, head)
		}
		if err != nil {
			return changeOpened{}, s.changeError(repo, "making the change's branch", err)
		}
	}
	// Each file on the branch as the Edit makes it from what the branch
	// has, so an open pull request keeps what's on it and gets ours once.
	for _, f := range ch.Files {
		old, sha, found, err := host.FileAt(ctx, owner, name, branch, f.Path)
		if err != nil {
			return changeOpened{}, s.changeError(repo, "reading "+f.Path+" on the change's branch", err)
		}
		next, err := f.Edit(old, found)
		if err != nil {
			return changeOpened{}, err
		}
		if found && bytes.Equal(old, next) {
			continue
		}
		if err := host.PutFile(ctx, owner, name, branch, f.Path, ch.Title, next, sha); err != nil {
			return changeOpened{}, s.changeError(repo, "writing "+f.Path, err)
		}
	}
	if open {
		s.Log.Info("setup: change updated", "repo", repo, "change", ch.Name, "pr", pr.Number, "by", who)
		return changeOpened{Number: pr.Number, URL: pr.URL, Updated: true}, nil
	}
	pr, err = host.CreatePull(ctx, owner, name, branch, base, ch.Title, ch.Body)
	if err != nil {
		// Opened meanwhile (another server copy): that one is the change.
		if p, found, ferr := host.OpenPullFrom(ctx, owner, name, branch); ferr == nil && found {
			return changeOpened{Number: p.Number, URL: p.URL, Updated: true}, nil
		}
		return changeOpened{}, s.changeError(repo, "opening the change's pull request", err)
	}
	s.Log.Info("setup: change opened", "repo", repo, "change", ch.Name, "pr", pr.Number, "by", who)
	return changeOpened{Number: pr.Number, URL: pr.URL}, nil
}

// changeError is err as the person reads it: a refusal for permission
// says which permissions the app needs; anything else, to try again. The
// log keeps what failed (GitHub's answer holds no secret).
func (s *Server) changeError(repo, doing string, err error) error {
	var ge *github.Error
	if errors.As(err, &ge) && (ge.Status == http.StatusForbidden || ge.Status == http.StatusNotFound) {
		s.Log.Info("setup: a change was refused", "repo", repo, "doing", doing, "status", ge.Status)
		return &changeStop{changeNoWrite}
	}
	s.Log.Warn("setup: opening a change", "repo", repo, "doing", doing, "err", err)
	return &changeStop{changeFailed}
}

// changeErrorLine is err as one line of plain words to save (never a
// secret): the code host's answer by its status, or that it couldn't be
// reached.
func changeErrorLine(err error) string {
	var ge *github.Error
	if errors.As(err, &ge) && ge.Status > 0 {
		return "the code host answered " + strconv.Itoa(ge.Status)
	}
	return "the code host couldn't be reached"
}

// Notice says what the press did: the change is already there (same), or
// the pull request it opened or updated, with what to do next (next) and a
// link to it.
func (o *changeOpened) Notice(same, next string) *uiNotice {
	if o.Same {
		return uiMsg{}.Notice(same)
	}
	verb := "Opened"
	if o.Updated {
		verb = "Updated"
	}
	return &uiNotice{Text: verb + " pull request #" + strconv.Itoa(o.Number) + ". " + next,
		Action: &uiAction{Label: "Open it ↗", Href: o.URL}}
}
