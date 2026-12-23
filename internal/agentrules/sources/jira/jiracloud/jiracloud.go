// Package jiracloud holds what the Jira adapters share (the doc source and
// the task source): the check of a site's address and the reader of Jira's
// document format.
package jiracloud

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/integration"
)

// Site checks the Jira site address: a public https address
// (integration.CheckPublicURLAs, the same rule as the calls) with nothing
// after the name.
func Site(v string) (string, error) {
	v = strings.TrimSpace(v)
	if err := integration.CheckPublicURLAs(v, integration.URLWords{Address: "the Jira site address", Example: "https://acme.atlassian.net", Sentence: true}); err != nil {
		return "", err
	}
	u, _ := url.Parse(v) // CheckPublicURLAs read it
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery {
		return "", errors.New("Give the address of your Jira site, like https://acme.atlassian.net, with nothing after the name.")
	}
	return "https://" + u.Host, nil
}

// CheckSite is a site option's check: Site.
func CheckSite(v string) error {
	_, err := Site(v)
	return err
}

// adfNode is one node of Jira's document format.
type adfNode struct {
	Type    string         `json:"type"`
	Text    string         `json:"text"`
	Attrs   map[string]any `json:"attrs"`
	Content []adfNode      `json:"content"`
}

// maxADFDepth stops a document nested without end.
const maxADFDepth = 30

// Text turns a description in Jira's document format into Markdown:
// headings, lists, code, quotes and tables are kept; images, files and
// anything it doesn't know are dropped. "" when it can't read it.
func Text(raw json.RawMessage) string {
	var doc adfNode
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	return strings.TrimSpace(strings.Join(adfBlocks(doc.Content, 0), "\n\n"))
}

// adfBlocks renders block nodes, each as text that may span lines.
func adfBlocks(nodes []adfNode, depth int) []string {
	if depth > maxADFDepth {
		return nil
	}
	var out []string
	for _, n := range nodes {
		var s string
		switch n.Type {
		case "paragraph":
			s = adfInline(n.Content)
		case "heading":
			level := 1
			if f, ok := n.Attrs["level"].(float64); ok && f >= 1 && f <= 6 {
				level = int(f)
			}
			s = strings.Repeat("#", level) + " " + adfInline(n.Content)
		case "bulletList", "orderedList":
			s = adfList(n, depth)
		case "codeBlock":
			s = "```\n" + adfInline(n.Content) + "\n```"
		case "blockquote":
			s = "> " + strings.ReplaceAll(strings.Join(adfBlocks(n.Content, depth+1), "\n\n"), "\n", "\n> ")
		case "rule":
			s = "---"
		case "table":
			s = adfTable(n, depth)
		case "panel", "expand", "nestedExpand":
			s = strings.Join(adfBlocks(n.Content, depth+1), "\n\n")
		}
		if strings.TrimSpace(s) != "" {
			out = append(out, s)
		}
	}
	return out
}

func adfList(n adfNode, depth int) string {
	var lines []string
	for i, item := range n.Content {
		marker := "- "
		if n.Type == "orderedList" {
			marker = fmt.Sprintf("%d. ", i+1)
		}
		parts := adfBlocks(item.Content, depth+1)
		if len(parts) == 0 {
			continue
		}
		// Every line after the first sits under the marker.
		text := strings.ReplaceAll(strings.Join(parts, "\n"), "\n", "\n  ")
		lines = append(lines, marker+text)
	}
	return strings.Join(lines, "\n")
}

func adfTable(n adfNode, depth int) string {
	var rows [][]string
	for _, row := range n.Content {
		var cells []string
		for _, c := range row.Content {
			text := strings.Join(adfBlocks(c.Content, depth+1), " ")
			text = strings.ReplaceAll(strings.Join(strings.Fields(text), " "), "|", `\|`)
			cells = append(cells, text)
		}
		if len(cells) > 0 {
			rows = append(rows, cells)
		}
	}
	if len(rows) == 0 {
		return ""
	}
	width := 0
	for _, r := range rows {
		width = max(width, len(r))
	}
	line := func(r []string) string {
		for len(r) < width {
			r = append(r, "")
		}
		return "| " + strings.Join(r, " | ") + " |"
	}
	out := []string{line(rows[0]), "|" + strings.Repeat(" --- |", width)}
	for _, r := range rows[1:] {
		out = append(out, line(r))
	}
	return strings.Join(out, "\n")
}

// adfInline renders the text of inline nodes. Media, which the issue's
// files and images are, is dropped.
func adfInline(nodes []adfNode) string {
	var b strings.Builder
	for _, n := range nodes {
		switch n.Type {
		case "text":
			b.WriteString(n.Text)
		case "hardBreak":
			b.WriteString("\n")
		case "mention", "emoji", "status":
			if t, ok := n.Attrs["text"].(string); ok {
				b.WriteString(t)
			}
		case "inlineCard":
			if u, ok := n.Attrs["url"].(string); ok {
				b.WriteString(u)
			}
		}
	}
	return b.String()
}
