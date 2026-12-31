package sources_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/sourcetest"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
)

const (
	docA = "1AbCdEfGhIjKlMnOpQrStUvWxYz0123"
	docB = "1ZyXwVuTsRqPoNmLkJiHgFeDcBa9876"
)

var (
	keyOnce sync.Once
	keyPEM  string
)

// serviceAccount is the key file Google gives, with a key made once for the
// whole test run; keyID is a recognisable word the tests check never leaks.
func serviceAccount(t *testing.T, keyID string) string {
	t.Helper()
	keyOnce.Do(func() {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			panic(err)
		}
		der, _ := x509.MarshalPKCS8PrivateKey(k)
		keyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	})
	b, _ := json.Marshal(map[string]string{"type": "service_account", "client_email": "reader@proj.iam.example", "private_key": keyPEM, "private_key_id": keyID})
	return string(b)
}

func newGoogle(t *testing.T, f *integrationtest.Fake) *sources.GoogleDocs {
	t.Helper()
	g, err := sources.NewGoogleDocs(map[string]string{sources.GoogleDocsKey: serviceAccount(t, f.Secret)}, f.Client)
	if err != nil {
		t.Fatal(err)
	}
	g.APIURL, g.TokenURL = f.URL, f.URL+"/token"
	// The kit counts one request per call: signing in is tested apart.
	g.UseToken("tok", time.Now().Add(time.Hour))
	return g
}

// googleAnswer plays both Google endpoints with one body: the token and the
// document in one JSON object, whose revision follows the text.
func googleAnswer(title, text string) []byte {
	b, _ := json.Marshal(map[string]any{
		"access_token": "tok", "expires_in": 3600, "title": title, "revisionId": "rev-" + sources.VersionOf(text)[:12],
		"body": map[string]any{"content": []any{
			map[string]any{"paragraph": map[string]any{"paragraphStyle": map[string]string{"namedStyleType": "NORMAL_TEXT"},
				"elements": []any{map[string]any{"textRun": map[string]string{"content": text + "\n"}}}}},
		}},
	})
	return b
}

func TestGoogleDocsConformance(t *testing.T) {
	t.Parallel()
	sourcetest.Run(t, sourcetest.Fixture{
		Bad: []string{"", "not an address", "short", "http://docs.google.com/document/d/" + docA + "/edit",
			"https://example.com/document/d/" + docA + "/edit", "https://docs.google.com/spreadsheets/d/" + docA + "/edit"},
		New: func(t *testing.T, f *integrationtest.Fake) sourcetest.Setup {
			return sourcetest.Setup{
				Source:  newGoogle(t, f),
				Address: "https://docs.google.com/document/d/" + docA + "/edit",
				Render: func(text string) (string, []byte) {
					return "application/json", googleAnswer("Handbook", text)
				},
			}
		},
	})
}

func TestGoogleDocsRegistered(t *testing.T) {
	t.Parallel()
	src, ok := sources.Default.Lookup("googledocs")
	if !ok {
		t.Fatal("the Google Docs source isn't registered")
	}
	spec := src.Spec()
	if err := spec.Check(); err != nil {
		t.Fatal(err)
	}
	if spec.Title != "Google Docs" || len(spec.Secrets) != 2 || len(spec.Scope) != 1 || spec.SignIn == nil {
		t.Errorf("spec %+v", spec)
	}
	if _, err := sources.Fetch(context.Background(), src, docA); err == nil || !strings.Contains(err.Error(), "connect") {
		t.Errorf("an unconnected source: err %v, want one saying to connect", err)
	}
}

func TestGoogleDocsAddresses(t *testing.T) {
	t.Parallel()
	g := &sources.GoogleDocs{}
	for _, a := range []string{docA, " " + docA + " ", "https://docs.google.com/document/d/" + docA + "/edit?tab=t.0", "https://docs.google.com/document/u/1/d/" + docA} {
		if err := g.Check(a); err != nil {
			t.Errorf("Check(%q) = %v", a, err)
		}
	}
	err := g.Check("https://docs.google.com/presentation/d/" + docA + "/edit")
	if err == nil || !strings.Contains(err.Error(), "Sheets or Slides") {
		t.Errorf("a Slides address: %v", err)
	}
}

func TestNewGoogleDocsBadKey(t *testing.T) {
	t.Parallel()
	for _, k := range []string{"", "not json", `{"type":"service_account","client_email":"a@b","private_key":"SECRETPEM"}`, `{"type":"authorized_user"}`} {
		_, err := sources.NewGoogleDocs(map[string]string{sources.GoogleDocsKey: k}, nil)
		if err == nil || strings.Contains(err.Error(), "SECRETPEM") || !strings.Contains(err.Error(), "make a new key") {
			t.Errorf("key %q: err %v", k, err)
		}
	}
	if _, err := sources.NewGoogleDocs(map[string]string{"other": "x"}, nil); err == nil {
		t.Error("an unknown secret was accepted")
	}
}

// The conversion keeps headings, lists and tables, and drops images and the
// rest.
func TestGoogleDocsMarkdown(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.GoogleDocs{}).Spec())
	para := func(style, text string, bullet map[string]any) map[string]any {
		p := map[string]any{"paragraphStyle": map[string]string{"namedStyleType": style},
			"elements": []any{map[string]any{"textRun": map[string]string{"content": text}}, map[string]any{"inlineObjectElement": map[string]string{"inlineObjectId": "img"}}}}
		if bullet != nil {
			p["bullet"] = bullet
		}
		return map[string]any{"paragraph": p}
	}
	cell := func(text string) map[string]any {
		return map[string]any{"content": []any{para("NORMAL_TEXT", text, nil)}}
	}
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		doc := map[string]any{
			"access_token": "tok", "title": " Team rules ", "revisionId": "r42",
			"lists": map[string]any{
				"ul": map[string]any{"listProperties": map[string]any{"nestingLevels": []any{map[string]string{"glyphSymbol": "●"}}}},
				"ol": map[string]any{"listProperties": map[string]any{"nestingLevels": []any{map[string]string{"glyphType": "DECIMAL"}}}},
			},
			"body": map[string]any{"content": []any{
				map[string]any{"sectionBreak": map[string]any{}},
				para("TITLE", "Rules\n", nil),
				para("HEADING_2", "Reviews\n", nil),
				para("NORMAL_TEXT", "Be  kind.\n", nil),
				para("NORMAL_TEXT", "\n", nil),
				para("NORMAL_TEXT", "First\n", map[string]any{"listId": "ul"}),
				para("NORMAL_TEXT", "Second\n", map[string]any{"listId": "ul", "nestingLevel": 1}),
				para("NORMAL_TEXT", "Step\n", map[string]any{"listId": "ol"}),
				map[string]any{"table": map[string]any{"tableRows": []any{
					map[string]any{"tableCells": []any{cell("Who\n"), cell("What\n")}},
					map[string]any{"tableCells": []any{cell("a|b\n"), cell("c\n")}},
				}}},
			}},
		}
		json.NewEncoder(w).Encode(doc)
	})
	g, err := sources.NewGoogleDocs(map[string]string{sources.GoogleDocsKey: serviceAccount(t, "kid")}, f.Client)
	if err != nil {
		t.Fatal(err)
	}
	g.APIURL, g.TokenURL = f.URL, f.URL+"/token"
	d, err := sources.Fetch(context.Background(), g, docA)
	if err != nil {
		t.Fatal(err)
	}
	want := "# Rules\n\n## Reviews\n\nBe kind.\n\n- First\n  - Second\n1. Step\n\n| Who | What |\n| --- | --- |\n| a\\|b | c |"
	if d.Text != want {
		t.Errorf("text:\n%q\nwant:\n%q", d.Text, want)
	}
	if d.Title != "Team rules" || d.Version != "r42" {
		t.Errorf("title %q, version %q: want the document's title and its revision ID", d.Title, d.Version)
	}
}

// One sign-in serves many reads, and a document outside the connection's
// scope is never asked for.
func TestGoogleDocsScopeAndToken(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.GoogleDocs{}).Spec())
	var tokens, docs atomic.Int32
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token") {
			tokens.Add(1)
		} else {
			docs.Add(1)
			if r.Header.Get("Authorization") != "Bearer tok" {
				http.Error(w, "no", http.StatusUnauthorized)
				return
			}
		}
		w.Write(googleAnswer("T", "hello"))
	})
	g, err := sources.NewGoogleDocs(map[string]string{sources.GoogleDocsKey: serviceAccount(t, "kid")}, f.Client)
	if err != nil {
		t.Fatal(err)
	}
	g.APIURL, g.TokenURL = f.URL, f.URL+"/token"
	guard := &integration.Guard{Spec: g.Spec(), Scope: map[string]string{sources.GoogleDocsScope: docA + "\n"}, Test: true}
	ctx := integration.WithGuard(context.Background(), guard)

	for i := 0; i < 2; i++ {
		if _, err := sources.Fetch(ctx, g, docA); err != nil {
			t.Fatal(err)
		}
	}
	if tokens.Load() != 1 || docs.Load() != 2 {
		t.Errorf("%d sign-ins and %d reads, want 1 and 2", tokens.Load(), docs.Load())
	}
	before := docs.Load()
	if _, err := sources.Fetch(ctx, g, docB); !errors.Is(err, integration.ErrOutOfScope) || docs.Load() != before {
		t.Errorf("a document outside the scope: err %v, %d reads sent", err, docs.Load()-before)
	}
	// A fresh connection that may reach only docA doesn't sign in for docB.
	g2, _ := sources.NewGoogleDocs(map[string]string{sources.GoogleDocsKey: serviceAccount(t, "kid")}, f.Client)
	g2.APIURL, g2.TokenURL = f.URL, f.URL+"/token"
	t0 := tokens.Load()
	if _, err := sources.Fetch(ctx, g2, docB); !errors.Is(err, integration.ErrOutOfScope) || tokens.Load() != t0 {
		t.Errorf("sign-in for a document outside the scope: err %v, %d sign-ins", err, tokens.Load()-t0)
	}
}

// A document that isn't shared says how to share it, with nothing of
// Google's answer.
func TestGoogleDocsNotShared(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.GoogleDocs{}).Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/token") {
			w.Write(googleAnswer("T", "x"))
			return
		}
		http.Error(w, "GOOGLEBODY", http.StatusNotFound)
	})
	g, _ := sources.NewGoogleDocs(map[string]string{sources.GoogleDocsKey: serviceAccount(t, "kid")}, f.Client)
	g.APIURL, g.TokenURL = f.URL, f.URL+"/token"
	_, err := sources.Fetch(context.Background(), g, docA)
	if err == nil || !strings.Contains(err.Error(), "Share it with reader@proj.iam.example") || strings.Contains(err.Error(), "GOOGLEBODY") {
		t.Errorf("err %v", err)
	}
}

// signedIn is a connection made with Connect with Google that lists docs.
func signedIn(access string, docs ...string) sources.Opener {
	return func(context.Context) (integration.Connection, error) {
		return integration.Connection{Scope: map[string]string{sources.GoogleDocsScope: strings.Join(docs, "\n")},
			Secrets: map[string]string{sources.GoogleDocsSignIn: integration.SignedInTokens{Access: access, Refresh: "REFRESHSECRET"}.Encode()}}, nil
	}
}

// Through a connection made with Connect with Google, a listed document is
// read with the sign-in's access token, and nothing is sent for one the
// connection doesn't list.
func TestGoogleDocsThroughSignIn(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.GoogleDocs{}).Spec())
	var calls atomic.Int32
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/v1/documents/"+docA || r.Header.Get("Authorization") != "Bearer ACCESS" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		w.Write(googleAnswer("Handbook", "hello"))
	})
	reg := &sources.GoogleDocs{APIURL: f.URL}
	if _, ok := sources.ThroughOf(reg); !ok {
		t.Fatal("Google Docs doesn't read through a connection")
	}
	src := reg.Through(f.Client, signedIn("ACCESS", docA))
	if !sources.Readable(src) {
		t.Fatal("a source with a connection must be readable")
	}
	guard := &integration.Guard{Spec: reg.Spec(), Scope: map[string]string{sources.GoogleDocsScope: docA}, Test: true}
	ctx := integration.WithGuard(context.Background(), guard)
	doc, err := sources.Fetch(ctx, src, "https://docs.google.com/document/d/"+docA+"/edit")
	if err != nil || doc.Title != "Handbook" || doc.Text != "hello" {
		t.Fatalf("doc %+v, err %v", doc, err)
	}
	n := calls.Load()
	if _, err := sources.Fetch(ctx, src, docB); err == nil || !strings.Contains(err.Error(), "on the workspace's Knowledge › Documents") || calls.Load() != n {
		t.Errorf("a document the connection doesn't list: err %v, %d calls sent", err, calls.Load()-n)
	}
	if err := reg.Within(integration.Connection{Scope: map[string]string{sources.GoogleDocsScope: docA}}, docB); err == nil {
		t.Error("Within took a document the connection doesn't list")
	}
	// A connection with neither a sign-in nor a key says to connect, and
	// sends nothing.
	empty := reg.Through(f.Client, func(context.Context) (integration.Connection, error) {
		return integration.Connection{Scope: map[string]string{sources.GoogleDocsScope: docA}}, nil
	})
	n = calls.Load()
	if _, err := sources.Fetch(ctx, empty, docA); err == nil || !strings.Contains(err.Error(), "Connect with Google on the workspace's Knowledge › Documents") || calls.Load() != n {
		t.Errorf("no sign-in: err %v, %d calls", err, calls.Load()-n)
	}
}

// A document the signed-in account can't open says to choose it again, and
// neither Google's answer nor a token is in the error.
func TestGoogleDocsSignInNotPicked(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.GoogleDocs{}).Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "GOOGLEBODY", http.StatusNotFound) })
	src := (&sources.GoogleDocs{APIURL: f.URL}).Through(f.Client, signedIn("ACCESS", docA))
	_, err := sources.Fetch(context.Background(), src, docA)
	if err == nil || !strings.Contains(err.Error(), "Choose it in Google again") {
		t.Fatalf("err %v", err)
	}
	for _, leak := range []string{"GOOGLEBODY", "ACCESS", "REFRESHSECRET"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("the error holds %s: %v", leak, err)
		}
	}
}

// Every call that isn't a read is refused before it is sent: Reaches knows
// only reads of a document (and a key's sign-in), whatever Google's
// permission would allow.
func TestGoogleDocsOnlyReads(t *testing.T) {
	t.Parallel()
	reaches := (&sources.GoogleDocs{}).Spec().Reaches
	if _, ok := reaches(integration.Request{URL: "https://docs.googleapis.com/v1/documents/" + docA}); !ok {
		t.Error("a read of a document is refused")
	}
	for _, r := range []integration.Request{
		{Method: http.MethodPost, URL: "https://docs.googleapis.com/v1/documents/" + docA + ":batchUpdate"},
		{Method: http.MethodPost, URL: "https://docs.googleapis.com/v1/documents"},
		{Method: http.MethodPatch, URL: "https://www.googleapis.com/drive/v3/files/" + docA},
		{Method: http.MethodDelete, URL: "https://www.googleapis.com/drive/v3/files/" + docA},
		{Method: http.MethodPut, URL: "https://docs.googleapis.com/v1/documents/" + docA},
		{URL: "https://www.googleapis.com/drive/v3/files?q=x"},
	} {
		if _, ok := reaches(r); ok {
			t.Errorf("%s %s is allowed", r.Method, r.URL)
		}
	}
	// And the guard refuses them unsent.
	f := integrationtest.Start(t, (&sources.GoogleDocs{}).Spec())
	var calls atomic.Int32
	f.Serve(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	guard := &integration.Guard{Spec: (&sources.GoogleDocs{}).Spec(), Scope: map[string]string{sources.GoogleDocsScope: docA}, Test: true}
	ctx := integration.WithGuard(context.Background(), guard)
	if _, err := f.Client.Do(ctx, integration.Request{Method: http.MethodPost, URL: f.URL + "/v1/documents/" + docA + ":batchUpdate", Body: []byte("{}")}); err == nil || calls.Load() != 0 {
		t.Errorf("a write: err %v, %d sent", err, calls.Load())
	}
}

// The sign-in asks only for the picked-files permission, with Google's own
// chooser, and keeps only document IDs from the way back.
func TestGoogleDocsSignInSpec(t *testing.T) {
	t.Parallel()
	si := (&sources.GoogleDocs{}).Spec().SignIn
	if !slices.Equal(si.Scopes, []string{"https://www.googleapis.com/auth/drive.file"}) {
		t.Errorf("scopes %v, want only the picked files", si.Scopes)
	}
	if si.Params["trigger_onepick"] != "true" || !strings.HasPrefix(si.AuthorizeURL, "https://accounts.google.com/") {
		t.Errorf("the sign-in doesn't show Google's chooser: %s %v", si.AuthorizeURL, si.Params)
	}
	q := url.Values{"picked_file_ids": {docA + "," + docB + ",../x," + docA, "short"}}
	if got := si.Picked(q); !slices.Equal(got, []string{docA, docB}) {
		t.Errorf("picked %v", got)
	}
	if got := si.Picked(url.Values{}); len(got) != 0 {
		t.Errorf("none picked: %v", got)
	}
}

// Who reads the signed-in account's email with one read, and says plainly
// when Google doesn't answer with one.
func TestGoogleDocsWho(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.GoogleDocs{}).Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/drive/v3/about" || r.Header.Get("Authorization") != "Bearer ACCESS" {
			http.Error(w, "GOOGLEBODY", http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"user":{"emailAddress":"ana@example.com"}}`))
	})
	who := (&sources.GoogleDocs{DriveURL: f.URL}).Spec().SignIn.Who
	if got, err := who(context.Background(), f.Client, "ACCESS"); err != nil || got != "ana@example.com" {
		t.Errorf("who = %q, %v", got, err)
	}
	if _, err := who(context.Background(), f.Client, "OTHER"); err == nil || strings.Contains(err.Error(), "GOOGLEBODY") || strings.Contains(err.Error(), "OTHER") {
		t.Errorf("refused: %v", err)
	}
}

// The connection's own test reads its documents with the sign-in, and says
// when it lists none.
func TestGoogleDocsTest(t *testing.T) {
	t.Parallel()
	f := integrationtest.Start(t, (&sources.GoogleDocs{}).Spec())
	f.Serve(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ACCESS" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		w.Write(googleAnswer("T", "x"))
	})
	g := &sources.GoogleDocs{Client: f.Client, APIURL: f.URL}
	conn, _ := signedIn("ACCESS", docA, docB)(context.Background())
	if got, err := g.Test(context.Background(), conn); err != nil || got != "Read 2 of the connection's documents." {
		t.Errorf("test: %q %v", got, err)
	}
	conn.Scope = nil
	if _, err := g.Test(context.Background(), conn); err == nil || !strings.Contains(err.Error(), "lists no documents") {
		t.Errorf("no documents: %v", err)
	}
}

// The button and the key are two ways of connecting, told apart by the
// secrets they keep; the key reads through a connection like the button.
func TestGoogleDocsWays(t *testing.T) {
	t.Parallel()
	spec := (&sources.GoogleDocs{}).Spec()
	if got := spec.WayOf([]string{sources.GoogleDocsSignIn}); got != sources.GoogleDocsWayButton {
		t.Errorf("a sign-in is the %q way", got)
	}
	if got := spec.WayOf([]string{sources.GoogleDocsKey}); got != sources.GoogleDocsWayKey {
		t.Errorf("a key is the %q way", got)
	}
	if got := spec.WaysClash([]string{sources.GoogleDocsSignIn}, []string{sources.GoogleDocsKey}); !slices.Equal(got, []string{sources.GoogleDocsSignIn}) {
		t.Errorf("a key over a sign-in replaces %v", got)
	}
	if got := spec.WaysClash([]string{sources.GoogleDocsKey}, []string{sources.GoogleDocsKey}); len(got) != 0 {
		t.Errorf("a new key over a key replaces %v", got)
	}
	if got := spec.WaysClash(nil, []string{sources.GoogleDocsKey}); len(got) != 0 {
		t.Errorf("nothing saved, nothing replaced: %v", got)
	}
}
