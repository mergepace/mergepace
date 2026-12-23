package web

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// Coverage lines on an organization's and a project's Rules for agents
// (docs/design/projects, "Finding the gaps" › Organization and project):
// "Rules for agents: none set here. 6 of 9 repositories get only the starter
// rules." and "4 of 9 repositories miss required files", each with its list
// folded under it. They are warnings only: nothing here blocks a task or a
// merge.
//
// Everything comes from what Mergepace already saved: the last Setup result
// of each repository (its Repository files row) and the saved rules at each
// level. Nothing is read from the code host per repository. A repository
// with no saved result, or whose result says "Can't check", is left out of
// both numbers and listed apart as "not checked yet".

// levelCoverageMax is the most repositories one page counts, so a big
// organization's page stays cheap; the page says when there are more.
const levelCoverageMax = 300

// levelCoverageLine is one coverage line: its sentence, the repositories it
// counts (Rows) and the ones not checked yet (Unchecked).
type levelCoverageLine struct {
	ID        string
	Title     string
	Rows      []uiRow
	Unchecked []uiRow
}

// levelCoverage is both lines; nil shows nothing.
type levelCoverage struct {
	Lines []levelCoverageLine
	// More says some repositories weren't counted (levelCoverageMax).
	More bool
}

// levelCoverageSeen says the viewer may see the lines: they have the code
// host role for the level (admins of it, not a role given in Mergepace), or
// live code host write on a repository at the level (at most
// levelRulesAsked are asked; an answer that can't be read counts as no).
func (s *Server) levelCoverageSeen(ctx context.Context, r *http.Request, v *levelPage, c *levelCall, repos []string) bool {
	if v.CanEdit && !c.grant {
		return true
	}
	if s.Auth == nil {
		return true
	}
	u := s.Auth.Current(r)
	if u == nil {
		return false
	}
	for _, repo := range repos[:min(len(repos), levelRulesAsked)] {
		if s.liveWrite(ctx, repo, u.Login, u.ID, false) == nil {
			return true
		}
	}
	return false
}

// levelCoverage builds the lines for the call's level over repos, the
// repositories the viewer can see. Nil when the viewer may not see them, or
// when nothing is saved to count from.
func (s *Server) levelCoverage(ctx context.Context, r *http.Request, v *levelPage, c *levelCall, repos []string) *levelCoverage {
	if s.Setup == nil || len(repos) == 0 || !s.levelCoverageSeen(ctx, r, v, c, repos) {
		return nil
	}
	cov := &levelCoverage{More: len(repos) > levelCoverageMax}
	repos = repos[:min(len(repos), levelCoverageMax)]
	server := agentrules.Server(s.serverAgentRules())
	// Never read the code host per repository: a repository ID that isn't
	// kept in memory counts as unreadable, so the repository is "not checked
	// yet".
	ctx = keptIDsOnly(ctx)
	var starter, miss levelCoverageCount
	for _, repo := range repos {
		rows, checked, ok := s.Setup.Latest(repo)
		if !ok || checked.IsZero() {
			starter.skip(repo)
			miss.skip(repo)
			continue
		}
		if lv, ok := s.rulesLevels(ctx, repo, server); !ok {
			starter.skip(repo)
		} else if _, only := onlyServerRules(agentrules.Stack(lv...)); only {
			starter.add(uiRow{Title: repo, Href: rulesPageHere(repo)})
		} else {
			starter.total++
		}
		if files, ok := s.requiredMissing(ctx, repo, rows); !ok {
			miss.skip(repo)
		} else if len(files) > 0 {
			miss.add(uiRow{Title: repo, Href: repoPath(repo) + "/setup", Line: "Missing: " + strings.Join(files, ", ")})
		} else {
			miss.total++
		}
	}
	own, _ := c.own.Level.Settings[levels.AgentRules].Value.([]agentrules.Block)
	line := "Rules for agents: "
	if len(own) == 0 {
		line += "none set here. "
	}
	cov.Lines = []levelCoverageLine{
		{ID: "coverage-rules", Title: line + starter.sentence("get only the basic rules from this server", "gets only the basic rules from this server"), Rows: starter.rows, Unchecked: starter.unchecked()},
		{ID: "coverage-files", Title: miss.sentence("miss required files", "misses required files"), Rows: miss.rows, Unchecked: miss.unchecked()},
	}
	return cov
}

// levelCoverageCount is one line's tally: total repositories counted, the
// ones it names (rows) and the ones left out.
type levelCoverageCount struct {
	total int
	rows  []uiRow
	left  []string
}

func (n *levelCoverageCount) add(row uiRow) {
	n.total++
	n.rows = append(n.rows, row)
}

func (n *levelCoverageCount) skip(repo string) { n.left = append(n.left, repo) }

// sentence is "6 of 9 repositories <many>" ("1 of 1 repository <one>"),
// then, when some weren't checked yet, how many.
func (n *levelCoverageCount) sentence(many, one string) string {
	if n.total == 0 && len(n.left) > 0 {
		return "Not checked yet: " + plural(len(n.left), "repository", "repositories") + "."
	}
	what := many
	if n.total == 1 {
		what = one
	}
	out := strconv.Itoa(len(n.rows)) + " of " + plural(n.total, "repository", "repositories") + " " + what + "."
	if len(n.left) > 0 {
		out += " " + plural(len(n.left), "repository", "repositories") + " not checked yet."
	}
	return out
}

func (n *levelCoverageCount) unchecked() []uiRow {
	rows := make([]uiRow, 0, len(n.left))
	for _, repo := range n.left {
		rows = append(rows, uiRow{Title: repo, Href: repoPath(repo) + "/setup", Line: "Not checked yet"})
	}
	return rows
}

// requiredMissing lists the labels of the required kinds the saved row
// found missing for repo. ok is false when the row isn't there, or says
// "Can't check" for a required kind with none found missing (a repository
// that can't be told is never counted as missing).
func (s *Server) requiredMissing(ctx context.Context, repo string, rows []setupcheck.Row) (files []string, ok bool) {
	i := slices.IndexFunc(rows, func(r setupcheck.Row) bool { return r.Key == setupcheck.KeyRepoFiles })
	if i < 0 || rows[i].Files == nil {
		return nil, false
	}
	v := s.repoFilesInForce(ctx, repo)
	if v.Unread != "" {
		return nil, false
	}
	cant := false
	for _, f := range rows[i].Files.Kinds {
		if v.level(f.Kind) != config.RepoFileRequired {
			continue
		}
		switch f.Status {
		case setupcheck.FileMissing:
			files = append(files, repoFileLabelOf(f.Kind))
		case setupcheck.FileCantCheck:
			cant = true
		}
	}
	return files, len(files) > 0 || !cant
}
