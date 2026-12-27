package web

import (
	"strconv"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// pullSource is a route.Source that only lists open pull requests.
type pullSource struct {
	mu    sync.Mutex
	pulls []github.PullRequest
	err   error
}

// openPull is an open pull request listed with head sha, opened n minutes
// after a fixed time (so a higher n is newer).
func openPull(number int, sha string, n int) github.PullRequest {
	var p github.PullRequest
	p.Number, p.Title, p.State = number, "Change "+strconv.Itoa(number), "open"
	p.CreatedAt = time.Date(2026, 11, 1, 0, n, 0, 0, time.UTC)
	p.Head.SHA = sha
	return p
}
