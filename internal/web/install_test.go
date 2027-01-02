package web

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// installApp is a server whose /download folder holds fake builds: each
// platform's file holds files[platform] (no file when it's missing).
func installApp(t *testing.T, files map[string]string) *Server {
	t.Helper()
	app, err := New(nil, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for p, body := range files {
		if err := os.WriteFile(filepath.Join(dir, "mergepace-"+p), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	app.Downloads = dir
	// The test binary isn't a build to serve: point the fallback at a file
	// that says so.
	self := filepath.Join(t.TempDir(), "self")
	if err := os.WriteFile(self, []byte("self build"), 0o755); err != nil {
		t.Fatal(err)
	}
	app.downloadSelf = self
	return app
}

func allPlatforms() map[string]string {
	m := map[string]string{}
	for _, p := range installPlatforms {
		m[p] = "build " + p
	}
	return m
}

func serve(app *Server, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, r)
	return w
}

func TestDownloadBuildsAndSums(t *testing.T) {
	t.Parallel()

	app := installApp(t, allPlatforms())
	srv := serveApp(t, app)
	c := srv.Client()
	for _, p := range installPlatforms {
		code, body := get(t, c, srv.URL+"/download/mergepace-"+p)
		if code != http.StatusOK || body != "build "+p {
			t.Errorf("%s: %d %q", p, code, body)
		}
	}
	code, sums := get(t, c, srv.URL+"/download/SHA256SUMS")
	if code != http.StatusOK {
		t.Fatalf("SHA256SUMS: %d %s", code, sums)
	}
	var want strings.Builder
	for _, p := range installPlatforms { // already sorted
		want.WriteString(sum256([]byte("build "+p)) + "  mergepace-" + p + "\n")
	}
	if sums != want.String() {
		t.Errorf("SHA256SUMS:\n%s\nwant:\n%s", sums, want.String())
	}
	// A wrong os or arch, or anything else, is a plain 404.
	for _, name := range []string{"mergepace-windows-amd64", "mergepace-linux-386", "mergepace-linux-amd64.exe", "mergepace-linux", "mergepace", "sha256sums", "x", "..%2Fserver.go", "mergepace-linux-amd64%2F.."} {
		code, body := get(t, c, srv.URL+"/download/"+name)
		if code != http.StatusNotFound {
			t.Errorf("%q: %d %q, want 404", name, code, body)
		}
		if strings.Contains(body, "<html") {
			t.Errorf("%q: a page, want a plain answer: %q", name, body)
		}
	}
	// HEAD works for scripts that check first.
	resp, err := c.Head(srv.URL + "/download/mergepace-linux-arm64")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/octet-stream" {
		t.Errorf("HEAD: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
}

func TestDownloadMissingBuildAndOwnProgram(t *testing.T) {
	t.Parallel()

	own := runtime.GOOS + "-" + runtime.GOARCH
	if !installPlatform(own) {
		t.Skip("no build is served for " + own)
	}
	other := "linux-arm64"
	if own == other {
		other = "linux-amd64"
	}
	// Only the server's own program: served for its own machine only.
	app := installApp(t, nil)
	code, body := serveGet(app, "/download/mergepace-"+own)
	if code != http.StatusOK || body != "self build" {
		t.Errorf("own machine: %d %q", code, body)
	}
	if code, body := serveGet(app, "/download/mergepace-"+other); code != http.StatusNotFound || !strings.Contains(body, "no build for "+other) {
		t.Errorf("other machine: %d %q", code, body)
	}
	if _, sums := serveGet(app, "/download/SHA256SUMS"); sums != sum256([]byte("self build"))+"  mergepace-"+own+"\n" {
		t.Errorf("sums: %q", sums)
	}
	// A build in the folder wins over the server's own program.
	app = installApp(t, map[string]string{own: "cross build"})
	if code, body := serveGet(app, "/download/mergepace-"+own); code != http.StatusOK || body != "cross build" {
		t.Errorf("folder build: %d %q", code, body)
	}
}

func serveGet(app *Server, path string) (int, string) {
	w := serve(app, httptest.NewRequest("GET", "http://localhost"+path, nil))
	return w.Code, w.Body.String()
}

func TestInstallRefusesPlainHTTP(t *testing.T) {
	t.Parallel()

	app := installApp(t, allPlatforms())
	req := func(host, proto string) *http.Request {
		r := httptest.NewRequest("GET", "http://"+host+"/install", nil)
		if proto != "" {
			r.Header.Set("X-Forwarded-Proto", proto)
		}
		return r
	}
	for _, tc := range []struct {
		name, public, host, proto string
		code                      int
		server                    string
	}{
		{"plain http elsewhere", "", "mergepace.example.com", "", http.StatusForbidden, ""},
		{"proxy says http", "", "mergepace.example.com", "http", http.StatusForbidden, ""},
		{"proxy says https", "", "mergepace.example.com", "https", http.StatusOK, "https://mergepace.example.com"},
		{"localhost", "", "localhost:8080", "", http.StatusOK, "http://localhost:8080"},
		{"127.0.0.1", "", "127.0.0.1:8080", "", http.StatusOK, "http://127.0.0.1:8080"},
		{"public https address", "https://mp.example.com/", "10.0.0.5:8080", "", http.StatusOK, "https://mp.example.com"},
		{"public https, proxy says http", "https://mp.example.com", "mp.example.com", "http", http.StatusForbidden, ""},
		{"public http address", "http://mp.example.com", "localhost:8080", "", http.StatusForbidden, ""},
		{"public address with a quote", "https://mp.example.com/'x", "localhost", "", http.StatusForbidden, ""},
		{"public address with a user", "https://u:p@mp.example.com", "localhost", "", http.StatusForbidden, ""},
	} {
		app.PublicURL = tc.public
		w := serve(app, req(tc.host, tc.proto))
		if w.Code != tc.code {
			t.Errorf("%s: %d %q, want %d", tc.name, w.Code, w.Body.String(), tc.code)
			continue
		}
		if tc.code != http.StatusOK {
			if !strings.Contains(w.Body.String(), "https") {
				t.Errorf("%s: says nothing of https: %q", tc.name, w.Body.String())
			}
			continue
		}
		if !strings.HasPrefix(w.Body.String(), "#!/bin/sh\n") || !strings.Contains(w.Body.String(), "server='"+tc.server+"'\n") {
			t.Errorf("%s: script for %q:\n%s", tc.name, tc.server, w.Body.String())
		}
	}
	app.PublicURL = ""
	r := req("mergepace.example.com", "https")
	r.Host = "mergepace.example.com'$(id)"
	if w := serve(app, r); w.Code != http.StatusForbidden || strings.Contains(w.Body.String(), "$(id)") {
		t.Errorf("odd host: %d %q", w.Code, w.Body.String())
	}
}

func TestInstallCommand(t *testing.T) {
	t.Parallel()

	s := strings.Repeat("a", 64)
	if got, want := installCommand("https://mp.example.com", s, "BCDF-GHJK", false),
		`curl -fsSL https://mp.example.com/install -o m.sh && (sha256sum m.sh||shasum -a 256 m.sh)2>&-|grep -q ^`+s[:32]+`||! echo Download check failed, nothing ran>&2 && sh m.sh BCDF-GHJK`; got != want {
		t.Errorf("line:\n%s\nwant\n%s", got, want)
	}
	// The screen splits the line into steps at " && ", and people put it
	// in single quotes (ssh host '...').
	if strings.Contains(installCheck, " && ") || strings.Contains(installCheck, "'") {
		t.Errorf("check has \" && \" or a single quote: %s", installCheck)
	}
}

// TestInstallLineShort: the line is short enough to read (#1798): at most
// 190 characters past the server's address (the one part that depends on
// where Mergepace runs), where it had about 650.
func TestInstallLineShort(t *testing.T) {
	t.Parallel()

	server := "https://mp.example.com"
	for _, service := range []bool{false, true} {
		line := installCommand(server, strings.Repeat("a", 64), "BCDF-GHJK", service)
		if n := len(line) - len(server); n > 190 {
			t.Errorf("service %v: %d characters past the address, want at most 190:\n%s", service, n, line)
		}
	}
}

func TestInstallCommandService(t *testing.T) {
	t.Parallel()

	s := strings.Repeat("a", 64)
	if got := installCommand("https://mp.example.com", s, "BCDF-GHJK", true); !strings.HasSuffix(got, " sh m.sh BCDF-GHJK --service") {
		t.Errorf("on: %s", got)
	}
	if got := installCommand("https://mp.example.com", s, "BCDF-GHJK", false); strings.Contains(got, "--service") {
		t.Errorf("off: %s", got)
	}
}

func TestInstallLineHashes(t *testing.T) {
	t.Parallel()

	app := installApp(t, allPlatforms())
	app.PublicURL = "https://mp.example.com"
	r := httptest.NewRequest("GET", "https://mp.example.com/r/acme/app/agents", nil)
	line, err := app.installLine(r, "BCDF-GHJK", false)
	if err != nil {
		t.Fatal(err)
	}
	script := serve(app, httptest.NewRequest("GET", "https://mp.example.com/install", nil)).Body.String()
	_, sums := serveGet(app, "/download/SHA256SUMS")
	want := installCommand("https://mp.example.com", sum256([]byte(script)), "BCDF-GHJK", false)
	if line != want {
		t.Errorf("line:\n%s\nwant\n%s", line, want)
	}
	// The script carries the list's hash, so the line's hash covers it.
	if !strings.Contains(script, "sums='"+sum256([]byte(sums))+"'") {
		t.Errorf("the script doesn't carry the list's hash:\n%s", script)
	}
	for _, code := range []string{"bcdf-ghjk", "BCDF-GHJK; rm -rf ~", "BCD", "BCDF-GHJK-LMNP"} {
		if _, err := app.installLine(r, code, false); err == nil {
			t.Errorf("code %q: no error", code)
		}
	}
	app.PublicURL = "http://mp.example.com"
	if _, err := app.installLine(r, "BCDF-GHJK", false); err == nil {
		t.Error("plain http address: no error")
	}
}

// TestInstallScriptRuns runs the copied line with sh against a local
// server, as a person would: it installs the build into ~/.local/bin and
// runs `mergepace setup` with the code; a changed build or list stops it.
func TestInstallScriptRuns(t *testing.T) {
	t.Parallel()

	own := runtime.GOOS + "-" + runtime.GOARCH
	if !installPlatform(own) {
		t.Skip("no build is served for " + own)
	}
	for _, tool := range []string{"sh", "curl", "awk", "mktemp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool + " isn't installed")
		}
	}
	realSum, err := exec.LookPath("sha256sum")
	if err != nil {
		t.Skip("sha256sum isn't installed")
	}
	builds := allPlatforms()
	builds[own] = "#!/bin/sh\necho \"fake mergepace $*\"\n"
	app := installApp(t, builds)
	srv := serveApp(t, app)
	r := httptest.NewRequest("GET", srv.URL+"/r/acme/app/agents", nil)
	r.Host = strings.TrimPrefix(srv.URL, "http://")

	runIn := func(line, path string) (string, error) {
		home := t.TempDir()
		cmd := exec.Command("sh", "-c", line)
		cmd.Dir = t.TempDir()
		cmd.Env = []string{"HOME=" + home, "PATH=" + path}
		out, err := cmd.CombinedOutput()
		if err == nil {
			if b, rerr := os.ReadFile(filepath.Join(home, ".local", "bin", "mergepace")); rerr != nil || string(b) != builds[own] {
				t.Errorf("installed build: %q %v", b, rerr)
			}
		}
		return string(out), err
	}
	run := func(line string) (string, error) { return runIn(line, os.Getenv("PATH")) }

	line, err := app.installLine(r, "BCDF-GHJK", false)
	if err != nil {
		t.Fatal(err)
	}
	out, err := run(line)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "fake mergepace setup --server "+srv.URL+" --code BCDF-GHJK") {
		t.Errorf("didn't run setup:\n%s", out)
	}

	// The same line on a machine whose sha256sum isn't there for it (a
	// Mac): it checks the script with `shasum -a 256` instead (#1886).
	mac := t.TempDir()
	for name, script := range map[string]string{
		"sha256sum": "#!/bin/sh\nif [ \"$1\" = " + installScriptName + " ]; then echo not here >&2; exit 127; fi\nexec " + realSum + " \"$@\"\n",
		"shasum":    "#!/bin/sh\n[ \"$1 $2\" = \"-a 256\" ] || exit 2\nshift 2\n: >" + filepath.Join(mac, "used") + "\nexec " + realSum + " \"$@\"\n",
	} {
		if err := os.WriteFile(filepath.Join(mac, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	macPath := mac + string(os.PathListSeparator) + os.Getenv("PATH")
	if out, err := runIn(line, macPath); err != nil || !strings.Contains(out, "fake mergepace setup") {
		t.Errorf("mac: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(mac, "used")); err != nil {
		t.Errorf("mac: shasum wasn't used: %v", err)
	}
	// A wrong script hash still stops it there.
	wrong := regexp.MustCompile(`\^[0-9a-f]{32}`).ReplaceAllString(line, `^`+strings.Repeat("0", 32))
	if wrong == line {
		t.Fatalf("no script hash in %s", line)
	}
	// It says so in plain words, without either tool's own output (#1915).
	for name, p := range map[string]string{"linux": os.Getenv("PATH"), "mac": macPath} {
		out, err := runIn(wrong, p)
		if err == nil || strings.Contains(out, "fake mergepace") {
			t.Errorf("%s, wrong hash: %v\n%s", name, err, out)
		}
		if strings.TrimSpace(out) != installNotRun {
			t.Errorf("%s, wrong hash: want only the plain message, got\n%s", name, out)
		}
	}

	// With neither tool installed it checks nothing, so it runs nothing
	// and says so (#1980).
	bare := t.TempDir()
	curl, err := exec.LookPath("curl")
	if err != nil {
		t.Fatal(err)
	}
	grep, err := exec.LookPath("grep")
	if err != nil {
		t.Fatal(err)
	}
	for name, tool := range map[string]string{"curl": curl, "grep": grep} {
		if err := os.Symlink(tool, filepath.Join(bare, name)); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := runIn(line, bare); err == nil || strings.TrimSpace(out) != installNotRun {
		t.Errorf("no sum tool: %v, want only %q, got\n%s", err, installNotRun, out)
	}

	// With the box ticked the script passes --service on to setup.
	line, err = app.installLine(r, "BCDF-GHJK", true)
	if err != nil {
		t.Fatal(err)
	}
	out, err = run(line)
	if err != nil || !strings.Contains(out, "fake mergepace setup --server "+srv.URL+" --code BCDF-GHJK --service") {
		t.Errorf("service: %v\n%s", err, out)
	}

	// Without a code it installs and says what's next.
	line, _ = app.installLine(r, "", false)
	if out, err := run(line); err != nil || !strings.Contains(out, "Next: ") || strings.Contains(out, "fake mergepace") {
		t.Errorf("no code: %v\n%s", err, out)
	}

	// A list of builds other than the one the script was made for:
	// nothing installed.
	other := filepath.Join(t.TempDir(), installScriptName)
	if err := os.WriteFile(other, []byte(installScript(srv.URL, strings.Repeat("0", 64))), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run("sh " + other + " BCDF-GHJK"); err == nil || !strings.Contains(out, "the list of builds changed") {
		t.Errorf("wrong sums: %v\n%s", err, out)
	}

	// A build changed after the list was made: nothing installed.
	if err := os.WriteFile(filepath.Join(app.Downloads, "mergepace-"+own), []byte("changed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := run(line); err == nil || !strings.Contains(out, "damaged or changed") {
		t.Errorf("changed build: %v\n%s", err, out)
	}
}

// TestDockerfileBuildsEveryPlatform: the hosted image carries a worker
// build for every machine /download serves, in the folder of the server's
// own program (downloadDir), so the one-line install works on Macs and
// arm64 too (#1886). The list is fixed in the build step, so a build
// argument can't leave a machine out, and the server's own program is
// there once, not twice (#1915).
func TestDockerfileBuildsEveryPlatform(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile(filepath.Join("..", "..", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	var loops [][]string
	var copied, entry string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") {
			continue
		}
		if _, rest, ok := strings.Cut(line, "for p in "); ok {
			list, _, _ := strings.Cut(rest, ";")
			loops = append(loops, strings.Fields(list))
		}
		if strings.HasPrefix(line, "ARG ") || strings.HasPrefix(line, "ENV ") {
			if strings.Contains(line, "PLATFORMS") {
				t.Errorf("Dockerfile: %q: the platform list must be fixed in the build step, not set from outside", line)
			}
		}
		if v, ok := strings.CutPrefix(line, "COPY --from=build /out/ "); ok {
			copied = v
		}
		if v, ok := strings.CutPrefix(line, `ENTRYPOINT ["`); ok {
			entry, _, _ = strings.Cut(v, `"`)
		}
	}
	if len(loops) != 1 {
		t.Fatalf("Dockerfile: %d build loops, want one listing the platforms", len(loops))
	}
	if got, want := strings.Join(loops[0], " "), strings.Join(installPlatforms, " "); got != want {
		t.Errorf("Dockerfile builds %q, want exactly %q (installPlatforms)", got, want)
	}
	for _, p := range loops[0] {
		if strings.ContainsAny(p, "$`{") {
			t.Errorf("Dockerfile: the build list has %q, which a build argument could change", p)
		}
	}
	if !strings.Contains(string(b), "-o /out/mergepace-$p ") {
		t.Error("Dockerfile: the worker builds aren't written to /out/mergepace-<os>-<arch>")
	}
	if entry == "" || copied == "" || path.Clean(copied) != path.Dir(entry) {
		t.Errorf("Dockerfile: the builds go to %q, want the folder of the server's program %q", copied, entry)
	}
	// One copy of the server's own program: its machine's build is moved
	// to it, not copied, and other machines build it on their own.
	if !strings.Contains(string(b), `mv "$own" `+entry) {
		t.Errorf("Dockerfile: the build for the server's machine isn't moved to %s, so the image holds it twice", entry)
	}
	if strings.Contains(string(b), "cp /out/") {
		t.Error("Dockerfile: copies a build out of /out, so the image holds it twice")
	}
	if !strings.Contains(string(b), "-o "+entry+" ./cmd/mergepace") {
		t.Errorf("Dockerfile: no build of %s for a machine outside the list (e.g. linux/arm)", entry)
	}
}

func TestDownloadRateLimit(t *testing.T) {
	t.Parallel()

	app := installApp(t, allPlatforms())
	clock := &rateClock{at: time.Now()}
	app.Now = clock.now
	from := func(addr, file string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/download/"+file, nil)
		r.RemoteAddr = addr + ":1234"
		return serve(app, r)
	}
	for i := 0; i < downloadBuilds; i++ {
		if w := from("192.0.2.1", "mergepace-linux-amd64"); w.Code != http.StatusOK {
			t.Fatalf("build %d: %d", i+1, w.Code)
		}
	}
	w := from("192.0.2.1", "mergepace-linux-amd64")
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" || !strings.Contains(w.Body.String(), msgTooManyDownloads) {
		t.Fatalf("31st build: %d %q %q", w.Code, w.Header().Get("Retry-After"), w.Body.String())
	}
	if w := from("192.0.2.2", "mergepace-linux-amd64"); w.Code != http.StatusOK {
		t.Errorf("another address: %d", w.Code)
	}
	if w := from("192.0.2.1", "SHA256SUMS"); w.Code != http.StatusOK {
		t.Errorf("SHA256SUMS: %d", w.Code)
	}
	clock.add(downloadWindow + time.Second)
	if w := from("192.0.2.1", "mergepace-linux-amd64"); w.Code != http.StatusOK {
		t.Errorf("after the window: %d", w.Code)
	}
}

// TestDownloadStreamsBigBuild: a build over 32 MiB (the most some hosts
// allow in one piece) is served from the folder next to the server's
// program, whole and matching SHA256SUMS, with no Content-Length (#6335).
func TestDownloadStreamsBigBuild(t *testing.T) {
	t.Parallel()

	big := strings.Repeat("0123456789abcdef", (33<<20)/16)
	app := installApp(t, map[string]string{"linux-amd64": big})
	srv := serveApp(t, app)
	resp, err := srv.Client().Get(srv.URL + "/download/mergepace-linux-amd64")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(body) != big {
		t.Fatalf("%d, %d bytes, want 200 and %d bytes", resp.StatusCode, len(body), len(big))
	}
	if resp.ContentLength != -1 || resp.Header.Get("Content-Length") != "" {
		t.Errorf("Content-Length %d %q, want none", resp.ContentLength, resp.Header.Get("Content-Length"))
	}
	if !strings.Contains(resp.Header.Get("Content-Disposition"), "mergepace-linux-amd64") || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("headers: %v", resp.Header)
	}
	_, sums := get(t, srv.Client(), srv.URL+"/download/SHA256SUMS")
	if !strings.Contains(sums, sum256(body)+"  mergepace-linux-amd64\n") {
		t.Errorf("SHA256SUMS %q doesn't list the download's sum", sums)
	}
}

// TestDownloadUnreadableBuild: a build that is listed but gone or unreadable
// answers 404 saying what to do, never an empty 500 (#6335).
func TestDownloadUnreadableBuild(t *testing.T) {
	t.Parallel()

	app := installApp(t, map[string]string{"linux-arm64": "arm build"})
	// Listed (sums are worked out), then gone before it's opened.
	if code, _ := serveGet(app, "/download/SHA256SUMS"); code != http.StatusOK {
		t.Fatalf("SHA256SUMS: %d", code)
	}
	if err := os.Remove(filepath.Join(app.Downloads, "mergepace-linux-arm64")); err != nil {
		t.Fatal(err)
	}
	code, body := serveGet(app, "/download/mergepace-linux-arm64")
	if code != http.StatusNotFound || !strings.Contains(body, "ask whoever runs this server") {
		t.Errorf("gone build: %d %q", code, body)
	}
	// A build that can't be read when the sums are worked out is left out
	// of them and answers 404; the others still download.
	app = installApp(t, map[string]string{"linux-arm64": "arm build", "darwin-arm64": "mac build"})
	bad := filepath.Join(app.Downloads, "mergepace-darwin-arm64")
	if err := os.Remove(bad); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(bad, 0o755); err != nil { // a folder: not a build
		t.Fatal(err)
	}
	if code, body := serveGet(app, "/download/mergepace-darwin-arm64"); code != http.StatusNotFound || body == "" {
		t.Errorf("not a build: %d %q", code, body)
	}
	if code, body := serveGet(app, "/download/mergepace-linux-arm64"); code != http.StatusOK || body != "arm build" {
		t.Errorf("other build: %d %q", code, body)
	}
}
