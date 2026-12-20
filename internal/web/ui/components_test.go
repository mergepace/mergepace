package ui

import (
	"html/template"
	"testing"
)

func TestPostActionPairs(t *testing.T) {
	t.Parallel()
	a := PostAction("Undo", "/u", "id", "7", "odd")
	if a.Label != "Undo" || a.Post != "/u" || len(a.Fields) != 1 || a.Fields[0] != (Field{Name: "id", Value: "7"}) {
		t.Errorf("action = %+v", a)
	}
}

func TestFormActionAndNotices(t *testing.T) {
	t.Parallel()
	a := FormAction("Use it", "f", "choice", "use")
	if a.Form != "f" || a.Name != "choice" || a.Value != "use" || a.Post != "" {
		t.Errorf("action = %+v", a)
	}
	if n := ToneNotice(ToneBad, "No.", a); n.Tone != ToneBad || n.Text != "No." || n.Action != a {
		t.Errorf("notice = %+v", n)
	}
	if s := SavedNote("x", a); s.What != "x" || s.Undo != a {
		t.Errorf("saved = %+v", s)
	}
	l := LooserAsk("l1", a, nil, "Two", "Three")
	if l.ID != "l1" || len(l.Lines) != 2 || l.Use != a || l.Keep != nil {
		t.Errorf("looser = %+v", l)
	}
	m := Msg{}
	if m.Warn("w").Tone != ToneWarn || m.Bad("b").Tone != ToneBad || m.Notice("n").Tone != "" || m.Empty("e").Text != "e" {
		t.Error("Msg builds the wrong tone or text")
	}
}

func TestActionIn(t *testing.T) {
	t.Parallel()
	post := &Action{Label: "Go", Post: "/go"}
	if got := post.In("#x"); got.Include != "#x" || post.Include != "" {
		t.Errorf("In must copy: got %q, original %q", got.Include, post.Include)
	}
	own := &Action{Post: "/go", Include: "#mine"}
	if own.In("#x") != own {
		t.Error("an action with its own include is kept")
	}
	link := &Action{Href: "/o"}
	if link.In("#x") != link {
		t.Error("a link takes no include")
	}
	if (*Action)(nil).In("#x") != nil {
		t.Error("nil stays nil")
	}
}

func TestTableHelpers(t *testing.T) {
	t.Parallel()
	tb := &Table{Head: []string{"Agent", "Merged"}, Num: []int{1}}
	if tb.IsNum(0) || !tb.IsNum(1) || tb.Cell(1) != "Merged" || tb.Cell(5) != "" {
		t.Error("table column helpers are wrong")
	}
}

func TestCellsEscape(t *testing.T) {
	t.Parallel()
	if got := CellText("<b>&"); got != "&lt;b&gt;&amp;" {
		t.Errorf("CellText = %q", got)
	}
	if got := CellBold("<i>"); got != "<strong>&lt;i&gt;</strong>" {
		t.Errorf("CellBold = %q", got)
	}
	if got := CellLink(`/a"b`, "<x>", true); got != `<a href="/a&#34;b" rel="noopener noreferrer">&lt;x&gt;</a>` {
		t.Errorf("CellLink = %q", got)
	}
	if got := CellLink("/a", "x", false); got != `<a href="/a">x</a>` {
		t.Errorf("CellLink = %q", got)
	}
	if got := Cells(CellText("a"), CellText("b")); got != template.HTML("ab") {
		t.Errorf("Cells = %q", got)
	}
	rows := TextRows([][]string{{"a<", "b"}})
	if len(rows) != 1 || rows[0][0] != "a&lt;" || rows[0][1] != "b" {
		t.Errorf("TextRows = %v", rows)
	}
}

func TestHTMLList(t *testing.T) {
	t.Parallel()
	if HTMLList(nil) != "" {
		t.Error("no lines, no list")
	}
	if got := HTMLList([]string{"a<b"}); got != `<ul class="list"><li>a&lt;b</li></ul>` {
		t.Errorf("HTMLList = %q", got)
	}
}

// HTMLLinks draws the shared list with each line a link, escaping both its
// words and its address; no links, nothing.
func TestHTMLLinks(t *testing.T) {
	t.Parallel()
	got := string(HTMLLinks([]Link{{Label: "Pro <b>", Href: "/plans/upgrade?plan=pro&repo=a%2Fb"}}))
	want := `<ul class="list"><li><a href="/plans/upgrade?plan=pro&amp;repo=a%2Fb">Pro &lt;b&gt;</a></li></ul>`
	if got != want {
		t.Fatalf("HTMLLinks = %s; want %s", got, want)
	}
	if HTMLLinks(nil) != "" {
		t.Fatal("no links should draw nothing")
	}
}
