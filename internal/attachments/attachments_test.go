package attachments

import (
	"strings"
	"testing"
)

func TestKindOf(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]Kind{
		"login.PNG": Picture, "a.jpeg": Picture, "notes.md": Text, "run.log": Text, "data.csv": Text,
		"spec.docx": Word, "old.doc": Word, "report.pdf": PDF, "build.zip": Other, "video.mp4": Other,
		"setup.exe": Other, "noending": Other, "": Other, "png": Other,
	} {
		if got := KindOf(name); got != want {
			t.Errorf("KindOf(%q) = %q, want %q", name, got, want)
		}
	}
}

// A name is cut to 100 characters, with no line breaks or hidden
// characters.
func TestCleanName(t *testing.T) {
	t.Parallel()
	cleaned := map[string]string{
		"login.png":               "login.png",
		"  two\n\nlines\r\n.png ": "two lines .png",
		"zero\u200bwidth\u202eflip\u0007bell\u2028sep.txt": "zerowidthflipbellsep.txt",
		"tab\there": "tab here",
		"\n\n":      "",
	}
	for in, want := range cleaned {
		if got := CleanName(in); got != want {
			t.Errorf("CleanName(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("é", 120)
	if got := CleanName(long); len([]rune(got)) != MaxName {
		t.Errorf("CleanName of 120 characters is %d long, want %d", len([]rune(got)), MaxName)
	}
	spaced := strings.Repeat("a ", 80)
	if got := CleanName(spaced); len([]rune(got)) > MaxName || strings.HasSuffix(got, " ") {
		t.Errorf("CleanName(%q) = %q: longer than %d or ends in a space", spaced, got, MaxName)
	}
}

func TestNewFile(t *testing.T) {
	t.Parallel()
	if f := NewFile("Image", Picture); f != (File{Name: "Image", Kind: Picture}) {
		t.Errorf("a picture's address with a name of no ending: %+v", f)
	}
	if f := NewFile("", Picture); f != (File{Name: "unnamed picture", Kind: Picture}) {
		t.Errorf("no name: %+v", f)
	}
	if f := NewFile("a.zip", ""); f.Kind != Other {
		t.Errorf("a ZIP: %+v", f)
	}
}

// Agents are told at most 10 names, with their types, and that Mergepace
// can't show the files yet.
func TestAgentLine(t *testing.T) {
	t.Parallel()
	if got := AgentLine(nil, 0); got != "" {
		t.Errorf("no files: %q, want none", got)
	}
	got := AgentLine([]File{{"login.png", Picture}, {"spec.docx", Word}}, 0)
	want := "Attached files: login.png (picture), spec.docx (Word file). Mergepace can't show these yet: ask a person if you need one."
	if got != want {
		t.Errorf("AgentLine = %q, want %q", got, want)
	}
	var many []File
	for i := range 12 {
		many = append(many, File{Name: "f" + string(rune('a'+i)) + ".txt", Kind: Text})
	}
	got = AgentLine(many, 3)
	if strings.Contains(got, "fk.txt") || !strings.Contains(got, "fj.txt") || !strings.Contains(got, "and 5 more") {
		t.Errorf("12 files and 3 more: %q, want the first 10 and \"and 5 more\"", got)
	}
}

func TestPageLine(t *testing.T) {
	t.Parallel()
	if got := PageLine(nil, 0); got != "" {
		t.Errorf("no files: %q", got)
	}
	if got := PageLine([]File{{"login.png", Picture}}, 0); got != "1 file: login.png" {
		t.Errorf("one file: %q", got)
	}
	if got := PageLine([]File{{"a.png", Picture}, {"b.pdf", PDF}}, 1); got != "3 files: a.png, b.pdf and 1 more" {
		t.Errorf("three files: %q", got)
	}
}

func TestLimitAndAuthor(t *testing.T) {
	t.Parallel()
	files := make([]File, MaxKept+7)
	kept, more := Limit(files)
	if len(kept) != MaxKept || more != 7 {
		t.Errorf("Limit kept %d and %d more, want %d and 7", len(kept), more, MaxKept)
	}
	if (Saved{Files: kept, More: more}).Count() != MaxKept+7 {
		t.Error("Count leaves out the files past MaxKept")
	}
	for s, want := range map[string]Author{"writer": Writer, "not_writer": NotWriter, "": Unknown, "admin": Unknown} {
		if got := AuthorOf(s); got != want {
			t.Errorf("AuthorOf(%q) = %q, want %q", s, got, want)
		}
	}
	if Unknown.CanWrite() || NotWriter.CanWrite() || !Writer.CanWrite() {
		t.Error("only Writer writes")
	}
	if !Picture.Known() || Kind("exe").Known() {
		t.Error("Known")
	}
}
