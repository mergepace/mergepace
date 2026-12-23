package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
)

func legalApp(t *testing.T, cfg config.Config) (*httptest.Server, error) {
	t.Helper()
	app, err := New(&github.Client{BaseURL: "http://127.0.0.1:1"}, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		return nil, err
	}
	app.UIToken = "pw"
	site := serveApp(t, app)
	return site, nil
}

func writeLegal(t *testing.T, name, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// With both files set, the pages show the operator's text and sign-in and
// the footer link to them.
func TestLegalPagesShowOperatorText(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	cfg.PrivacyFile = writeLegal(t, "p.md", "# Our privacy\n\nWe keep what the guide says. <script>x()</script>\n")
	cfg.TermsFile = writeLegal(t, "t.md", "# Our terms\n\nBe kind.\n")
	site, err := legalApp(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := noFollow()
	code, body := get(t, c, site.URL+"/privacy")
	if code != http.StatusOK {
		t.Fatalf("/privacy answered %d, want 200 without signing in", code)
	}
	has(t, body, "Our privacy", `href="/docs/what-mergepace-keeps"`, `href="/terms"`)
	lacks(t, body, "<script>x()")
	code, body = get(t, c, site.URL+"/terms")
	if code != http.StatusOK {
		t.Fatalf("/terms answered %d, want 200", code)
	}
	has(t, body, "Our terms", "Be kind.", `href="/privacy"`)
	_, signin := get(t, c, site.URL+"/login")
	has(t, signin, `href="/privacy"`, `href="/terms"`)
}

// Only one set: only that link and page.
func TestLegalPagesOneOnly(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	cfg.TermsFile = writeLegal(t, "t.md", "Be kind.\n")
	site, err := legalApp(t, cfg)
	if err != nil {
		t.Fatal(err)
	}
	c := noFollow()
	_, signin := get(t, c, site.URL+"/login")
	has(t, signin, `href="/terms"`)
	lacks(t, signin, `href="/privacy"`)
	if code, _ := get(t, c, site.URL+"/privacy"); code != http.StatusNotFound {
		t.Errorf("/privacy answered %d, want 404 when not set", code)
	}
}

// Nothing set (most servers): no links and both paths answer 404.
func TestLegalPagesUnset(t *testing.T) {
	t.Parallel()

	site, err := legalApp(t, config.Default())
	if err != nil {
		t.Fatal(err)
	}
	c := noFollow()
	for _, p := range []string{"/privacy", "/terms"} {
		if code, _ := get(t, c, site.URL+p); code != http.StatusNotFound {
			t.Errorf("%s answered %d, want 404 when not set", p, code)
		}
	}
	for _, p := range []string{"/login", "/docs"} {
		_, body := get(t, c, site.URL+p)
		lacks(t, body, `href="/privacy"`, `href="/terms"`)
	}
}

// A file that can't be read stops the server at start, saying what to fix.
func TestLegalFileUnreadableStopsStart(t *testing.T) {
	t.Parallel()

	empty := writeLegal(t, "empty.md", " \n")
	big := writeLegal(t, "big.md", strings.Repeat("a", maxLegalBytes+1))
	for name, c := range map[string]struct {
		path, want string
	}{
		"missing": {filepath.Join(t.TempDir(), "nope.md"), "doesn't exist"},
		"empty":   {empty, "is empty"},
		"big":     {big, "Shorten it"},
		"dir":     {t.TempDir(), "can't read"},
	} {
		cfg := config.Default()
		cfg.PrivacyFile = c.path
		_, err := New(&github.Client{}, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err == nil || !strings.Contains(err.Error(), "privacy_file") || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error naming privacy_file and %q", name, err, c.want)
		}
	}
}

// The texts' links to docs outside the guide follow MERGEPACE_DOCS_URL, as
// the rest of the server's do: links with it set, plain text without.
// Not parallel: it sets the environment.
func TestLegalPagesOutsideDocsLinks(t *testing.T) {
	text := "# Our privacy\n\nSee [hosting](../hosting.md) and [the guide](getting-started.md).\n"
	for _, tc := range []struct {
		name, docs string
		want, lack []string
	}{
		{"docs address set", "https://docs.example.com/mergepace/",
			[]string{`href="https://docs.example.com/mergepace/hosting.md"`}, nil},
		{"no docs address", "",
			[]string{"hosting"}, []string{`href="https://`, `/hosting.md"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MERGEPACE_DOCS_URL", tc.docs)
			cfg := config.Default()
			cfg.PrivacyFile = writeLegal(t, "p.md", text)
			site, err := legalApp(t, cfg)
			if err != nil {
				t.Fatal(err)
			}
			code, body := get(t, noFollow(), site.URL+"/privacy")
			if code != http.StatusOK {
				t.Fatalf("/privacy answered %d, want 200", code)
			}
			has(t, body, tc.want...)
			lacks(t, body, tc.lack...)
		})
	}
}

// The texts' links follow the server's docs address when shown, not only
// as New read it: a DocsBase set after New is used too (#1980).
func TestLegalPagesFollowDocsBaseSetLater(t *testing.T) {
	t.Parallel()

	cfg := config.Default()
	cfg.PrivacyFile = writeLegal(t, "p.md", "# Our privacy\n\nSee [hosting](../hosting.md).\n")
	app, err := New(&github.Client{BaseURL: "http://127.0.0.1:1"}, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.UIToken = "pw"
	app.DocsBase = "https://docs.example.com/later/"
	site := serveApp(t, app)
	code, body := get(t, noFollowT(t), site.URL+"/privacy")
	if code != http.StatusOK {
		t.Fatalf("/privacy answered %d, want 200", code)
	}
	has(t, body, `href="https://docs.example.com/later/hosting.md"`, "What Mergepace keeps")
}

// #2169: /privacy and /terms have every page's header, as /docs does, so
// whoever runs a server with a database keeps the Organizations link there.
func TestLegalPagesOrganizationsLink(t *testing.T) {
	t.Parallel()
	const link = `<a class="help-link org-link" href="/admin">Organizations</a>`
	cfg := config.Default()
	cfg.PrivacyFile = writeLegal(t, "p.md", "# Our privacy\n\nKept.\n")
	cfg.TermsFile = writeLegal(t, "t.md", "# Our terms\n\nBe kind.\n")
	legal, err := loadLegal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	app, site := adminApp(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	app.legal = legal
	for _, path := range []string{"/privacy", "/terms"} {
		if code, body := get(t, noFollow(), site.URL+path); code != http.StatusOK || !strings.Contains(body, link) {
			t.Errorf("%s, server admin with a database: %d, no link\n%s", path, code, body)
		}
	}
	app, site = adminApp(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	app.legal, app.Hosted = legal, true // nobody signed in runs the hosted server
	if code, body := get(t, noFollow(), site.URL+"/privacy"); code != http.StatusOK || strings.Contains(body, link) {
		t.Errorf("not a server admin: %d, link shown\n%s", code, body)
	}
	// Behind the server's password, someone who hasn't typed it isn't
	// shown as signed in, nor the link.
	app, site = adminApp(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	app.legal, app.UIToken = legal, "pw"
	if code, body := get(t, noFollow(), site.URL+"/terms"); code != http.StatusOK || strings.Contains(body, link) || strings.Contains(body, "account-menu") {
		t.Errorf("password not typed: %d, signed-in header shown\n%s", code, body)
	}
}
