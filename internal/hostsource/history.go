package hostsource

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/safe"
)

const (
	// bornFor is how long a repository's creation time is trusted for its path:
	// after it, another repository could have taken the path.
	bornFor = 10 * time.Minute
	// bornAgain is when it is read again while it still counts, so a page that
	// stays open doesn't lose its history for a moment.
	bornAgain = 8 * time.Minute
	bornWait  = time.Minute // the most one read of it takes
)

// born is when a repository was created, as its host said at at.
type born struct{ created, at time.Time }

func (r *Repo) key() string { return r.host + ":" + strings.ToLower(r.path) }

// HistorySince is the earliest time a saved event can be this repository's own:
// when it was created. It never waits: known is false until that has been read,
// which this starts. A zero time with known: the host doesn't say.
func (r *Repo) HistorySince() (since time.Time, known bool) {
	b, ok := r.s.born.Get(r.key())
	age := r.s.now().Sub(b.at)
	if !ok || age >= bornAgain {
		key := r.key()
		if _, busy := r.s.bornReads.LoadOrStore(key, true); !busy {
			safe.Go("when a repository was created", func() {
				defer r.s.bornReads.Delete(key)
				ctx, cancel := context.WithTimeout(context.Background(), bornWait)
				defer cancel()
				_, _ = r.ReadHistorySince(ctx) // the next page asks again
			})
		}
	}
	return b.created, ok && age < bornFor
}

// ReadHistorySince is HistorySince, read from the host now.
func (r *Repo) ReadHistorySince(ctx context.Context) (time.Time, error) {
	got, err := r.About(ctx)
	if err != nil {
		return time.Time{}, err
	}
	r.s.born.Put(r.key(), born{got.Created, r.s.now()})
	return got.Created, nil
}
