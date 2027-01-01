package web

// "Open a pull request" for the light first step (#891; docs/design/stats,
// "Suggestions that act", build step 4). When the Report suggests Mergepace's
// light first step for CI and Mergepace may write workflow files here, the
// suggestion's one action is a button that opens the pull request, instead
// of a link to the guide. The file comes from the code host's adapter
// (codehost.LightFirstStep), so no vendor is named here. It goes through
// openRepoChange, as Setup's starter test run does (cistarter.go): a
// mergepace/ci-first-step branch, a pull request a person merges, never
// pushed to the default branch and never merged by Mergepace. Pressing it
// again updates the same pull request. The press is a Setup action
// (setupAction), so only a person who may change the setup can make it.
// Without the permission, or when the host has no first step to offer, the
// suggestion keeps its link to the guide.

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/listcache"
)

const (
	// setupCIFirstStep is the button's address under /r/{owner}/{name}/setup/.
	setupCIFirstStep = "ci-first-step"
	// ciFirstStepChangeName makes the branch: mergepace/ci-first-step.
	ciFirstStepChangeName = "ci-first-step"
	// ciFirstStepButton is the button's words.
	ciFirstStepButton = "Open a pull request"
	// ciFirstStepWait bounds the background read of the permission.
	ciFirstStepWait = 5 * time.Second
	// ciOfferFresh is how long a read answer is used before a new read is
	// started behind the page (the host's own install cache is as long).
	ciOfferFresh = 10 * time.Minute
	// ciOfferMax bounds the saved answers.
	ciOfferMax = 2000
)

// firstStepOffer is one repository's last answer: may the first step be offered.
type firstStepOffer struct {
	offered, reading bool
	at               time.Time
}

// firstStepOfferCache keeps the last answer per repository, so the Report never
// waits on the code host for it. Zero value is ready; safe for many
// goroutines.
type firstStepOfferCache struct {
	once sync.Once
	mu   sync.Mutex
	lru  *listcache.LRU[string, firstStepOffer]
}

func (c *firstStepOfferCache) cache() *listcache.LRU[string, firstStepOffer] {
	c.once.Do(func() { c.lru = listcache.NewLRU[string, firstStepOffer](ciOfferMax, ciOfferMax, ownerOf) })
	return c.lru
}

// lightFirstStep is the host's light first step; false when it has none to
// offer. Without the code host's own adapter it is GitHub's, as every other
// link then is.
func (s *Server) lightFirstStep() (path, content string, ok bool) {
	if h := s.codeHost(); h != nil {
		return codehost.LightFirstStep(h)
	}
	return codehost.LightFirstStep(hostWeb(s.webBase()))
}

// ciFirstStepCan is true when the offer's static needs are met: Mergepace
// can open pull requests here and the host has a first step. No host call.
func (s *Server) ciFirstStepCan() bool {
	if s.Setup == nil || s.changeHostOf() == nil || s.codeHost() == nil {
		return false
	}
	_, _, ok := s.lightFirstStep()
	return ok
}

// ciFirstStepLive reads the host: does it allow writing workflow files
// here. Only a press, or the read behind a page, calls it; a permission
// that can't be read counts as no.
func (s *Server) ciFirstStepLive(ctx context.Context, repo string) bool {
	if !s.ciFirstStepCan() {
		return false
	}
	return codehost.Plan(ctx, s.codeHost(), repo, codehost.Workflows).Ready()
}

// ciFirstStepOffered is true when the suggestion's action is the button.
// It answers from what was read before and never waits on the code host
// (the first byte of the Report comes from saved data): an answer not read
// yet, or a permission that can't be read, keeps the link to the guide.
// A read older than ciOfferFresh, or none yet, starts one behind the page,
// so the next visit has the answer. The press checks the host itself.
func (s *Server) ciFirstStepOffered(repo string) bool {
	if !s.ciFirstStepCan() {
		return false
	}
	c := &s.firstStepOffers
	lru := c.cache()
	now := s.now()
	c.mu.Lock()
	o, _ := lru.Get(repo)
	start := !o.reading && (o.at.IsZero() || now.Sub(o.at) >= ciOfferFresh)
	if start {
		o.reading = true
		lru.Put(repo, o)
	}
	c.mu.Unlock()
	if start {
		s.goBackground("ci first step permission", func() {
			ctx, cancel := context.WithTimeout(context.Background(), pageWait(ciFirstStepWait))
			defer cancel()
			ok := s.ciFirstStepLive(ctx, repo)
			c.mu.Lock()
			lru.Put(repo, firstStepOffer{offered: ok, at: s.now()})
			c.mu.Unlock()
		})
	}
	return o.offered
}

// ciFirstStepChange is the pull request: the file as the host gives it. A
// file already there is kept as it is, so a person's edits on an open pull
// request survive pressing the button again.
func ciFirstStepChange(path, content, who string) repoChange {
	body := pressedBody("Mergepace saw many test runs stopped by a newer push, so this adds its light first step: it skips a run when a newer commit's run replaces it.", who, ciFirstStepButton, "Report",
		"`"+path+"`: a small job that says whether the run is still the newest. Next, copy the `pace` job into the workflow file that runs your tests, then add `needs: pace` to the slow jobs in that file. The guide, docs/ci.md, shows the whole file.",
		"Merging this alone changes nothing: copy its job into the workflow file that runs your tests.")
	return newFileChange(ciFirstStepChangeName, "Add Mergepace's light first step for CI", body, path, content)
}

// ciFirstStepPress opens (or updates) the pull request. On failure the
// text says why in one line and the status is the answer's; the person can
// still follow the guide.
func (s *Server) ciFirstStepPress(r *http.Request, repo, who string) (opened changeOpened, status int, text string) {
	path, content, ok := s.lightFirstStep()
	if !ok || !s.ciFirstStepLive(r.Context(), repo) {
		return changeOpened{}, http.StatusUnprocessableEntity, "Mergepace can't open this pull request here. Follow the guide, docs/ci.md, to add the light first step by hand."
	}
	opened, err := s.openRepoChange(r.Context(), repo, ciFirstStepChange(path, content, who), who)
	if err == nil {
		return opened, 0, ""
	}
	var stop *changeStop
	if !errors.As(err, &stop) {
		s.Log.Warn("setup: adding the light first step", "repo", repo, "err", err)
		err = &changeStop{changeFailed}
	}
	text = err.Error()
	if text == changeNoWrite {
		// A workflow file also needs the Workflows permission.
		text = "The code host didn't let Mergepace write the workflow file. Accept the Workflows permission there, or follow the guide, docs/ci.md, to add it by hand."
	}
	return changeOpened{}, http.StatusUnprocessableEntity, text
}

// ciFirstStepNext is where the page after a press goes: the pull request
// to merge, or back to the Report when nothing needed opening.
func ciFirstStepNext(repo string, o changeOpened) string {
	if strings.HasPrefix(o.URL, "https://") || strings.HasPrefix(o.URL, "http://") {
		return o.URL
	}
	return repoPath(repo) + "/report"
}
