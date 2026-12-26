package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/attachments"
)

// A handed-out task's files are kept by name and type, in place of what
// was kept before, and read back for the task and for the stats.
func TestAttachedFiles(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	files := []attachments.File{{Name: "login.png", Kind: attachments.Picture}, {Name: "spec.docx", Kind: attachments.Word}}
	if err := db.SaveAttached(ctx, "Acme/App", attachments.Saved{Task: "#5", At: at, Author: attachments.Writer, Files: files}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveAttached(ctx, "acme/app", attachments.Saved{Task: "#6", At: at.Add(time.Hour), Author: attachments.NotWriter}); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.Attached(ctx, "acme/app", "#5")
	if err != nil || !ok {
		t.Fatalf("Attached: %v %v", ok, err)
	}
	if want := (attachments.Saved{Task: "#5", At: at, Author: attachments.Writer, Files: files}); !reflect.DeepEqual(got, want) {
		t.Errorf("Attached = %+v, want %+v", got, want)
	}
	if _, ok, err := db.Attached(ctx, "acme/app", "#7"); ok || err != nil {
		t.Errorf("a task never handed out: %v %v", ok, err)
	}

	// Handed out again with a changed text: its files are the new ones.
	if err := db.SaveAttached(ctx, "acme/app", attachments.Saved{Task: "#5", At: at.Add(2 * time.Hour), Author: attachments.Unknown,
		Files: []attachments.File{{Name: "a\nb.txt", Kind: "exe"}}}); err != nil {
		t.Fatal(err)
	}
	since, err := db.AttachedSince(ctx, "acme/app", at)
	if err != nil {
		t.Fatal(err)
	}
	if len(since) != 2 || since[0].Task != "#5" || since[1].Task != "#6" {
		t.Fatalf("AttachedSince = %+v, want #5 then #6", since)
	}
	if f := since[0].Files; len(f) != 1 || f[0] != (attachments.File{Name: "a b.txt", Kind: attachments.Other}) || since[0].Author != attachments.Unknown {
		t.Errorf("#5 after the change: %+v", since[0])
	}
	if len(since[1].Files) != 0 || since[1].Author != attachments.NotWriter {
		t.Errorf("#6 with no file: %+v", since[1])
	}
	if later, err := db.AttachedSince(ctx, "acme/app", at.Add(90*time.Minute)); err != nil || len(later) != 1 {
		t.Errorf("AttachedSince later: %+v %v", later, err)
	}
}

// At most attachments.MaxKept files are kept for a task, the rest counted;
// tasks older than attachedKeep go.
func TestAttachedFilesLimits(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	many := make([]attachments.File, attachments.MaxKept+4)
	for i := range many {
		many[i] = attachments.File{Name: strings.Repeat("x", i+1) + ".png", Kind: attachments.Picture}
	}
	if err := db.SaveAttached(ctx, "acme/app", attachments.Saved{Task: "#1", At: at, Author: attachments.Writer, Files: many}); err != nil {
		t.Fatal(err)
	}
	got, _, err := db.Attached(ctx, "acme/app", "#1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Files) != attachments.MaxKept || got.More != 4 || got.Count() != len(many) {
		t.Errorf("kept %d files and %d more, want %d and 4", len(got.Files), got.More, attachments.MaxKept)
	}
	if err := db.SaveAttached(ctx, "acme/app", attachments.Saved{Task: "#2", At: at.Add(attachedKeep + time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.Attached(ctx, "acme/app", "#1"); ok || err != nil {
		t.Errorf("a task past attachedKeep is still kept: %v %v", ok, err)
	}
	var left int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM attached_files WHERE repo = 'acme/app'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d files left of the dropped task (%v)", left, err)
	}
	if err := db.SaveAttached(ctx, "", attachments.Saved{Task: "#1", At: at}); err == nil {
		t.Error("saved with no repository")
	}
}
