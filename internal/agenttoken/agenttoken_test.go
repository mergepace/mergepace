package agenttoken

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

const key = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

func TestMakeAndCheck(t *testing.T) {
	s, err := NewSigner(key)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	tok, c, err := s.Make("acme/app", "octo", now)
	if err != nil || !strings.HasPrefix(tok, Prefix) {
		t.Fatalf("make: %q %v", tok, err)
	}
	got, err := s.Check(tok, now.Add(time.Hour))
	if err != nil || !reflect.DeepEqual(got, c) || got.Repo != "acme/app" || got.By != "octo" {
		t.Fatalf("check: %+v %v", got, err)
	}
	if _, err := s.Check(tok, now.Add(Lifetime)); !errors.Is(err, ErrExpired) {
		t.Fatalf("after its lifetime: %v, want ErrExpired", err)
	}
	other, _ := NewSigner(strings.Repeat("a1b2", 16))
	if _, err := other.Check(tok, now); !errors.Is(err, ErrSignature) {
		t.Fatalf("another key: %v, want ErrSignature", err)
	}
}

func TestTamperedTokensFail(t *testing.T) {
	s, _ := NewSigner(key)
	now := time.Now()
	tok, _, _ := s.Make("acme/app", "octo", now)
	payload, sig, _ := strings.Cut(strings.TrimPrefix(tok, Prefix), ".")
	forged, _ := base64.RawURLEncoding.DecodeString(payload)
	other := base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(forged), "acme/app", "acme/xyz", 1)))
	for name, bad := range map[string]string{
		"other repository":  Prefix + other + "." + sig,
		"changed signature": Prefix + payload + "." + strings.Repeat("A", len(sig)),
		"no signature":      Prefix + payload,
		"no prefix":         payload + "." + sig,
		"empty":             "",
		"huge":              Prefix + strings.Repeat("a", 2000) + "." + sig,
	} {
		if _, err := s.Check(bad, now); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestKeyMustBeLongEnough(t *testing.T) {
	for _, k := range []string{"", "short", strings.Repeat("ab", 15), strings.Repeat(" ", 32), strings.Repeat("0", 64)} {
		if _, err := NewSigner(k); err == nil {
			t.Errorf("accepted key %q", k)
		}
	}
	for _, k := range []string{"correct horse battery staple 2026!", strings.Repeat("a1", 16), key} {
		if _, err := NewSigner(k); err != nil {
			t.Errorf("key %q refused: %v", k, err)
		}
	}
}

func TestParseKeyAndDeriveKey(t *testing.T) {
	root, err := ParseKey(key)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := hex.DecodeString(key); !bytes.Equal(root, want) {
		t.Fatalf("hex key gave %x, want its decoded bytes", root)
	}
	text := "a passphrase that is long enough to use"
	if r, err := ParseKey(text); err != nil || string(r) != text {
		t.Fatalf("text key: %q %v", r, err)
	}
	for _, bad := range []string{"", "short", strings.Repeat("a", 64), strings.Repeat("0", 64)} {
		if _, err := ParseKey(bad); err == nil {
			t.Errorf("ParseKey(%q) accepted", bad)
		}
	}
	// NewSigner signs with ParseKey's bytes through DeriveKey.
	s, _ := NewSigner(key)
	if !bytes.Equal(s.key, DeriveKey(root, "mergepace agent tokens v1")) {
		t.Fatal("NewSigner doesn't use ParseKey and DeriveKey")
	}
	if bytes.Equal(DeriveKey(root, "a"), DeriveKey(root, "b")) {
		t.Fatal("two purposes gave the same key")
	}
}

// A token carries its maker's account ID; one made without it reads as 0.
func TestMakeByCarriesAccountID(t *testing.T) {
	s, _ := NewSigner(key)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	tok, c, err := s.MakeBy("acme/app", "octo", 42, now)
	if err != nil || c.ID != 42 {
		t.Fatalf("make: %+v %v", c, err)
	}
	got, err := s.Check(tok, now)
	if err != nil || got.ID != 42 || got.By != "octo" {
		t.Fatalf("check: %+v %v", got, err)
	}
	old, _, _ := s.Make("acme/app", "octo", now)
	if got, err := s.Check(old, now); err != nil || got.ID != 0 {
		t.Fatalf("token without an ID: %+v %v", got, err)
	}
}

// Messages people see send them to the repository's Agents tab, not the
// old Add agents page or the Agents tab (its old name, #4053).
func TestErrorsNameTeamTab(t *testing.T) {
	t.Parallel()

	for _, err := range []error{ErrNoRepoID, ErrOtherRepo} {
		if msg := err.Error(); strings.Contains(msg, "Add agents") || strings.Contains(msg, "Agents tab") || !strings.Contains(msg, "the repository's Agents tab") {
			t.Errorf("%q: want the repository's Agents tab", msg)
		}
	}
}

// The planner role (launch design, "Launchers serve several roles"): a
// worker key, its start keys and a CI start key may carry it, and are
// read back; unknown roles are still refused.
func TestPlannerRoleKeys(t *testing.T) {
	t.Parallel()

	s, _ := NewSigner(key)
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	for _, r := range []string{RoleBuilder, RoleReviewer, RolePlanner} {
		if !ValidRole(r) {
			t.Errorf("%s isn't a valid role", r)
		}
	}
	for _, r := range []string{"", "Planner", "planners", "admin"} {
		if ValidRole(r) {
			t.Errorf("%q is a valid role", r)
		}
		if _, _, err := s.MakeWorker([]string{"acme/app"}, r, "octo", 1, now); !errors.Is(err, ErrWorkerKey) {
			t.Errorf("worker key with role %q: %v", r, err)
		}
	}
	_, w, err := s.MakeWorker([]string{"acme/app"}, RolePlanner, "octo", 1, now)
	if err != nil {
		t.Fatal(err)
	}
	stok, _, err := s.MakeStart(w, "acme/app", "s-0000abcd", now)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Check(stok, now); err != nil || got.Kind != KindStart || got.Role != RolePlanner {
		t.Fatalf("a planner's start key: %+v %v", got, err)
	}
	r := Repo{Name: "acme/app", Host: "github.com", ID: "4242"}
	ctok, _, err := s.MakeCIStart(r, "l-1", "s-0000abce", RolePlanner, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.Check(ctok, now); err != nil || got.Role != RolePlanner {
		t.Fatalf("a planner's CI start key: %+v %v", got, err)
	}
	if _, _, err := s.MakeCIStart(r, "l-1", "s-0000abcf", "admin", "", now); !errors.Is(err, ErrCIStart) {
		t.Fatalf("a CI start key with an unknown role: %v", err)
	}
}

// The improver, QA tester and security reviewer roles (launch design,
// "More roles, started by Mergepace"; #5348): a worker key, its start keys
// and a CI start key may carry them, and are read back; the roles not
// built yet are still refused.
func TestImproverRoleKeys(t *testing.T) {
	t.Parallel()

	s, _ := NewSigner(key)
	now := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	for _, r := range []string{"Improver", "improvers", "QA", "Security", "Triage", "triager"} {
		if ValidRole(r) {
			t.Errorf("%q is a valid role", r)
		}
		if _, _, err := s.MakeWorker([]string{"acme/app"}, r, "octo", 1, now); !errors.Is(err, ErrWorkerKey) {
			t.Errorf("worker key with role %q: %v", r, err)
		}
	}
	repo := Repo{Name: "acme/app", Host: "github.com", ID: "4242"}
	for i, role := range []string{RoleImprover, RoleQA, RoleSecurity, RoleTriage} {
		if !ValidRole(role) {
			t.Fatalf("%s isn't a valid role", role)
		}
		_, w, err := s.MakeWorker([]string{"acme/app"}, role, "octo", 1, now)
		if err != nil {
			t.Fatal(err)
		}
		stok, _, err := s.MakeStart(w, "acme/app", fmt.Sprintf("s-0000abc%d", i), now)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.Check(stok, now); err != nil || got.Kind != KindStart || got.Role != role {
			t.Fatalf("a %s's start key: %+v %v", role, got, err)
		}
		ctok, _, err := s.MakeCIStart(repo, "l-1", fmt.Sprintf("s-0000abd%d", i), role, "", now)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := s.Check(ctok, now); err != nil || got.Role != role {
			t.Fatalf("a %s's CI start key: %+v %v", role, got, err)
		}
	}
	if _, _, err := s.MakeCIStart(repo, "l-1", "s-0000abcf", "Triage", "", now); !errors.Is(err, ErrCIStart) {
		t.Fatalf("a CI start key with a role that isn't one: %v", err)
	}
}

// Rotating MERGEPACE_TOKEN_KEY (#3287; docs/design/trust, "Rotating server
// secrets"): keys made with the old key A pass on a server with current B
// and old A, with every other check unchanged, and fail once A is removed.
// New keys are always made with B.
func TestOldKeyDuringRotation(t *testing.T) {
	t.Parallel()
	const keyA, keyB = key, "ffeeddccbbaa99887766554433221100ffeeddccbbaa99887766554433221100"
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	a, _ := NewSigner(keyA)
	rotating, err := NewSignerWithOld(keyB, keyA)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := NewSigner(keyB)
	r := Repo{Name: "acme/app", Host: "github.com", ID: "42"}

	access, ac, _ := a.MakeFor(r, "octo", 7, false, now)
	worker, wc, _ := a.MakeWorkerFor([]Repo{r}, RoleBuilder, "octo", 7, now)
	start, _, _ := a.MakeStart(wc, "acme/app", "s-1", now)
	for name, tok := range map[string]string{"access key": access, "worker key": worker, "start key": start} {
		if _, err := rotating.Check(tok, now.Add(time.Minute)); err != nil {
			t.Errorf("%s made with the old key, during the rotation: %v", name, err)
		}
		if _, err := b.Check(tok, now.Add(time.Minute)); !errors.Is(err, ErrSignature) {
			t.Errorf("%s made with the old key, after it was removed: %v, want ErrSignature", name, err)
		}
	}

	// New keys are made with B only.
	fresh, _, _ := rotating.MakeFor(r, "octo", 7, false, now)
	if _, err := b.Check(fresh, now); err != nil {
		t.Fatalf("a new key isn't made with the current key: %v", err)
	}
	if _, err := a.Check(fresh, now); !errors.Is(err, ErrSignature) {
		t.Fatalf("a new key passes the old key alone: %v", err)
	}

	// Nothing gets looser under the old key: expired, cancelled and
	// wrong-repository keys are still refused, under either key.
	freshC, _ := b.Check(fresh, now)
	for _, k := range []struct {
		name string
		tok  string
		c    Claims
	}{{"old key", access, ac}, {"current key", fresh, freshC}} {
		if _, err := rotating.Check(k.tok, now.Add(Lifetime)); !errors.Is(err, ErrExpired) {
			t.Errorf("%s: expired: %v, want ErrExpired", k.name, err)
		}
		reg := &Registry{}
		if err := reg.Add(k.c, now); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.CheckFor(rotating, k.tok, "acme/app", "github.com", "42", now); err != nil {
			t.Errorf("%s: its own repository: %v", k.name, err)
		}
		if _, err := reg.CheckFor(rotating, k.tok, "acme/other", "github.com", "43", now); !errors.Is(err, ErrOtherRepo) {
			t.Errorf("%s: another repository: %v, want ErrOtherRepo", k.name, err)
		}
		if _, err := reg.CheckFor(rotating, k.tok, "acme/app", "github.com", "99", now); !errors.Is(err, ErrReplaced) {
			t.Errorf("%s: a replaced repository: %v, want ErrReplaced", k.name, err)
		}
		if _, err := reg.Cancel(k.c.Nonce, "admin", now); err != nil {
			t.Fatal(err)
		}
		if _, err := reg.CheckFor(rotating, k.tok, "acme/app", "github.com", "42", now); !errors.Is(err, ErrCancelled) {
			t.Errorf("%s: cancelled: %v, want ErrCancelled", k.name, err)
		}
	}
	if _, err := rotating.Check(start, now.Add(StartLifetime)); !errors.Is(err, ErrExpired) {
		t.Errorf("an old start key after its lifetime: %v, want ErrExpired", err)
	}

	// A key made with neither, or tampered with, is still refused.
	c, _ := NewSigner(strings.Repeat("a1b2", 16))
	other, _, _ := c.MakeFor(r, "octo", 7, false, now)
	if _, err := rotating.Check(other, now); !errors.Is(err, ErrSignature) {
		t.Errorf("a key made with a third key: %v, want ErrSignature", err)
	}
	payload, sig, _ := strings.Cut(strings.TrimPrefix(access, Prefix), ".")
	body, _ := base64.RawURLEncoding.DecodeString(payload)
	forged := base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(body), "acme/app", "acme/xyz", 1)))
	if _, err := rotating.Check(Prefix+forged+"."+sig, now); !errors.Is(err, ErrSignature) {
		t.Errorf("an old key with a changed repository: %v, want ErrSignature", err)
	}
}

func TestNewSignerWithOld(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	plain, _ := NewSigner(key)
	// No old key, or the same one: exactly NewSigner.
	for _, old := range []string{"", key} {
		s, err := NewSignerWithOld(key, old)
		if err != nil || s.old != nil || !bytes.Equal(s.key, plain.key) {
			t.Fatalf("old %q: %+v %v, want the same as NewSigner", old, s, err)
		}
	}
	// A bad current key is refused as before; a bad old key is refused
	// with an error that names it and never contains it.
	if _, err := NewSignerWithOld("short", key); err == nil {
		t.Fatal("a short current key was accepted")
	}
	for _, bad := range []string{"short-old-secret", strings.Repeat("z", 40)} {
		s, err := NewSignerWithOld(key, bad)
		if !errors.Is(err, ErrOldKey) || s != nil {
			t.Fatalf("old %q: %v, want ErrOldKey", bad, err)
		}
		if strings.Contains(err.Error(), bad) || !strings.Contains(err.Error(), "MERGEPACE_TOKEN_KEY_OLD") {
			t.Fatalf("error %q contains the key or doesn't name the setting", err)
		}
	}
	// A hex old key is decoded like the current one.
	s, _ := NewSignerWithOld(strings.Repeat("a1b2", 16), key)
	tok, _, _ := plain.Make("acme/app", "octo", now)
	if _, err := s.Check(tok, now); err != nil {
		t.Fatalf("hex old key: %v", err)
	}
}

func TestRepoOf(t *testing.T) {
	t.Parallel()
	s, _ := NewSigner(key)
	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	access, _, _ := s.Make("acme/app", "octo", now)
	worker, wc, _ := s.MakeWorker([]string{"acme/app", "acme/web"}, RoleBuilder, "octo", 1, now)
	start, _, _ := s.MakeStart(wc, "acme/web", "s-7f3c01a9b2", now)
	expired, _, _ := s.Make("acme/old", "octo", now.Add(-2*Lifetime))
	payload, sig, _ := strings.Cut(strings.TrimPrefix(access, Prefix), ".")
	body, _ := base64.RawURLEncoding.DecodeString(payload)
	other := base64.RawURLEncoding.EncodeToString([]byte(strings.Replace(string(body), "acme/app", "other/app", 1)))
	noRepo := base64.RawURLEncoding.EncodeToString([]byte(`{"r":"acme"}`))
	for _, c := range []struct {
		name, tok, want string
		ok              bool
	}{
		{"access key", access, "acme/app", true},
		{"access key with spaces around", "  " + access + "\n", "acme/app", true},
		{"start key", start, "acme/web", true},
		// Read, not checked: the server refuses these on every call.
		{"bad signature", Prefix + other + "." + sig, "other/app", true},
		{"no signature", Prefix + payload + ".", "acme/app", true},
		{"expired", expired, "acme/old", true},
		{"worker key (several repositories)", worker, "", false},
		{"shared token", "s3cret-shared-token-for-the-server", "", false},
		{"no prefix", payload + "." + sig, "", false},
		{"no dot", Prefix + payload, "", false},
		{"not base64", Prefix + "!!!." + sig, "", false},
		{"not JSON", Prefix + base64.RawURLEncoding.EncodeToString([]byte("garbage")) + "." + sig, "", false},
		{"not owner/name", Prefix + noRepo + "." + sig, "", false},
		{"huge", Prefix + strings.Repeat("a", 9000) + "." + sig, "", false},
		{"empty", "", "", false},
	} {
		got, ok := RepoOf(c.tok)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: RepoOf = %q, %v; want %q, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}
