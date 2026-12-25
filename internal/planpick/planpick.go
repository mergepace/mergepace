// Package planpick keeps a plan picked on the website through sign-in
// (#1068; design docs/design/visitors/README.md, "Signing in, coming from
// the website"). A website links to /login?plan=<key>. Only a key the
// server's plan provider lists (plans.Chooser) is kept, with the
// provider's own label; anything else is ignored and never shown. The key
// is kept in a cookie of the browser for an hour (Value, Read), so it
// survives any sign-in's round trip through the code host, and Settings ›
// Plan opens with that plan first and forgets it there.
//
// Nothing here starts, changes or pays for a plan: only the plan's own
// button, pressed by an admin of the organization, opens the provider's
// checkout.
package planpick

import (
	"encoding/base64"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/plaintext"
)

const (
	// TTL is how long a plan picked on the website is kept.
	TTL = time.Hour
	// KeyMax caps a plan key read from the address.
	KeyMax = 100
	// LabelMax caps a plan's button words from the provider.
	LabelMax = 60
	// Next is where sign-in goes when the website names a plan and no
	// other page.
	Next = "/settings#plan"
)

// Offered is the plans provider sells that pages may offer: each with a
// key and a label that is one short plain line (button text). Nil when
// provider lists no plans.
func Offered(provider plans.Provider) []plans.Choice {
	ch, ok := provider.(plans.Chooser)
	if !ok {
		return nil
	}
	var out []plans.Choice
	for _, c := range ch.Choices() {
		if c.Key == "" || c.Label == "" || len(c.Label) > LabelMax || !plaintext.Label(c.Label) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// Find is the plan provider offers under key, if it offers one.
func Find(provider plans.Provider, key string) (plans.Choice, bool) {
	if provider == nil || key == "" || len(key) > KeyMax {
		return plans.Choice{}, false
	}
	for _, c := range Offered(provider) {
		if c.Key == key {
			return c, true
		}
	}
	return plans.Choice{}, false
}

// CookieName is the kept plan's cookie: __Host- where it is Secure.
func CookieName(secure bool) string {
	if secure {
		return "__Host-mp_plan"
	}
	return "mp_plan"
}

// Value is the cookie value keeping key, picked at.
func Value(key string, at time.Time) string {
	return base64.RawURLEncoding.EncodeToString([]byte(key)) + "." + strconv.FormatInt(at.Unix(), 10)
}

// Read is the plan a cookie value keeps, if it was picked within TTL of
// now and provider still offers it. Anything else keeps nothing.
func Read(provider plans.Provider, value string, now time.Time) (plans.Choice, bool) {
	enc, at, ok := strings.Cut(value, ".")
	if !ok {
		return plans.Choice{}, false
	}
	key, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		return plans.Choice{}, false
	}
	sec, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		return plans.Choice{}, false
	}
	if age := now.Sub(time.Unix(sec, 0)); age < 0 || age > TTL {
		return plans.Choice{}, false
	}
	return Find(provider, string(key))
}

// SignInLine is what the Sign in page says about the plan picked.
func SignInLine(label string) string {
	return "You picked " + label + ". Signing in changes no plan: nothing is charged until you confirm it on Settings › Plan."
}

// RowNote is what a Settings › Plan row offering the picked plan says:
// nothing is charged until an admin of org confirms, and who can.
func RowNote(label, org string) string {
	return "You picked " + label + " on the website. Nothing is charged until an admin of " + org +
		" confirms it with its button. Only an admin of " + org + " can change its plan: if that isn't you, ask one of them."
}

// First moves the item whose key is picked to the front of items, keeping
// the others' order, and says whether items had it.
func First[T any](items []T, key func(T) string, picked string) bool {
	for j, it := range items {
		if key(it) != picked {
			continue
		}
		copy(items[1:j+1], items[:j])
		items[0] = it
		return true
	}
	return false
}
