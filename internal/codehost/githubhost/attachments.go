package githubhost

// The files attached to an issue's text on GitHub (attachments design,
// build step 1): found from the text Mergepace already read, by GitHub's
// own file addresses only. No file is opened, nothing is read from GitHub,
// and no other link counts.
//
// GitHub keeps what people attach at these addresses, on the issue's own
// host (github.com, or a GitHub Enterprise server):
//
//   - /user-attachments/files/<id>/<name>: a file, named in its address;
//   - /user-attachments/assets/<id>: a picture or a video, named only by
//     the text around its link ("![login.png](…)", <img alt="…">);
//   - /<owner>/<repo>/files/<id>/<name> and /<owner>/<repo>/assets/<id>/…:
//     the same, as GitHub wrote them before;
//
// and, for github.com, pictures on user-images.githubusercontent.com and
// private-user-images.githubusercontent.com.

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/mergepace/mergepace/internal/attachments"
)

// maxAttachmentText is the most of an issue's text read for its files:
// GitHub keeps at most 65,536 characters, so this is all of it.
const maxAttachmentText = 256 << 10

// linkPattern finds the links in a text: what follows ends at a space, a
// quote, a bracket or an angle bracket.
var linkPattern = regexp.MustCompile("https?://[^\\s<>\"'`()\\[\\]]+")

// altPattern is an HTML tag's alt text.
var altPattern = regexp.MustCompile(`(?i)\balt\s*=\s*"([^"]*)"`)

// pictureHosts are the hosts that hold only pictures people attached on
// github.com.
var pictureHosts = map[string]bool{
	"user-images.githubusercontent.com":         true,
	"private-user-images.githubusercontent.com": true,
}

// FindAttachments is the files body, an issue's text at issueURL, links
// to at GitHub's own file addresses, in the order they appear, each once.
// Every other link is left out, and so is every link when issueURL isn't
// an address on a host.
func FindAttachments(body, issueURL string) []attachments.File {
	u, err := url.Parse(issueURL)
	if err != nil || u.Host == "" {
		return nil
	}
	host := strings.ToLower(u.Host)
	if len(body) > maxAttachmentText {
		body = body[:maxAttachmentText]
	}
	var out []attachments.File
	seen := map[string]bool{}
	for _, at := range linkPattern.FindAllStringIndex(body, -1) {
		link := strings.TrimRight(body[at[0]:at[1]], ".,;:!?")
		name, fallback, ok := attachmentAt(link, host)
		if !ok || seen[link] {
			continue
		}
		seen[link] = true
		if name == "" {
			name = labelBefore(body, at[0])
		}
		out = append(out, attachments.NewFile(name, fallback))
	}
	return out
}

// attachmentAt says whether link is one of GitHub's file addresses on
// host (ok), with the file's name when the address holds it and the kind
// to count when its name says nothing.
func attachmentAt(link, host string) (name string, fallback attachments.Kind, ok bool) {
	u, err := url.Parse(link)
	if err != nil || u.User != nil {
		return "", "", false
	}
	h := strings.ToLower(u.Host)
	parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
	if host == "github.com" && pictureHosts[h] {
		return "", attachments.Picture, len(parts) >= 2
	}
	if h != host {
		return "", "", false
	}
	switch {
	case len(parts) == 4 && parts[0] == "user-attachments" && parts[1] == "files" && digits(parts[2]):
		return unescaped(parts[3]), attachments.Other, true
	case len(parts) == 3 && parts[0] == "user-attachments" && parts[1] == "assets" && parts[2] != "":
		return "", attachments.Picture, true
	case len(parts) == 5 && parts[2] == "files" && digits(parts[3]) && parts[0] != "" && parts[1] != "":
		return unescaped(parts[4]), attachments.Other, true
	case len(parts) == 5 && parts[2] == "assets" && digits(parts[3]) && parts[0] != "" && parts[1] != "":
		return "", attachments.Picture, true
	}
	return "", "", false
}

// labelBefore is the name the text gives the link starting at at: a
// Markdown link's or picture's text ("![login.png](…)") or the alt text
// of the HTML tag it sits in; "" when there is none.
func labelBefore(body string, at int) string {
	before := body[:at]
	if t := strings.TrimRight(before, "<"); strings.HasSuffix(t, "](") {
		t = strings.TrimSuffix(t, "](")
		if open := strings.LastIndexAny(t, "[\n"); open >= 0 && t[open] == '[' && len(t)-open <= 2*attachments.MaxName+1 {
			return t[open+1:]
		}
		return ""
	}
	open := strings.LastIndexByte(before, '<')
	if open < 0 || strings.ContainsRune(before[open:], '>') {
		return ""
	}
	end := strings.IndexByte(body[at:], '>')
	if end < 0 {
		return ""
	}
	if m := altPattern.FindStringSubmatch(body[open : at+end]); m != nil {
		return m[1]
	}
	return ""
}

// digits says whether s is a number.
func digits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// unescaped is a name in an address, with its escapes read ("%20" is a
// space); as written when it can't be read.
func unescaped(s string) string {
	if u, err := url.PathUnescape(s); err == nil {
		return u
	}
	return s
}
