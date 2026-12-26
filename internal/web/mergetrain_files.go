package web

import (
	"context"
	"strconv"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/mergequeue"
)

const (
	// trainFilesMax is how many pull requests' changed files a copy keeps
	// for trains, trainFilesPerRepo how many of them one repository may
	// hold: bounded, so many repositories never grow it.
	trainFilesMax     = 2000
	trainFilesPerRepo = 200
	// trainFilesKept is the longest list kept for one pull request; a
	// longer one is read again next time (it names the whole train anyway
	// until then).
	trainFilesKept = keptFactsFiles
)

// trainFilesKey is "repo#pr@head": a pull request's changed files only
// change with its head, so the key never goes stale.
func trainFilesKey(repo string, pr int, head string) string {
	return repo + "#" + strconv.Itoa(pr) + "@" + head
}

// trainFillFiles sets each ready pull request's Files to the paths it
// changes, so a pull request the train leaves for a conflict is told which
// one pull request it clashes with (mergequeue.Train.Build). The paths of
// a pull request at one head are read once and kept (trainState.files), so
// each build reads only the pull requests with a new head. A list that
// can't be read, or that the host cut short (TooMany), stays empty and is
// read again next build: the start text then names the whole train.
func (s *Server) trainFillFiles(ctx context.Context, h codehost.Host, repo, repoID string, ready []mergequeue.Ready) {
	for i := range ready {
		ready[i].Files = trainPullFiles(ctx, s.train(), h, repo, repoID, ready[i].Number, ready[i].Head)
	}
}

// trainPullFiles are the paths pull request pr changes at head, read from
// h once per head and kept in st.files; nil when they can't be read or the
// host cut the list short (TooMany).
func trainPullFiles(ctx context.Context, st *trainState, h codehost.Host, repo, repoID string, pr int, head string) []string {
	key := ""
	if head != "" {
		key = trainFilesKey(repo, pr, head)
		if paths, ok := st.files.Get(key); ok {
			return paths
		}
	}
	f, err := h.ChangeFiles(ctx, repoID, pr)
	if err != nil || f.TooMany {
		return nil
	}
	if key != "" && len(f.Paths) <= trainFilesKept {
		st.files.Put(key, f.Paths)
	}
	return f.Paths
}
