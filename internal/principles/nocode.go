package principles

import (
	"path"
	"slices"
	"strings"
)

// What holds no code in any language: documents, pictures and other media,
// and settings and data. code_without_tests has nothing to ask about them;
// any other file whose tests it doesn't know may be code, so a reviewer
// answers (AskReviewer). A file missing here only costs a review; one here
// that holds code would pass unseen, so scripts, styles, templates and
// build files stay out.
var (
	noCodeEndings = []string{
		".md", ".mdx", ".markdown", ".rst", ".adoc", ".asciidoc", ".txt", ".pdf", ".rtf", ".doc", ".docx", ".odt",
		".png", ".jpg", ".jpeg", ".gif", ".svg", ".webp", ".avif", ".bmp", ".ico", ".mp3", ".mp4", ".webm", ".woff", ".woff2", ".ttf", ".otf",
		".json", ".jsonc", ".json5", ".yml", ".yaml", ".toml", ".ini", ".cfg", ".conf", ".properties", ".env", ".xml", ".csv", ".tsv", ".lock", ".po", ".pot",
	}
	noCodeNames = []string{
		"readme", "license", "licence", "copying", "notice", "authors", "contributors", "changelog", "version", "codeowners",
		"go.mod", "go.sum", "go.work", "go.work.sum",
		".gitignore", ".gitattributes", ".gitmodules", ".gitkeep", ".mailmap", ".dockerignore", ".editorconfig", ".npmrc", ".nvmrc",
	}
)

// holdsNoCode reports whether the file at p holds no code, whatever the
// language, by its name.
func holdsNoCode(p string) bool {
	base := strings.ToLower(path.Base(p))
	return base != "cmakelists.txt" && (slices.Contains(noCodeNames, base) || slices.Contains(noCodeEndings, path.Ext(base)))
}
