package web

// Compressing answers (#399): pages, styles and scripts go out gzipped when
// the browser asks for it, so a first visit downloads about a quarter of
// the bytes. The standard library's gzip, with a pool of writers; the
// embedded static files are compressed once and kept.
//
// Security (BREACH): compressing a secret in the same answer as text
// someone else can choose (a task title, a repository name, a query) can
// leak the secret through the answer's size. So an answer that can show
// one is never compressed, and when Mergepace can't tell, it stays plain:
//   - only GET is compressed: a secret is made, and shown once, by a press
//     (POST, PUT, …), whose answer stays plain;
//   - the paths that hand out keys, codes, sign-in or tokens to programs
//     stay plain whatever the method (plainPrefixes: the API, MCP, OAuth,
//     the CLI's sign-in, accounts, invites, …);
//   - an answer marked Cache-Control: no-store stays plain: every answer
//     that shows a secret (the Team page with a key just made among them)
//     is marked so, as it must never be kept;
//   - a handler can turn it off for one answer with noCompress.

import (
	"bytes"
	"compress/gzip"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// compressMin is the smallest body worth compressing: below it gzip's own
// header and the work cost more than they save.
const compressMin = 1024

// compressCacheMax bounds the static files kept compressed (the embedded
// files are far fewer).
const compressCacheMax = 512

// plainPrefixes are the paths whose answers are never compressed, as they
// can carry a secret: keys, codes, tokens, invite links, sign-in, and the
// API and MCP answers agents and programs read. Downloads and internal
// routes need no compressing either.
var plainPrefixes = []string{
	"/api/", "/mcp", "/oauth/", "/.well-known/", "/cli/", "/auth/",
	"/login", "/account", "/invite", "/internal/", "/debug/",
	"/webhooks/", "/hooks/", "/download/",
}

// compressTypes are the content types worth compressing: text. Anything
// else (images, archives, the live stream) goes out as it is.
var compressTypes = map[string]bool{
	"text/html":                 true,
	"text/css":                  true,
	"text/javascript":           true,
	"application/javascript":    true,
	"text/plain":                true,
	"application/json":          true,
	"application/manifest+json": true,
	"image/svg+xml":             true,
}

var gzipWriters = sync.Pool{New: func() any {
	zw, _ := gzip.NewWriterLevel(nil, gzip.DefaultCompression)
	return zw
}}

// compress gzips the answers to requests that may be compressed (see the
// file's comment), when the browser accepts gzip.
func compress(next http.Handler) http.Handler {
	cache := &gzipCache{files: map[string][]byte{}}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !mayCompress(r) {
			next.ServeHTTP(w, r)
			return
		}
		cw := &compressWriter{ResponseWriter: w, accepts: acceptsGzip(r.Header.Values("Accept-Encoding")), cache: cache}
		if strings.HasPrefix(r.URL.Path, "/static/") {
			cw.static = r.URL.Path
		}
		defer cw.finish()
		next.ServeHTTP(cw, r)
	})
}

// noCompress turns compressing off for the answer written to w. Call it
// before the answer is written; it does nothing when w doesn't compress.
func noCompress(w http.ResponseWriter) {
	for w != nil {
		if cw, ok := w.(*compressWriter); ok {
			cw.off = true
			return
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		w = u.Unwrap()
	}
}

// mayCompress reports whether the request's answer may be compressed at
// all: a GET, not for part of a file, and not on a path that can carry a
// secret.
func mayCompress(r *http.Request) bool {
	if r.Method != http.MethodGet || r.Header.Get("Range") != "" {
		return false
	}
	for _, p := range plainPrefixes {
		if strings.HasPrefix(r.URL.Path, p) {
			return false
		}
	}
	return true
}

// acceptsGzip reports whether the Accept-Encoding values allow gzip: named
// with a weight above 0, or not named while "*" is.
func acceptsGzip(values []string) bool {
	gz, star := -1.0, -1.0
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			name, params, _ := strings.Cut(part, ";")
			q := 1.0
			if k, val, ok := strings.Cut(strings.TrimSpace(params), "="); ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				f, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
				if err != nil {
					f = 0 // a weight that can't be read refuses
				}
				q = f
			}
			switch strings.ToLower(strings.TrimSpace(name)) {
			case "gzip", "x-gzip":
				gz = max(gz, q)
			case "*":
				star = max(star, q)
			}
		}
	}
	if gz >= 0 {
		return gz > 0
	}
	return star > 0
}

// gzipCache keeps the compressed static files, by path and content hash.
type gzipCache struct {
	mu    sync.Mutex
	files map[string][]byte
}

func (c *gzipCache) get(key string) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, ok := c.files[key]
	return b, ok
}

func (c *gzipCache) put(key string, b []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.files) < compressCacheMax {
		c.files[key] = b
	}
}

// compressWriter decides, when the answer starts, whether to compress it:
// it holds the first compressMin bytes back to tell a short answer (sent
// plain) from a long one.
type compressWriter struct {
	http.ResponseWriter
	accepts bool
	off     bool       // noCompress
	cache   *gzipCache // the static files kept compressed
	static  string     // the request's path under /static/, "" otherwise

	state    compressState
	code     int
	buf      []byte       // held back while deciding
	zw       *gzip.Writer // while compressing
	keep     *bytes.Buffer
	keepKey  string
	keepLen  int64 // the plain length the handler said (Content-Length), -1 if none
	plainLen int64 // the plain bytes compressed so far
}

type compressState int

const (
	undecided compressState = iota
	holding                 // compressible: holding the start back
	plain                   // passed on as it is
	gzipping                // compressing
	fromCache               // sent compressed from the cache; the handler's body is dropped
)

// Unwrap lets http.ResponseController reach the writer underneath.
func (w *compressWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *compressWriter) WriteHeader(code int) {
	if w.state != undecided {
		return
	}
	if code < 200 { // 1xx: informational, the answer is still to come
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.code = code
	h := w.Header()
	if !w.compressible(code, h) {
		w.state = plain
		w.ResponseWriter.WriteHeader(code)
		return
	}
	addVary(h)
	if !w.accepts {
		w.state = plain
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if n, err := strconv.ParseInt(h.Get("Content-Length"), 10, 64); err == nil {
		if n < compressMin {
			w.state = plain
			w.ResponseWriter.WriteHeader(code)
			return
		}
		w.keepLen = n
	} else {
		w.keepLen = -1
	}
	if key := w.cacheKey(h); key != "" {
		if gz, ok := w.cache.get(key); ok {
			w.setGzipHeaders(h)
			h.Set("Content-Length", strconv.Itoa(len(gz)))
			w.state = fromCache
			w.ResponseWriter.WriteHeader(code)
			_, _ = w.ResponseWriter.Write(gz)
			return
		}
		w.keepKey = key
	}
	w.state = holding
}

// compressible reports whether an answer with this status and these
// headers may be compressed, whatever the browser accepts.
func (w *compressWriter) compressible(code int, h http.Header) bool {
	if w.off || code != http.StatusOK {
		return false
	}
	if h.Get("Content-Encoding") != "" || h.Get("Content-Range") != "" || h.Get("Content-Disposition") != "" {
		return false
	}
	for _, v := range h.Values("Cache-Control") {
		if strings.Contains(strings.ToLower(v), "no-store") {
			return false
		}
	}
	ct := h.Get("Content-Type")
	if ct == "" {
		return true // sniffed from the start once it is held (startBody)
	}
	return compressibleType(ct)
}

func compressibleType(ct string) bool {
	t, _, err := mime.ParseMediaType(ct)
	return err == nil && compressTypes[t]
}

// cacheKey is the key a static file is kept under: its path and its
// content hash (ETag); "" when it isn't a static file with one.
func (w *compressWriter) cacheKey(h http.Header) string {
	etag := h.Get("ETag")
	if w.static == "" || etag == "" || strings.HasPrefix(etag, "W/") {
		return ""
	}
	return w.static + "\x00" + etag
}

func addVary(h http.Header) {
	for _, v := range h.Values("Vary") {
		for _, f := range strings.Split(v, ",") {
			if t := strings.TrimSpace(f); t == "*" || strings.EqualFold(t, "Accept-Encoding") {
				return
			}
		}
	}
	h.Add("Vary", "Accept-Encoding")
}

// setGzipHeaders marks the answer compressed: its length is no longer the
// handler's, and its validator is weak, as the bytes differ from the
// plain ones (a weak If-None-Match still matches it, so a 304 still comes).
func (w *compressWriter) setGzipHeaders(h http.Header) {
	h.Set("Content-Encoding", "gzip")
	h.Del("Content-Length")
	if etag := h.Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
		h.Set("ETag", "W/"+etag)
	}
}

func (w *compressWriter) Write(b []byte) (int, error) {
	if w.state == undecided {
		w.WriteHeader(http.StatusOK)
	}
	switch w.state {
	case holding:
		w.buf = append(w.buf, b...)
		if len(w.buf) >= compressMin {
			if err := w.startBody(); err != nil {
				return 0, err
			}
		}
		return len(b), nil
	case gzipping:
		w.plainLen += int64(len(b))
		return w.zw.Write(b)
	case fromCache:
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// startBody ends the holding back with enough bytes to compress: it
// compresses them, unless the sniffed type isn't text.
func (w *compressWriter) startBody() error {
	h := w.Header()
	if h.Get("Content-Type") == "" {
		h.Set("Content-Type", http.DetectContentType(w.buf))
		if !compressibleType(h.Get("Content-Type")) {
			return w.sendHeld()
		}
	}
	w.setGzipHeaders(h)
	w.state = gzipping
	w.ResponseWriter.WriteHeader(w.code)
	zw := gzipWriters.Get().(*gzip.Writer)
	if w.keepKey != "" {
		w.keep = &bytes.Buffer{}
		zw.Reset(teeWriter{w.ResponseWriter, w.keep})
	} else {
		zw.Reset(w.ResponseWriter)
	}
	w.zw = zw
	held := w.buf
	w.buf = nil
	w.plainLen = int64(len(held))
	_, err := zw.Write(held)
	return err
}

// sendHeld sends the held bytes as they are.
func (w *compressWriter) sendHeld() error {
	w.state = plain
	w.ResponseWriter.WriteHeader(w.code)
	held := w.buf
	w.buf = nil
	if len(held) == 0 {
		return nil
	}
	_, err := w.ResponseWriter.Write(held)
	return err
}

// Flush sends what was written so far: a flush while still holding back
// sends the answer plain, so a streamed answer is never held.
func (w *compressWriter) Flush() {
	if w.state == undecided {
		w.WriteHeader(http.StatusOK)
	}
	switch w.state {
	case holding:
		_ = w.sendHeld()
	case gzipping:
		_ = w.zw.Flush()
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// finish ends the answer once the handler returns: a short answer still
// held goes out plain, a compressed one is closed (and a whole static
// file kept).
func (w *compressWriter) finish() {
	switch w.state {
	case holding:
		_ = w.sendHeld()
	case gzipping:
		err := w.zw.Close()
		w.zw.Reset(nil)
		gzipWriters.Put(w.zw)
		w.zw = nil
		if err == nil && w.keep != nil && w.keepLen == w.plainLen {
			w.cache.put(w.keepKey, w.keep.Bytes())
		}
	}
}

// teeWriter writes to the answer and keeps a copy.
type teeWriter struct {
	w    http.ResponseWriter
	keep *bytes.Buffer
}

func (t teeWriter) Write(b []byte) (int, error) {
	t.keep.Write(b)
	return t.w.Write(b)
}
