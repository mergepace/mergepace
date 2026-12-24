package github

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/mergepace/mergepace/internal/codehost"
)

// A pull request's added lines, for rules that look at what a change
// writes (adds_pattern). Read from the pull files list, up to
// pullPatchFiles files; the raw patch text is parsed on the spot and
// dropped: it is never kept, logged or put in an error. What is kept (in
// memory only, bounded) is each page's ETag and its added lines, so a read
// of an unchanged page is a 304 that costs nothing against the limit.
//
// The shared answer cache (get, limit.go) is not used here on purpose: it
// keeps the whole answer body, patches included, and stores it.

const (
	pullPatchFiles = 300 // the most files read; more is Complete false
	pullPatchPage  = 100
	// patchKeptMax and patchKeptLines bound what is kept between reads;
	// the oldest pull requests go first.
	patchKeptMax   = 200
	patchKeptLines = 200000
	// maxPatchPage bounds one page's answer read.
	maxPatchPage = 32 << 20
)

// patchPage is one kept page: its ETag and what it parsed to.
type patchPage struct {
	etag  string
	files []codehost.FilePatch
	more  bool // the host says another page follows
	lines int
}

type patchEntry struct {
	pages []patchPage
}

var patchKept struct {
	mu    sync.Mutex
	m     map[string]*patchEntry
	order []string
	lines int
}

func patchKey(c *Client, owner, name string, number int) string {
	k, _ := c.keyFor(repoPath(owner, name))
	return fmt.Sprintf("%s\n%s\n%s/%s#%d", c.BaseURL, k, strings.ToLower(owner), strings.ToLower(name), number)
}

func patchGet(key string, page int) (patchPage, bool) {
	patchKept.mu.Lock()
	defer patchKept.mu.Unlock()
	e := patchKept.m[key]
	if e == nil || page >= len(e.pages) {
		return patchPage{}, false
	}
	return e.pages[page], true
}

func patchPut(key string, page int, p patchPage) {
	patchKept.mu.Lock()
	defer patchKept.mu.Unlock()
	if patchKept.m == nil {
		patchKept.m = map[string]*patchEntry{}
	}
	e := patchKept.m[key]
	if e == nil {
		e = &patchEntry{}
		patchKept.m[key] = e
		patchKept.order = append(patchKept.order, key)
	}
	for len(e.pages) <= page {
		e.pages = append(e.pages, patchPage{})
	}
	patchKept.lines += p.lines - e.pages[page].lines
	e.pages[page] = p
	for (len(patchKept.m) > patchKeptMax || patchKept.lines > patchKeptLines) && len(patchKept.order) > 1 {
		old := patchKept.order[0]
		patchKept.order = patchKept.order[1:]
		if o := patchKept.m[old]; o != nil {
			for _, pg := range o.pages {
				patchKept.lines -= pg.lines
			}
		}
		delete(patchKept.m, old)
	}
}

// PullPatches reads pull request number's added lines: per file the lines
// it adds with their numbers in the new file, and whether the patch was
// cut. At most 300 files are read (3 reads); with more, Complete is false.
// A page GitHub says is unchanged (304) is answered from the last read.
// Errors never carry patch text. Read it when the head or the rules in
// force change, never on a timer.
func (c *Client) PullPatches(ctx context.Context, owner, name string, number int) (codehost.Patches, error) {
	if !ValidRepo(owner, name) {
		return codehost.Patches{}, fmt.Errorf("github: bad repository %q/%q", owner, name)
	}
	key := patchKey(c, owner, name, number)
	out := codehost.Patches{Complete: true}
	for page := 0; page < pullPatchFiles/pullPatchPage; page++ {
		pg, err := c.patchPage(ctx, key, owner, name, number, page)
		if err != nil {
			return codehost.Patches{}, err
		}
		out.Files = append(out.Files, pg.files...)
		if len(pg.files) < pullPatchPage {
			return out, nil
		}
		if page == pullPatchFiles/pullPatchPage-1 && pg.more {
			out.Complete = false
		}
	}
	return out, nil
}

func (c *Client) patchPage(ctx context.Context, key, owner, name string, number, page int) (patchPage, error) {
	path := fmt.Sprintf("%s/pulls/%d/files?per_page=%d&page=%d", repoPath(owner, name), number, pullPatchPage, page+1)
	if err := c.before(ctx, path); err != nil {
		return patchPage{}, err
	}
	req, err := c.newRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return patchPage{}, err
	}
	kept, have := patchGet(key, page)
	if have && kept.etag != "" {
		req.Header.Set("If-None-Match", kept.etag)
	}
	release, err := c.acquire(ctx, path)
	if err != nil {
		return patchPage{}, err
	}
	defer release()
	resp, err := c.roundTrip(ctx, c.infoFor(path), req)
	if err != nil {
		return patchPage{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified && have && kept.etag != "" {
		c.after(ctx, path, resp, nil)
		return kept, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		// The body of an error isn't a patch, but it isn't passed on
		// either: the status says enough.
		buf, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		if lerr := c.after(ctx, path, resp, buf); lerr != nil {
			return patchPage{}, lerr
		}
		return patchPage{}, &Error{Status: resp.StatusCode, Path: path}
	}
	c.after(ctx, path, resp, nil)
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxPatchPage+1))
	if err != nil {
		return patchPage{}, err
	}
	if len(body) > maxPatchPage {
		return patchPage{}, fmt.Errorf("github: %s answered more than the size Mergepace reads", path)
	}
	files, err := parsePatchPage(body)
	if err != nil {
		return patchPage{}, err
	}
	pg := patchPage{etag: resp.Header.Get("ETag"), files: files, more: linkHasNext(resp.Header.Get("Link"))}
	for _, f := range files {
		pg.lines += 1 + len(f.Added)
	}
	if pg.etag != "" {
		patchPut(key, page, pg)
	}
	return pg, nil
}

// parsePatchPage decodes one page of the pull files list into added lines.
// The decode error is replaced by a fixed one: a json error can quote text.
func parsePatchPage(body []byte) ([]codehost.FilePatch, error) {
	var batch []struct {
		Filename         string `json:"filename"`
		PreviousFilename string `json:"previous_filename"`
		Status           string `json:"status"`
		Additions        int    `json:"additions"`
		Deletions        int    `json:"deletions"`
		Changes          int    `json:"changes"`
		Patch            string `json:"patch"`
	}
	if err := json.Unmarshal(body, &batch); err != nil {
		return nil, fmt.Errorf("github: the pull request's files came back in a form Mergepace can't read")
	}
	out := make([]codehost.FilePatch, 0, len(batch))
	for _, f := range batch {
		fp := codehost.FilePatch{Path: f.Filename, Additions: max(f.Additions, 0), Deletions: max(f.Deletions, 0)}
		if f.PreviousFilename != f.Filename {
			fp.Previous = f.PreviousFilename
		}
		switch {
		case f.Patch == "":
			// No patch: binary, a pure rename or removal (nothing added),
			// or a diff too large for the host. Changes without a patch
			// means the lines are missing.
			fp.Cut = f.Changes > 0 && f.Status != "removed"
		default:
			fp.Added, fp.Cut = addedLines(f.Patch)
		}
		out = append(out, fp)
	}
	return out, nil
}

// addedLines reads a unified-diff patch (the hunks, no file header): the
// added lines with their new line numbers. cut is true when a hunk ends
// before the line counts its header gave, or a line isn't diff text.
func addedLines(patch string) (added []codehost.AddedLine, cut bool) {
	var oldLeft, newLeft, newLine int
	inHunk := false
	for line := range strings.SplitSeq(patch, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "@@ ") && (!inHunk || (oldLeft <= 0 && newLeft <= 0)) {
			o, n, start, ok := hunkHeader(line)
			if !ok {
				return added, true
			}
			oldLeft, newLeft, newLine, inHunk = o, n, start, true
			continue
		}
		if !inHunk {
			if line == "" {
				continue
			}
			return added, true
		}
		switch {
		case strings.HasPrefix(line, "\\"):
			// "\ No newline at end of file"
		case strings.HasPrefix(line, "+"):
			added = append(added, codehost.AddedLine{Line: newLine, Text: line[1:]})
			newLine++
			newLeft--
		case strings.HasPrefix(line, "-"):
			oldLeft--
		case strings.HasPrefix(line, " ") || line == "":
			newLine++
			newLeft--
			oldLeft--
		default:
			return added, true
		}
	}
	return added, inHunk && (oldLeft > 0 || newLeft > 0)
}

// hunkHeader reads "@@ -a[,b] +c[,d] @@": b and d (default 1) and c.
func hunkHeader(h string) (oldN, newN, newStart int, ok bool) {
	rest := strings.TrimPrefix(h, "@@ ")
	end := strings.Index(rest, " @@")
	if end < 0 {
		return 0, 0, 0, false
	}
	parts := strings.Fields(rest[:end])
	if len(parts) != 2 || !strings.HasPrefix(parts[0], "-") || !strings.HasPrefix(parts[1], "+") {
		return 0, 0, 0, false
	}
	_, oldN, ok1 := rangeOf(parts[0][1:])
	newStart, newN, ok2 := rangeOf(parts[1][1:])
	return oldN, newN, newStart, ok1 && ok2
}

func rangeOf(s string) (start, n int, ok bool) {
	a, b, hasN := strings.Cut(s, ",")
	start, err := strconv.Atoi(a)
	if err != nil || start < 0 {
		return 0, 0, false
	}
	n = 1
	if hasN {
		if n, err = strconv.Atoi(b); err != nil || n < 0 {
			return 0, 0, false
		}
	}
	return start, n, true
}

// linkHasNext reports whether a Link header names a next page.
func linkHasNext(link string) bool {
	for part := range strings.SplitSeq(link, ",") {
		if strings.Contains(part, `rel="next"`) {
			return true
		}
	}
	return false
}
