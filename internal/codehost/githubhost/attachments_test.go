package githubhost

import (
	"reflect"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/attachments"
)

func TestFindAttachments(t *testing.T) {
	t.Parallel()
	const issue = "https://github.com/acme/app/issues/12"
	for _, c := range []struct {
		name, body, url string
		want            []attachments.File
	}{
		{
			name: "pictures and files GitHub keeps",
			body: "See ![login.png](https://github.com/user-attachments/assets/1a2b-3c4d)\n" +
				`<img width="300" alt="Screenshot 2026-12-01" src="https://github.com/user-attachments/assets/5e6f" />` + "\n" +
				"[spec.docx](https://github.com/user-attachments/files/123/spec.docx) and https://github.com/user-attachments/files/124/run%20log.txt.\n" +
				"Old: https://github.com/acme/app/files/77/old.pdf ![x](https://user-images.githubusercontent.com/9/abc.png)",
			url: issue,
			want: []attachments.File{
				{Name: "login.png", Kind: attachments.Picture},
				{Name: "Screenshot 2026-12-01", Kind: attachments.Picture},
				{Name: "spec.docx", Kind: attachments.Word},
				{Name: "run log.txt", Kind: attachments.Text},
				{Name: "old.pdf", Kind: attachments.PDF},
				{Name: "x", Kind: attachments.Picture},
			},
		},
		{
			name: "no other link counts",
			body: "https://example.com/user-attachments/files/1/evil.zip https://github.com/acme/app/pull/3 " +
				"https://github.com/user-attachments/files/x/notanumber.zip https://github.com.evil.example/user-attachments/files/1/a.png " +
				"https://evil@github.com/user-attachments/files/1/a.png",
			url: issue,
		},
		{
			name: "each link once, and a ZIP is another type",
			body: "https://github.com/user-attachments/files/5/build.zip https://github.com/user-attachments/files/5/build.zip",
			url:  issue,
			want: []attachments.File{{Name: "build.zip", Kind: attachments.Other}},
		},
		{
			name: "an Enterprise server's own host only",
			body: "https://ghe.example.com/user-attachments/files/9/a.csv https://github.com/user-attachments/files/9/b.csv " +
				"https://user-images.githubusercontent.com/9/c.png",
			url:  "https://ghe.example.com/acme/app/issues/1",
			want: []attachments.File{{Name: "a.csv", Kind: attachments.Text}},
		},
		{
			name: "a picture with no name",
			body: "https://github.com/user-attachments/assets/77",
			url:  issue,
			want: []attachments.File{{Name: "unnamed picture", Kind: attachments.Picture}},
		},
		{
			name: "no issue address, nothing",
			body: "https://github.com/user-attachments/files/1/a.png",
			url:  "",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if got := FindAttachments(c.body, c.url); !reflect.DeepEqual(got, c.want) {
				t.Errorf("FindAttachments = %+v, want %+v", got, c.want)
			}
		})
	}
}

// A name from the text is outside text: its line breaks and hidden
// characters go and it is cut to 100 characters.
func TestFindAttachmentsCleansNames(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 150) + ".png"
	body := "<img alt=\"evil\u202e\u200bname\" src=\"https://github.com/user-attachments/assets/1\">" +
		"[" + long + "](https://github.com/user-attachments/assets/2)"
	got := FindAttachments(body, "https://github.com/acme/app/issues/1")
	if len(got) != 2 {
		t.Fatalf("got %+v, want 2 files", got)
	}
	if got[0].Name != "evilname" {
		t.Errorf("name %q, want the hidden characters taken out", got[0].Name)
	}
	if n := len([]rune(got[1].Name)); n != attachments.MaxName {
		t.Errorf("name of %d characters, want %d", n, attachments.MaxName)
	}
}
