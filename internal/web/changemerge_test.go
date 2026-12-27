package web

import (
	"html"
)

// htmlText is s as the page writes it.
func htmlText(s string) string { return html.EscapeString(s) }
