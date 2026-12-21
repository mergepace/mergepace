package web

import (
	"strings"
	"time"
)

// A repository's Report belongs to the repository, not to its name (#104):
// after a rename a new repository can take the old name, and it has a new
// ID. Reads in memory carry the ID they were read for (job.rid), and the
// row the server copies share is kept under the name and ID together.
// Only an ID this copy already keeps is used (never a read of the git
// host), so a page never waits for one; when it isn't known the name
// alone counts, as before.

// reportRepoID is repo's ID as kept in memory, or "" when not known.
func (s *Server) reportRepoID(repo string) string {
	if s.RepoIDs == nil {
		return ""
	}
	id, err := s.RepoIDs.Cached(repo)
	if err != nil {
		return ""
	}
	return id
}

// sameRepoRead says whether j is a read of repo with ID rid: the same name,
// and the same ID unless one of them isn't known.
func sameRepoRead(j *job, repo, rid string) bool {
	if !strings.EqualFold(j.Repo, repo) {
		return false
	}
	return j.rid == "" || rid == "" || j.rid == rid
}

// reportOutdated says whether j's report ended before its period began: a
// report of the last n days that ends earlier than n days ago is never the
// current one (a saved read of another repository or a very old one), so
// it is read again. A report with no end time is left alone.
func reportOutdated(j *job, n int, now time.Time) bool {
	return j.Report != nil && !j.Report.To.IsZero() && j.Report.To.Before(now.Add(-time.Duration(n)*24*time.Hour))
}

// sharedRepoKey is the name the shared row is kept under: the repository
// and its ID when known.
func sharedRepoKey(repo, rid string) string {
	if rid == "" {
		return repo
	}
	return repo + "#" + rid
}

// splitSharedRepoKey is sharedRepoKey the other way.
func splitSharedRepoKey(key string) (repo, rid string) {
	repo, rid, _ = strings.Cut(key, "#")
	return repo, rid
}
