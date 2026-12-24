package askwho

import (
	"errors"
	"fmt"
	"net/http"
	"sync"

	"github.com/mergepace/mergepace/internal/integration"
)

// refusedCap bounds how many refusals are remembered.
const refusedCap = 1000

// Refusals remembers which helper refusals were already logged, so a helper
// that is refused on every call logs one error, not one per call. The zero
// value is ready; a nil *Refusals logs every one.
type Refusals struct {
	mu   sync.Mutex
	seen map[string]int // repo, helper and connection -> the status last logged
}

// note reports whether refusal status for key is new: not the one last
// logged. A later answer that works clears it (see clear).
func (r *Refusals) note(key string, status int) bool {
	if r == nil {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen[key] == status {
		return false
	}
	if r.seen == nil || len(r.seen) >= refusedCap {
		r.seen = map[string]int{}
	}
	r.seen[key] = status
	return true
}

// clear forgets key's refusal, after the helper answered.
func (r *Refusals) clear(key string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	delete(r.seen, key)
	r.mu.Unlock()
}

// refusedStatus is the 4xx status (other than 429, which is a wait) that
// err says the helper answered with, 0 for anything else: trying again
// won't fix those, so the feature is broken.
func refusedStatus(err error) int {
	var ie *integration.Error
	if errors.As(err, &ie) && ie.Status >= 400 && ie.Status < 500 && ie.Status != http.StatusTooManyRequests {
		return ie.Status
	}
	return 0
}

// logAskFailed logs why a helper didn't answer: at Error once for each
// refusal that trying again won't fix, at Info otherwise (Mergepace falls
// back to the rules' words).
func (c Chooser) logAskFailed(repo string, p Pick, err error) {
	key := repo + "\x00" + p.Helper + "\x00" + p.Conn
	status := refusedStatus(err)
	if status == 0 {
		c.Refused.clear(key)
		c.Log.Info("recovery: the helper didn't answer; telling with the rules' words", "repo", repo, "err", err)
		return
	}
	if c.Refused.note(key, status) {
		c.Log.Error("recovery: the helper refused the call and trying again won't fix it; telling with the rules' words until its model, key or address is fixed",
			"repo", repo, "helper", p.Helper, "status", fmt.Sprint(status), "err", err)
	}
}
