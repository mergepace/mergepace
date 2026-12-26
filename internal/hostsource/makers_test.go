package hostsource

import (
	"context"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// unsure is a host that can't tell everyone who made a change.
type unsure struct{ *forge }

func (unsure) Makers(context.Context, string, int) ([]codehost.Account, error) {
	return []codehost.Account{{ID: "71", Login: "ana"}}, codehost.ErrMakersUnknown
}

// Who built a change is told on both hosts by the sign-ins people linked, and
// never by a number that is the same on both.
func TestWhoBuiltAChange(t *testing.T) {
	t.Parallel()
	s, f, k := newForge(t)
	k.linked = map[string][]string{"1 on forge.example": {"70", "71"}, "71 on forge.example": {"9"}, "3 on forge.example": {"30"}, "71 on other.example": {"71"}}
	f.Put("r-1", codehost.Change{Number: 3, AuthorID: "71", AuthorLogin: "ana", State: codehost.ChangeOpen}, codehost.Files{})
	ctx, r := context.Background(), s.Of("forge.example:acme/apps:web")
	for name, c := range map[string]struct {
		claimed  []int64
		users    []int64
		logins   []string
		unlinked bool
	}{
		"nobody claimed it":      {nil, []int64{1}, []string{"ana"}, false},
		"someone else did":       {[]int64{3}, []int64{3, 1}, []string{"ana", "login-30"}, false},
		"its opener did":         {[]int64{1}, []int64{1, 1}, []string{"ana", "login-70"}, false},
		"someone without a link": {[]int64{8}, []int64{8, 1}, []string{"ana"}, true},
	} {
		got, err := r.BuiltBy(ctx, 3, c.claimed)
		if err != nil || !slices.Equal(got.Users, c.users) || !slices.Equal(got.Logins, c.logins) || got.Unlinked != c.unlinked || got.Unknown {
			t.Errorf("%s: %+v, %v; want %+v", name, got, err, c)
		}
	}
	s.Hosts["forge.example"] = unsure{f}
	if got, err := r.BuiltBy(ctx, 3, nil); err != nil || !got.Unknown || !slices.Equal(got.Logins, []string{"ana"}) {
		t.Errorf("when not everyone is told: %+v, %v", got, err)
	}
	k.away = true
	if _, err := r.BuiltBy(ctx, 3, []int64{1}); err == nil {
		t.Error("it answers when the links can't be read")
	}
}
