package libgen_test

import (
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/sources/libgen"
)

func TestLanguageBundleAndAuthorPreference(t *testing.T) {
	item := map[string]any{"title": "Test Book", "author": "Jane Doe"}
	rows := []map[string]any{
		{"title": "Test Book", "author": "Jane Doe", "lang": "es", "ext": "epub", "md5": strings.Repeat("a", 32)},
		{"title": "Test Book Bundle", "author": "Jane Doe", "lang": "en", "ext": "epub", "md5": strings.Repeat("b", 32)},
		{"title": "Test Book", "author": "Someone Else", "lang": "en", "ext": "epub", "md5": strings.Repeat("c", 32)},
		{"title": "Test Book", "author": "Jane Doe", "lang": "English", "ext": "epub", "md5": strings.Repeat("d", 32)},
	}
	cands := libgen.ScoreCandidates(rows, item, []string{"epub"})
	if len(cands) == 0 {
		t.Fatal("no candidates")
	}
	md5s := map[string]bool{}
	for _, c := range cands {
		md5s[c["md5"].(string)] = true
	}
	if md5s[strings.Repeat("a", 32)] || md5s[strings.Repeat("b", 32)] || md5s[strings.Repeat("c", 32)] {
		t.Fatalf("unexpected candidates: %v", md5s)
	}
	if cands[0]["md5"].(string) != strings.Repeat("d", 32) {
		t.Fatalf("first=%v", cands[0]["md5"])
	}
}

func TestNonEpubFallbackOnlyWhenNoEpub(t *testing.T) {
	item := map[string]any{"title": "Test Book", "author": "Jane Doe"}
	rows := []map[string]any{
		{"title": "Test Book", "author": "Jane Doe", "lang": "en", "ext": "pdf", "md5": strings.Repeat("e", 32)},
	}
	if got := libgen.ScoreCandidates(rows, item, []string{"epub"}); len(got) != 0 {
		t.Fatalf("expected none, got %v", got)
	}
	fb := libgen.ScoreCandidates(rows, item, libgen.FALLBACK_EXTS)
	if len(fb) != 1 || fb[0]["ext"] != "pdf" {
		t.Fatalf("fallback=%v", fb)
	}
}
