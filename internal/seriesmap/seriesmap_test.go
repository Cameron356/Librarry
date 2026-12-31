package seriesmap_test

import (
	"sort"
	"testing"

	"github.com/Cameron356/librarry/internal/seriesmap"
)

func TestEntryAndLongestFirst(t *testing.T) {
	item := map[string]any{
		"series": "The Shadow Saga", "num": "2",
		"title": "Shadow of the Hegemon", "author": "Orson Scott Card",
	}
	e := seriesmap.BuildEntry(item)
	if e["dst"] != "Orson Scott Card/The Shadow Saga" {
		t.Fatalf("dst=%v", e["dst"])
	}
	if e["filename"] != "The Shadow Saga 02 - Shadow of the Hegemon - Orson Scott Card" {
		t.Fatalf("filename=%v", e["filename"])
	}
	if e["author_last"] != "card" {
		t.Fatalf("author_last=%v", e["author_last"])
	}
	if tok := e["title_tokens"].([]string); !contains(tok, "shadow") {
		t.Fatalf("title_tokens=%v", tok)
	}
	entries := []map[string]any{
		e,
		seriesmap.BuildEntry(map[string]any{
			"series": "X", "num": "1", "title": "Shadow", "author": "Orson Scott Card",
		}),
	}
	sort.SliceStable(entries, func(i, j int) bool {
		return len(seriesmap.SweepTokens(seriesmap.GetStr(entries[i], "title"))) >
			len(seriesmap.SweepTokens(seriesmap.GetStr(entries[j], "title")))
	})
	hit := seriesmap.LookupIn(entries, "Shadow of the Hegemon", "Orson Scott Card")
	if hit == nil || hit["title"] != "Shadow of the Hegemon" {
		t.Fatalf("hit=%v", hit)
	}
	if got := seriesmap.LookupIn(entries, "Shadow of the Hegemon", "John Whitman"); got != nil {
		t.Fatalf("expected author gate rejection, got %v", got)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
