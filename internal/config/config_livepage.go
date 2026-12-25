package config

import (
	"fmt"
	"strings"
)

// LivePage is the server file's live_page: which repositories have a page
// anyone can open without signing in (docs/design/visitors/README.md, "The
// live page").
type LivePage struct {
	// Repositories are the repositories with a live page, as owner/name.
	// Only the server's own file counts; none by default.
	Repositories []string `yaml:"repositories"`
}

// MaxLivePages bounds live_page.repositories: each one keeps its answer in
// memory.
const MaxLivePages = 100

// LivePageOf is the listed repository with repo's name (any case), as it is
// written in the server file c, and whether there is one.
func (c Config) LivePageOf(repo string) (string, bool) {
	for _, r := range c.LivePage.Repositories {
		if r = strings.TrimSpace(r); r != "" && strings.EqualFold(r, repo) {
			return r, true
		}
	}
	return "", false
}

// LivePageError says what is wrong with p, or nil: each entry is owner/name.
func LivePageError(p LivePage) error {
	if len(p.Repositories) > MaxLivePages {
		return fmt.Errorf("live_page.repositories can list %d repositories, not %d", MaxLivePages, len(p.Repositories))
	}
	for _, r := range p.Repositories {
		owner, name, ok := strings.Cut(strings.TrimSpace(r), "/")
		if !ok || owner == "" || name == "" || strings.ContainsAny(name, "/ ") || strings.Contains(owner, " ") {
			return fmt.Errorf("live_page.repositories lists repositories as owner/name, not %q", r)
		}
	}
	return nil
}
