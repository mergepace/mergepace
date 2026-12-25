package codehost

import (
	"strconv"
	"strings"
)

// AddedLine is a line a pull request adds, with its number in the new file.
type AddedLine struct {
	Line int
	Text string
}

// FilePatch is what one changed file adds.
type FilePatch struct {
	Path string
	// Previous is a renamed file's old name ("" when it wasn't renamed).
	Previous string
	// Additions and Deletions are the file's lines added and deleted, as
	// the host counts them (also when its patch was cut or left out).
	Additions, Deletions int
	Added                []AddedLine
	// Cut: the host left the patch out or cut it short, so Added may miss
	// lines. A rule that needs every added line treats it as a match
	// failure (fail closed).
	Cut bool
	// Link: the path is, or was, a pointer to another repository's commit (a
	// submodule), where the host says so.
	Link bool
}

// Patches is a pull request's added lines.
type Patches struct {
	Files []FilePatch
	// Complete is false when the pull request has more files than
	// are read: files past them are missing, so a rule fails closed.
	Complete bool
}

// AddedLines reads a unified-diff patch (the hunks, no file header): the
// added lines with their new line numbers, and how many it removes. cut is true when a hunk ends
// before the line counts its header gave, or a line isn't diff text.
func AddedLines(patch string) (added []AddedLine, removed int, cut bool) {
	var oldLeft, newLeft, newLine int
	inHunk := false
	for line := range strings.SplitSeq(patch, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "@@ ") && (!inHunk || (oldLeft <= 0 && newLeft <= 0)) {
			o, n, start, ok := hunkHeader(line)
			if !ok {
				return added, removed, true
			}
			oldLeft, newLeft, newLine, inHunk = o, n, start, true
			continue
		}
		if !inHunk {
			if line == "" {
				continue
			}
			return added, removed, true
		}
		switch {
		case strings.HasPrefix(line, "\\"):
			// "\ No newline at end of file"
		case strings.HasPrefix(line, "+"):
			added = append(added, AddedLine{Line: newLine, Text: line[1:]})
			newLine++
			newLeft--
		case strings.HasPrefix(line, "-"):
			removed++
			oldLeft--
		case strings.HasPrefix(line, " ") || line == "":
			newLine++
			newLeft--
			oldLeft--
		default:
			return added, removed, true
		}
	}
	return added, removed, inHunk && (oldLeft > 0 || newLeft > 0)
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
