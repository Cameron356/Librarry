package queue_test

import (
	"path/filepath"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/queue"
)

func TestAddAndKey(t *testing.T) {
	td := t.TempDir()
	q := filepath.Join(td, "queue.json")
	it, err := queue.AddItem(q, "S", "03", "T", "Doe, Jane", "")
	if err != nil {
		t.Fatal(err)
	}
	if it["author"] != "Jane Doe" {
		t.Fatalf("author=%v", it["author"])
	}
	if it["num"] != "03" {
		t.Fatalf("num=%v", it["num"])
	}
	if queue.ItemKey(it) != "S|T" {
		t.Fatalf("key=%q", queue.ItemKey(it))
	}
	list, _ := queue.LoadQueue(q)
	if len(list) != 1 {
		t.Fatalf("len=%d", len(list))
	}
	if _, err := queue.AddItem(q, "S", "3", "T", "Jane Doe", ""); err != nil {
		t.Fatal(err)
	}
	list, _ = queue.LoadQueue(q)
	if len(list) != 1 {
		t.Fatalf("expected replace, len=%d", len(list))
	}
}

func TestAuthorNormalize(t *testing.T) {
	if got := config.NormalizeAuthor("Kinney, Jeff"); got != "Jeff Kinney" {
		t.Fatalf("got %q", got)
	}
	if got := config.NormalizeAuthor("Jeff Kinney"); got != "Jeff Kinney" {
		t.Fatalf("got %q", got)
	}
}
