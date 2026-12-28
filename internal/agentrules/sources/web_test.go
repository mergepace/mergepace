package sources_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

func TestWebConformance(t *testing.T) {
	t.Parallel()
	sourcetest.Run(t, sourcetest.Fixture{
		Bad: []string{"", "not an address", "http://example.com/a", "https://", "ftp://example.com/a", "https://user:pw@example.com/a"},
		New: func(t *testing.T, f *integrationtest.Fake) sourcetest.Setup {
			return sourcetest.Setup{
				Source:  &sources.Web{Client: f.Client},
				Address: f.URL + "/handbook?m=" + f.Marker,
				Render: func(text string) (string, []byte) {
					return "text/html; charset=utf-8", []byte("<html><head><title>Handbook</title></head><body><p>" + text + "</p></body></html>")
				},
			}
		},
	})
}

func TestWebRegistered(t *testing.T) {
	t.Parallel()
	src, ok := sources.Default.Lookup("web")
	if !ok {
		t.Fatal("the web source isn't registered")
	}
	if err := src.Spec().Check(); err != nil {
		t.Fatal(err)
	}
	if src.Changes() != sources.ChangesDaily {
		t.Errorf("Changes() = %q, want daily", src.Changes())
	}
}

func TestHTMLToText(t *testing.T) {
	t.Parallel()
	page := `<!doctype html><html><head><title> Team &amp; rules </title><style>p{color:red}</style></head>
<body><!-- hidden --><script>alert("x < y")</script>
<h1>Rules</h1><p>Be <b>kind</b> &lt;always&gt;.</p>
<ul><li>First</li><li>Second</li></ul><a href="a>b">link</a></body></html>`
	title, text := sources.HTMLToText(page)
	if title != "Team & rules" {
		t.Errorf("title %q", title)
	}
	want := "# Rules\n\nBe kind <always>.\n\n- First\n- Second\nlink"
	if text != want {
		t.Errorf("text %q, want %q", text, want)
	}
	for _, bad := range []string{"alert", "hidden", "color"} {
		if strings.Contains(text, bad) {
			t.Errorf("text holds %q", bad)
		}
	}
}

func TestCutTextKeepsCharacters(t *testing.T) {
	t.Parallel()
	got := sources.CutText(strings.Repeat("é", sources.MaxDocBytes)) // 2 bytes each
	if !strings.HasSuffix(got, sources.CutNote+"\n") || strings.ContainsRune(got, '�') {
		t.Errorf("a cut inside a character: ends %q", got[len(got)-20:])
	}
	if short := "short"; sources.CutText(short) != short {
		t.Error("a short text changed")
	}
}

func TestCapFolder(t *testing.T) {
	t.Parallel()
	kept, note := sources.CapFolder(make([]int, 80))
	if len(kept) != sources.MaxFolderDocs || !strings.Contains(note, "first 50 of 80") {
		t.Errorf("kept %d, note %q", len(kept), note)
	}
	if kept, note := sources.CapFolder(make([]int, 3)); len(kept) != 3 || note != "" {
		t.Errorf("a small folder: kept %d, note %q", len(kept), note)
	}
}

// A page that isn't text, or answers with an error, is refused in plain
// words with nothing of its body in them.
func TestWebReadErrors(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.Web{}).Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/image":
			w.Header().Set("Content-Type", "image/png")
			w.Write([]byte("PNGSECRETBODY"))
		case "/private":
			http.Error(w, "SECRETBODY", http.StatusForbidden)
		case "/login":
			http.Redirect(w, r, "/signin", http.StatusFound)
		case "/old":
			http.Redirect(w, r, "/new", http.StatusMovedPermanently)
		default:
			http.Error(w, "SECRETBODY", http.StatusNotFound)
		}
	})
	w := &sources.Web{Client: f.Client}
	for path, want := range map[string]string{"/image": "isn't a text page", "/gone": "There is no page at this address", "/private": "needs a sign-in", "/login": "often to sign in first", "/old": "This page moved to " + f.URL + "/new"} {
		_, err := sources.Fetch(context.Background(), w, f.URL+path)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "SECRETBODY") {
			t.Errorf("%s: err %v, want one saying %q and nothing of the body", path, err, want)
		}
		moved := ""
		if path == "/old" {
			moved = f.URL + "/new"
		}
		if got := sources.MovedTo("can't read web: " + err.Error()); got != moved {
			t.Errorf("%s: moved to %q, want %q", path, got, moved)
		}
	}
}
