package web

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/repofiles"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// The Repository files step of Set up (docs/design/projects, "Files a
// repository should have", Setup row). The checker keeps what each kind was
// found to be (setupcheck.KeyRepoFiles); the words are made here, from the
// level each kind has now, so a changed setting shows at once and nothing
// is read again. The step is optional: it never counts against "Setup is
// done" and blocks no task or merge.

// repoFilesView is the setting in force for one repository.
type repoFilesView struct {
	// Levels is each kind's level (required, recommended or off); a kind
	// left out is recommended.
	Levels map[string]string
	// By is who sets a required kind, in words ("organization fabrikam").
	By map[string]string
	// Unread says why the setting couldn't be read ("" when it was). The
	// step then says it can't check, and lists nothing as missing.
	Unread string
	// Refused are lines of the repository's own .mergepace.yml that don't
	// count there (config.RepoAppErrors), from its last read: never a new
	// read for the page.
	Refused []string
}

// repoFileLabelOf is a kind as people read it: its file name.
func repoFileLabelOf(kind string) string {
	switch kind {
	case "ci_tests":
		return "tests in CI"
	}
	for _, k := range repofiles.Default().Kinds() {
		if k.Name == kind && k.File != "" {
			return k.File
		}
	}
	return kind
}

// levelWords says whose level ref is.
func levelWords(ref levels.Ref) string {
	switch ref.Kind {
	case levels.Org:
		return "organization " + ref.Name
	case levels.Project:
		return "project " + ref.Name
	case levels.Server:
		return "this server"
	}
	return "this repository"
}

// repoFilesInForce is repo's repo_files setting in force and who sets each
// required kind: the top-most level whose own value is the one in force.
// Unread says why it couldn't be read; Refused is what the repository's
// own file says that doesn't count there.
func (s *Server) repoFilesInForce(ctx context.Context, repo string) (v repoFilesView) {
	// Refused comes from the read kept for the status issue
	// (repoAlertsFor): nothing is read for the page, and nothing is said
	// before the first read.
	defer func() {
		if a, ok := s.statusIssue.getAlerts(repo); ok && a.AppErrorsRefused != "" {
			v.Refused = []string{a.AppErrorsRefused}
		}
	}()
	server, _ := s.serverLevel()
	v = repoFilesView{Levels: s.Settings.Base.RepoFilesInForce(), By: map[string]string{}}
	chain := levels.Chain{}
	if s.levelsOn(ctx) {
		db := s.levelsStore()
		if db == nil {
			return repoFilesView{Unread: "the settings aren't loaded yet. Reload in a minute"}
		}
		rctx, cancel := context.WithTimeout(ctx, pageWait(levelsReadWait))
		defer cancel()
		r, err := s.levelsRepo(rctx, repo, s.readRepoID(rctx, repo))
		if err != nil && !errors.Is(err, settings.ErrRepoIDUnknown) {
			return repoFilesView{Unread: "the settings couldn't be read. Reload to try again"}
		}
		if err == nil {
			sc, err := db.ReadChain(rctx, r)
			if err != nil {
				return repoFilesView{Unread: "the settings couldn't be read. Reload to try again"}
			}
			chain = sc.Chain()
		}
	}
	eff, err := levels.Resolve(chain, server)
	if err != nil {
		return repoFilesView{Unread: "the settings can't be used. Fix them on the Rules page"}
	}
	// The server's file is the base; the levels below it win kind by kind.
	if m, ok := eff.Get(levels.RepoFiles).Value.(map[string]string); ok {
		for k, x := range m {
			v.Levels[k] = x
		}
	}
	// The server's own value is a level too, named last (it is the base).
	own := []*levels.Level{chain.Org, chain.Project, chain.Repo, {Ref: levels.Ref{Kind: levels.Server}, Settings: map[levels.Setting]levels.Entry{
		levels.RepoFiles: {Value: s.Settings.Base.RepoFilesInForce()}}}}
	for kind, lvl := range v.Levels {
		if config.CleanRepoFile(lvl) != config.RepoFileRequired {
			continue
		}
		for _, l := range own {
			if l == nil {
				continue
			}
			if m, ok := l.Settings[levels.RepoFiles].Value.(map[string]string); ok && m[kind] == config.RepoFileRequired {
				v.By[kind] = levelWords(l.Ref)
				break
			}
		}
	}
	return v
}

// level is kind's level: recommended when none is set, and anything that
// isn't one of the three counts as required (fail closed).
func (v *repoFilesView) level(kind string) string {
	if l, ok := v.Levels[kind]; ok {
		return config.CleanRepoFile(l)
	}
	return config.RepoFileRecommended
}

// text is the step's detail for the row, and whether nothing is missing and
// everything could be checked (the step is then done).
func (v *repoFilesView) text(row setupcheck.Row) (string, bool) {
	if v == nil || row.Files == nil {
		return row.Detail, false
	}
	if v.Unread != "" {
		return strings.Join(append(slices.Clone(v.Refused), "Can't check: "+v.Unread+"."), " "), false
	}
	var required, recommended, vendor, whys []string
	for _, f := range row.Files.Kinds {
		lvl := v.level(f.Kind)
		if lvl == config.RepoFileOff {
			continue
		}
		switch f.Status {
		case setupcheck.FileMissing:
			label := repoFileLabelOf(f.Kind)
			if lvl == config.RepoFileRequired {
				by := v.By[f.Kind]
				if by == "" {
					by = "this repository's settings"
				}
				required = append(required, fmt.Sprintf("%s is required by %s.", label, by))
			}
			if f.Kind == "agents" && len(f.Vendor) > 0 {
				vendor = append(vendor, fmt.Sprintf("Only some agents read %s. Add AGENTS.md so every agent reads the same.", strings.Join(f.Vendor, ", ")))
			} else if lvl == config.RepoFileRecommended {
				recommended = append(recommended, label)
			}
		case setupcheck.FilePresent:
		default:
			why := f.Why
			if why == "" {
				why = "Mergepace couldn't read " + repoFileLabelOf(f.Kind) + " yet"
			}
			if !slices.Contains(whys, why) {
				whys = append(whys, why)
			}
		}
	}
	var out []string
	out = append(out, v.Refused...)
	out = append(out, required...)
	out = append(out, vendor...)
	if n := len(recommended); n > 0 {
		out = append(out, fmt.Sprintf("%s missing: %s.", plural(n, "recommended file", "recommended files"), strings.Join(recommended, ", ")))
	}
	if len(whys) > 0 {
		out = append(out, "Can't check: "+strings.Join(whys, "; ")+".")
	}
	if len(out) == 0 {
		return "✓ All the files agents and people rely on are here.", true
	}
	return strings.Join(out, " "), false
}

// repoFilesRowIn says rows has the Repository files row.
func repoFilesRowIn(rows []setupcheck.Row) bool {
	return slices.ContainsFunc(rows, func(r setupcheck.Row) bool { return r.Key == setupcheck.KeyRepoFiles })
}

// SetupRepoFiles is the checker's files check (setupcheck.Runner.RepoFiles)
// for the git host adapter host and the launcher kinds' specs. The tree is
// the one Mergepace already keeps (none kept: can't check). gitignore reads
// the root .gitignore with the ETag of the last read, once per round (nil:
// can't check). ciRan says from the runs kept whether a push to branch, the
// default branch, started CI since a time (nil: can't check); while the
// default branch isn't known from the board Mergepace keeps, it isn't asked
// and the answer is can't check, rather than counting another branch.
func (s *Server) SetupRepoFiles(host integration.Spec, kinds []integration.Spec, gitignore func(ctx context.Context, repo, etag string) (setupcheck.GitignoreRead, error), ciRan func(ctx context.Context, repo, branch string, since time.Time) (ran, known bool)) func(ctx context.Context, repo string, round uint64) []repofiles.Result {
	rd := new(setupcheck.RepoFilesReader)
	s.repoFilesVendor = setupcheck.VendorFiles(kinds)
	return func(ctx context.Context, repo string, round uint64) []repofiles.Result {
		in := setupcheck.RepoFilesInput{
			Repo: repo, Round: round, Now: s.Now, Gitignore: gitignore,
			Tree: func(_ context.Context, repo string) (*codehost.Tree, bool) { return s.trees().Cached(repo) },
			Host: host, Kinds: kinds,
		}
		if ciRan != nil {
			in.CIRan = func(ctx context.Context, repo string, since time.Time) (bool, bool) {
				if s.Router == nil {
					return false, false
				}
				st, err := s.Router.Status(ctx, repo)
				if err != nil || st.DefaultBranch == "" {
					return false, false
				}
				return ciRan(ctx, repo, st.DefaultBranch, since)
			}
		}
		res := rd.RepoFiles(ctx, in)
		// A finding is an event: required files that are missing get the task
		// now, without a click (repofilestask.go).
		s.autoRepoFilesTask(ctx, repo, res)
		return res
	}
}
