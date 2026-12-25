package askwho

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/store"
)

// host is a server whose organization has the model keys keys and hosted
// checks a month.
type host struct {
	Host
	org    string
	keys   []store.Connection
	hosted int
	told   []bool
}

func (h *host) RepoOrg(context.Context, string) string { return h.org }

func (h *host) ModelKeys(context.Context, string, string) []store.Connection { return h.keys }

func (h *host) HostedChecks(context.Context, string, int) (int, string) {
	return h.hosted, "no hosted checks"
}

func (h *host) ToldUsedUp(_ context.Context, _ string, hosted bool) { h.told = append(h.told, hosted) }

type named string

func (n named) Ask(context.Context, string, string, string, string) (string, error) {
	return "from " + string(n), nil
}

func (n named) Name(string) string { return string(n) }

// counts are the checks left by what they are counted under; nil: the
// count can't be read.
type counts map[string]int

func (c counts) CountModelCheck(_ context.Context, key string, _ int, _ time.Time) (bool, error) {
	if c == nil {
		return false, errors.New("no database")
	}
	c[key]--
	return c[key] >= 0, nil
}

// Whoever has checks left is asked, in order: the hosted model, the
// organization's own key, then nobody. A count that can't be read asks
// nobody, and each used-up month is told as its own kind.
func TestAskInOrder(t *testing.T) {
	t.Parallel()
	const hostedKey = "hosted:acme"
	ownKey := CountKey(CountModel, "host.example:42", "k1")
	for _, tc := range []struct {
		name   string
		org    string
		hosted int
		left   counts
		want   string // who was asked
		told   int
	}{
		{"hosted model first", "host.example:42", 5, counts{hostedKey: 1, ownKey: 1}, "hosted", 0},
		{"hosted month used up", "host.example:42", 5, counts{ownKey: 1}, "own", 1},
		{"plan without hosted checks", "host.example:42", 0, counts{ownKey: 1}, "own", 0},
		{"both used up", "host.example:42", 5, counts{}, RulesName, 2},
		{"organization not known", "", 0, counts{ownKey: 1}, RulesName, 0},
		{"count can't be read", "host.example:42", 5, nil, RulesName, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := &host{org: tc.org, keys: []store.Connection{{ID: "k1"}}, hosted: tc.hosted}
			c := Chooser{Host: h, Hosted: named("hosted"), Models: named("own"), Now: func() time.Time { return time.Time{} }, Log: slog.New(slog.DiscardHandler)}
			cfg := config.Config{Recovery: config.Recovery{ChecksAMonth: 5}}
			picks, why := c.Picks(context.Background(), "Acme/app", string(recovery.HelperHosted), "", cfg)
			again := maps.Clone(tc.left)
			pick, raw, _ := c.Ask(context.Background(), tc.left, "Acme/app", picks, why, "system", "user")
			if got := PickName(pick); got != tc.want {
				t.Fatalf("asked %q, want %q", got, tc.want)
			}
			if (raw == "") != (tc.want == RulesName) {
				t.Fatalf("answer %q from %q", raw, tc.want)
			}
			if len(h.told) != tc.told {
				t.Fatalf("told %v, want %d", h.told, tc.told)
			}
			// In one call, the same model answers, and nobody is "".
			cfg.Recovery.Helper = string(recovery.HelperHosted)
			by, raw := c.AskInForce(context.Background(), again, "Acme/app", cfg, "system", "user")
			if want := strings.TrimSuffix(tc.want, RulesName); by != want || (raw == "") != (want == "") {
				t.Fatalf("in force: %q by %q, want by %q", raw, by, want)
			}
		})
	}
}
