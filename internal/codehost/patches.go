package codehost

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
}

// Patches is a pull request's added lines.
type Patches struct {
	Files []FilePatch
	// Complete is false when the pull request has more files than
	// are read: files past them are missing, so a rule fails closed.
	Complete bool
}
