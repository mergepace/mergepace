package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
)

// Pickers on the code host adapter (ui design, "Rules and settings without
// typing", Customize › Pickers; build step 3): the default branch's folders
// and the repository's labels, so rules are picked, not typed.
//
// The folder tree comes from the tree cache routing reads too
// (codehost.Trees, shared through the router): read at most once per head
// of the default branch, the head from push events or read again at most
// every codehost.HeadTTL. The picker offers at most maxPickerFolders
// folders (shallower ones first, so every top-level folder stays);
// the rest is counted ("and N more"), and a list the code
// host cut short says "at least N". Labels are cached for labelsTTL. "Set
// for you › Risky files" counts the files of the same cached tree.

const (
	// pickerFailTTL is how long a failed read is remembered, so a broken
	// code host isn't asked again on every page view.
	pickerFailTTL = codehost.FailTTL
	// maxPickerFolders caps the folders the picker offers, shallower ones
	// first; the rest is counted ("and N more").
	maxPickerFolders = 5000
	// pickerLevels is how many folder levels one answer opens.
	pickerLevels = 2
)

// pickerTree is one repository's files at one commit of its default
// branch, as the shared cache keeps them.
type pickerTree struct{ *codehost.Tree }

// riskyCount counts the kept files of repo's tree t the risky-files list
// of policy matches, remembered per tree and list (riskyCounts). atLeast
// is true when not every file is kept, so there may be more.
func (s *Server) riskyCount(repo string, t *pickerTree, policy mergerule.Policy) (n int, atLeast bool) {
	return s.pickers.risky.count(repo, t, policy), !t.Complete || len(t.Files) != t.AllFiles
}

// pickerFolder is one folder of the folder picker: ticking it stores Value.
type pickerFolder struct {
	Path  string `json:"path"`
	Name  string `json:"name"`
	Value string `json:"value"`
	// Inside: it has folders of its own. Folders lists them while the
	// answer opens that level; otherwise they come on demand (under=Path).
	Inside  bool           `json:"has_folders"`
	Folders []pickerFolder `json:"folders,omitempty"`
}

// under lists the folders inside dir ("" for the top), levels deep.
func (t *pickerTree) under(dir string, levels int) []pickerFolder {
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	i, _ := slices.BinarySearch(t.Folders, prefix)
	var out []pickerFolder
	for ; i < len(t.Folders) && strings.HasPrefix(t.Folders[i], prefix); i++ {
		p := t.Folders[i]
		rest := p[len(prefix):]
		if rest == "" || strings.Contains(rest, "/") {
			continue
		}
		f := pickerFolder{Path: p, Name: rest, Value: p + "/**"}
		if j := i + 1; j < len(t.Folders) && strings.HasPrefix(t.Folders[j], p+"/") {
			f.Inside = true
			if levels > 1 {
				f.Folders = t.under(p, levels-1)
			}
		}
		out = append(out, f)
	}
	return out
}

// pickerCache is the server's way to the shared tree cache: the router's
// when there is one (so pages and routing read the code host once per
// head), else its own.
type pickerCache struct {
	once   sync.Once
	own    codehost.Trees
	shared atomic.Pointer[codehost.Trees]
	// found is, per repository, a hash of the found entries last joined
	// into its settings (withFound), so a change drops the merge
	// decisions made with the old ones (foundChanged).
	foundMu sync.Mutex
	found   *listcache.LRU[string, [32]byte]
	// risky keeps the last risky-file counts (riskycount.go).
	risky riskyCounts
}

// foundSeenMax caps the repositories whose found entries' hash is kept;
// past it the busiest organization's least recently seen one is given up
// (a change to it then shows only once the kept decisions expire, as
// before).
const foundSeenMax = 10000

// foundOwner groups a found-list key (a lower-case repository) by its
// organization: the part before "/", one group for a key without one.
func foundOwner(repo string) string {
	owner, _, _ := strings.Cut(repo, "/")
	return owner
}

// foundChanged records h as repo's found entries and reports whether they
// differ from the ones recorded before (false the first time).
func (p *pickerCache) foundChanged(repo string, h [32]byte) bool {
	key := strings.ToLower(repo)
	p.foundMu.Lock()
	defer p.foundMu.Unlock()
	if p.found == nil {
		p.found = listcache.NewLRU[string, [32]byte](foundSeenMax, foundSeenMax, foundOwner)
	}
	old, ok := p.found.Get(key)
	p.found.Put(key, h)
	return ok && old != h
}

// trees is the tree cache in force, settled on first use (a page, a task
// or a push): the server's own is offered to the router, which keeps the
// first cache offered.
func (s *Server) trees() *codehost.Trees {
	s.pickers.once.Do(func() {
		t := &s.pickers.own
		t.Now = func() time.Time { return s.Now() }
		if s.Router != nil {
			t = s.Router.ShareTrees(t)
		}
		t.SetCodeowners(hostCodeowners(s.codeHost()))
		s.pickers.shared.Store(t)
	})
	return s.pickers.shared.Load()
}

// hostCodeowners is where the code host reads CODEOWNERS from, first match
// wins: as its adapter h (codeHost) says, else as its web pages (hostWeb)
// say, for a server without one; nil: the default places.
func hostCodeowners(h codehost.Permissions) []string {
	if p := codehost.CodeownersPaths(h); p != nil {
		return p
	}
	return codehost.CodeownersPaths(hostWeb(defaultWebBase))
}

// TreeCache is the tree cache pages and routing share (see trees), for
// wiring its database (codehost.Trees.Saved) before the server answers.
func (s *Server) TreeCache() *codehost.Trees { return s.trees() }

// ReadFound reads repo's found entries once through p (the code host the
// pickers read), as the server's tree cache reads them (pickerTrees, the
// code host's CODEOWNERS places), without keeping them: for the command
// line, which has no cache. A tree that can't be read gives none.
func ReadFound(ctx context.Context, p route.Pickers, repo string) codehost.FoundNow {
	t := &codehost.Trees{}
	t.SetCodeowners(hostCodeowners(nil))
	return t.Found(ctx, pickerTrees{p}, repo, "", time.Time{})
}

// pickerTrees reads trees for the tree cache through the pickers' source.
type pickerTrees struct{ route.Pickers }

func (p pickerTrees) ReadFile(ctx context.Context, owner, name, ref, path string) ([]byte, bool, error) {
	if f, ok := p.Pickers.(codehost.FileReader); ok {
		return f.ReadFile(ctx, owner, name, ref, path)
	}
	return nil, false, errors.New("this code host can't read files")
}

// CodeownersPaths passes on where the pickers' source reads CODEOWNERS
// from, when it says (nil: the default places, codehost.Codeowners).
func (p pickerTrees) CodeownersPaths() []string {
	if cr, ok := p.Pickers.(codehost.CodeownersReader); ok {
		return cr.CodeownersPaths()
	}
	return nil
}

// pickerSource is what repo's pickers read through: its own reader when it is
// on another code host (nil when that one can't fill them), else the git host
// client, or the router's source when it has them. nil when neither does.
func (s *Server) pickerSource(repo string) route.Pickers {
	if s.pickerHost != nil {
		return s.pickerHost
	}
	if s.Router != nil && s.Router.SourceOf != nil {
		if src := s.Router.SourceOf(repo); src != nil {
			p, _ := src.(route.Pickers)
			return p
		}
	}
	if s.GitHub != nil {
		return s.GitHub
	}
	if s.Router != nil {
		if p, ok := s.Router.SrcOf(repo).(route.Pickers); ok {
			return p
		}
	}
	return nil
}

// folderSource is what repo's folders are read through: pickerSource, or its
// own code host's reader when that one can't fill the labels picker. nil: no
// folders can be read, now or later.
func (s *Server) folderSource(repo string) codehost.TreeReader {
	if host := s.pickerSource(repo); host != nil {
		return pickerTrees{host}
	}
	if own, ok := sourceElsewhere(s.Router, repo).(codehost.TreeReader); ok {
		return own
	}
	return nil
}

// pickerTree is repo's cached tree at the head of its default branch,
// read when the head moved or nothing is kept. ok is false when it can't be
// read now (no code host, a read failed recently, or ctx ended first).
func (s *Server) pickerTree(ctx context.Context, repo string) (t *pickerTree, ok bool) {
	host := s.folderSource(repo)
	if host == nil || keptHost(ctx) { // kept-only page: never the code host (#5658)
		return nil, false
	}
	tree, ok := s.trees().Tree(ctx, host, repo, "", time.Time{})
	if !ok {
		return nil, false
	}
	return &pickerTree{tree.CutFolders(maxPickerFolders)}, true
}

// cachedRiskyTree is repo's tree for "Set for you": the cached one, or one
// read within a short wait at background priority (it only adds a count,
// so it gives way first when the code host's budget runs low, #573).
func (s *Server) cachedRiskyTree(ctx context.Context, repo string) (*pickerTree, bool) {
	ctx, cancel := context.WithTimeout(integration.WithPriority(ctx, integration.Background), 5*time.Second)
	defer cancel()
	return s.pickerTree(ctx, repo)
}

// pickerLabels is repo's label names through the label cache (labelsTTL).
// ok is false when they couldn't be read.
func (s *Server) pickerLabels(ctx context.Context, repo string) (labels []string, ok bool) {
	host := s.pickerSource(repo)
	if host == nil || keptHost(ctx) {
		return nil, false
	}
	owner, name, _ := strings.Cut(repo, "/")
	got, loaded, err := s.labelCache.get(s, repo).GetLoaded(ctx, func(ctx context.Context) ([]string, error) {
		return host.ListLabels(ctx, owner, name)
	})
	if err != nil || !loaded {
		return got, false
	}
	return got, true
}

// Words the pickers answer with when they can't.
const (
	pickerAdminOnly  = "Only the repository's admins change its rules, so the pickers are for them."
	pickerFoldersErr = "Mergepace couldn't read this repository's folders just now. Try again in a minute."
	pickerLabelsErr  = "Mergepace couldn't read this repository's labels just now. Try again in a minute."
	pickerBadFolder  = "That folder isn't in this repository's default branch. Pick one from the list."
)

// foldersAnswer is GET …/rules/pickers/folders.
type foldersAnswer struct {
	Under   string         `json:"under"`
	Folders []pickerFolder `json:"folders"`
	// More is how many folders weren't kept ("and N more"); AtLeast is
	// set when the code host cut its list short.
	More    int  `json:"more"`
	AtLeast bool `json:"at_least"`
	// Note is the same in words, for the line under the tree.
	Note string `json:"note,omitempty"`
}

// pickerFolders answers the folder picker: the folders inside under (the
// top when empty), pickerLevels deep; more come by asking again with under.
// Admins only (with sign-in on), since only they change rules.
func (s *Server) pickerFolders(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pickerRepo(w, r)
	if !ok {
		return
	}
	t, ok := s.pickerTree(r.Context(), repo)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": pickerFoldersErr})
		return
	}
	under := strings.Trim(r.URL.Query().Get("under"), "/")
	if under != "" {
		if _, found := slices.BinarySearch(t.Folders, under); !found {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": pickerBadFolder})
			return
		}
	}
	a := foldersAnswer{Under: under, Folders: t.under(under, pickerLevels), More: t.MoreFolders(), AtLeast: !t.Complete}
	if a.Folders == nil {
		a.Folders = []pickerFolder{}
	}
	switch {
	case a.More > 0 && a.AtLeast:
		a.Note = "and at least " + strconv.Itoa(a.More) + " more folders"
	case a.More > 0:
		a.Note = "and " + strconv.Itoa(a.More) + " more folders"
	case a.AtLeast:
		a.Note = "This repository is too big to list whole: some folders may be missing. Type a pattern for them."
	}
	writeJSON(w, http.StatusOK, a)
}

// pickerLabelList answers the label picker: the repository's labels.
func (s *Server) pickerLabelList(w http.ResponseWriter, r *http.Request) {
	repo, ok := s.pickerRepo(w, r)
	if !ok {
		return
	}
	labels, ok := s.pickerLabels(r.Context(), repo)
	if !ok {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": pickerLabelsErr})
		return
	}
	if labels == nil {
		labels = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"labels": labels})
}

// pickerRepo is the repository a picker request is for, once the person
// may open it and change its rules; otherwise it answers and ok is false.
func (s *Server) pickerRepo(w http.ResponseWriter, r *http.Request) (string, bool) {
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return "", false
	}
	if !s.canEdit(r.Context(), r, repo) {
		writeJSON(w, http.StatusForbidden, map[string]string{"error": pickerAdminOnly})
		return "", false
	}
	return repo, true
}

// Trusted reviewer accounts, picked (ui design, "Customize: pick, don't
// type"): the accounts that gave a review on this repository's pull
// requests lately, from the review events Mergepace already recorded (no
// call to the code host).
const (
	// reviewerPickDays is how far back recorded reviews are looked at.
	reviewerPickDays = 30
	// maxReviewerPicks caps the accounts offered besides the saved ones.
	maxReviewerPicks = 20
)

// reviewerPick is one trusted reviewer account in the picker.
type reviewerPick struct {
	Login string
	// Saved: it is trusted now, so it is shown ticked.
	Saved bool
}

// reviewerPicks lists the saved accounts (always, ticked) and then the
// accounts that reviewed repo within reviewerPickDays before now, apps
// ("[bot]") first, at most maxReviewerPicks of them; accounts that built
// pull requests (a claim's maker or agent owner) aren't offered, since their
// approvals wouldn't be another reviewer's.
func reviewerPicks(kept, recent []events.Event, saved []string, now time.Time) []reviewerPick {
	var out []reviewerPick
	seen := map[string]bool{}
	for _, l := range saved {
		k := strings.ToLower(strings.TrimSpace(l))
		if k != "" && !seen[k] {
			seen[k] = true
			out = append(out, reviewerPick{Login: strings.TrimSpace(l), Saved: true})
		}
	}
	built := map[string]bool{}
	for _, e := range slices.Concat(kept, recent) {
		if e.Kind == events.ClaimGranted {
			built[strings.ToLower(e.Maker)] = true
			built[strings.ToLower(lease.Owner(e.Agent))] = true
		}
	}
	var apps, people []string
	for _, e := range slices.Concat(kept, recent) {
		login := strings.TrimSpace(e.Agent)
		k := strings.ToLower(login)
		if e.Kind != events.Review || login == "" || seen[k] || built[k] ||
			now.Sub(e.At) > reviewerPickDays*24*time.Hour {
			continue
		}
		seen[k] = true
		if strings.HasSuffix(k, "[bot]") {
			apps = append(apps, login)
		} else {
			people = append(people, login)
		}
	}
	for _, l := range slices.Concat(apps, people) {
		if len(out) >= len(saved)+maxReviewerPicks {
			break
		}
		out = append(out, reviewerPick{Login: l})
	}
	return out
}

// reviewerPicksFor is reviewerPicks from the events kept for repo.
func (s *Server) reviewerPicksFor(repo string, saved []string) []reviewerPick {
	return reviewerPicks(s.Events.KeptLonger(repo), s.Events.Recent(repo, events.KeepPerRepo), saved, s.Now())
}
