package web

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/pathsuggest"
)

// Saved merges (#6195, part of #6186): each merge Mergepace sees (the
// pull_request closed and merged delivery, and Mergepace's own merges)
// keeps that pull request's changed files in the database, so the
// co-change list behind suggested files (pathsuggest.CoChanged) is built
// from saved facts: no read of the code host for it and no timer. The
// files come from the read the merge decision already made at the merged
// head (PullFilesAt, which the GitHub client keeps per head); only when
// that answer isn't kept is it read once, under its own caller name
// (mergedFilesCaller) in Report › GitHub calls. A merge already saved is
// never read again, and neither is one older than the newest 200 saved.

// MergedFileStore keeps each repository's merges and the files each
// changed (store.DB: the newest 200 per repository, one row per merge).
type MergedFileStore interface {
	// SaveMergedFiles keeps the files pull request pull of repo changed;
	// a merge already saved stays as it is.
	SaveMergedFiles(ctx context.Context, repo string, pull int, mergedAt time.Time, files []string) error
	// HasMergedFiles says whether pull's merge is saved.
	HasMergedFiles(ctx context.Context, repo string, pull int) (bool, error)
	// WouldKeepMerged says whether a merge of pull at mergedAt would stay
	// saved (false when the newest 200 are all newer): older ones are
	// never read.
	WouldKeepMerged(ctx context.Context, repo string, pull int, mergedAt time.Time) (bool, error)
	// MergedFiles is repo's saved merges, newest first, as the co-change
	// list reads them.
	MergedFiles(ctx context.Context, repo string) ([]pathsuggest.Merge, error)
}

// mergedFilesCaller names the read of a merge's files when the GitHub
// client hadn't kept it, in Report › GitHub calls.
const mergedFilesCaller = "merged files"

// mergedFilesWait bounds one merge's read and save.
const mergedFilesWait = 30 * time.Second

// noteMerged saves the changed files of the pull request a closed and
// merged pull_request delivery reports, in the background (saveMerged).
// Any merge counts, a fork's too: the files changed together all the same.
func (s *Server) noteMerged(event string, p *webhookPayload) {
	pr := p.PullRequest
	if event != "pull_request" || p.Action != "closed" || pr == nil || !pr.Merged {
		return
	}
	at := s.Now()
	var text string
	if json.Unmarshal(pr.ClosedAt, &text) == nil {
		if t, err := time.Parse(time.RFC3339, text); err == nil {
			at = t
		}
	}
	s.saveMerged(repoName(p.Repository), pr.Number, pr.Head.SHA, at)
}

// saveMerged keeps the files pull request pull of repo changed at head,
// merged at mergedAt, unless that merge is saved already. It runs in the
// background (goBackground) and only logs what fails: the co-change list
// then has one merge fewer, and suggested files are only a first guess.
func (s *Server) saveMerged(repo string, pull int, head string, mergedAt time.Time) {
	st := s.MergedFiles
	if st == nil || s.GitHub == nil || repo == "" || pull <= 0 || head == "" {
		return
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return
	}
	s.goBackground("merged files", func() {
		ctx, cancel := context.WithTimeout(integration.WithPriority(integration.WithCaller(context.Background(), mergedFilesCaller), integration.Background), mergedFilesWait)
		defer cancel()
		if has, err := st.HasMergedFiles(ctx, repo, pull); err != nil || has {
			if err != nil {
				s.Log.Warn("couldn't check whether a merge's files are saved", "repo", repo, "pr", pull, "err", err)
			}
			return
		}
		if keep, err := st.WouldKeepMerged(ctx, repo, pull, mergedAt); err != nil || !keep {
			if err != nil {
				s.Log.Warn("couldn't check whether a merge would be kept", "repo", repo, "pr", pull, "err", err)
			}
			return
		}
		var files []string
		var err error
		if sourceElsewhere(s.Router, repo) != nil {
			files, _, err = pullReads(s, repo).PullFileList(ctx, owner, name, pull)
		} else {
			files, err = s.GitHub.PullFilesAt(ctx, owner, name, pull, head)
		}
		if err != nil {
			s.Log.Warn("couldn't read a merged pull request's files", "repo", repo, "pr", pull, "err", err)
			return
		}
		if len(files) > pathsuggest.MaxMergeFiles {
			files = files[:pathsuggest.MaxMergeFiles]
		}
		if err := st.SaveMergedFiles(ctx, repo, pull, mergedAt, files); err != nil {
			s.Log.Warn("couldn't save a merged pull request's files", "repo", repo, "pr", pull, "err", err)
		}
	})
}
