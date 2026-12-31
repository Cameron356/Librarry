// Package search implements release scoring, decision filters and the
// multi-indexer search engine.
package search

import (
	"math"
	"strings"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/indexers"
	"github.com/Cameron356/librarry/internal/queue"
)

// Want describes the target book/series for scoring and filtering.
type Want struct {
	Title           string
	Author          string
	Series          string
	Num             string
	Year            int
	PreferredFormat string
}

func round3(x float64) float64 { return math.Round(x*1000) / 1000 }

func interCount(a, b map[string]bool) int {
	n := 0
	for k := range a {
		if b[k] {
			n++
		}
	}
	return n
}

func wordSplit(s string) []string {
	var b strings.Builder
	s = strings.ToLower(s)
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == ' ' {
			b.WriteRune(r)
		} else {
			b.WriteByte(' ')
		}
	}
	return strings.Fields(b.String())
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func equalSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func lastField(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// Score computes the hybrid token/F1 score for a release against want.
// Returns ok=false when the release fails a hard scoring gate.
func Score(rel indexers.Release, want Want, allowedFormats []string) (score, recall, precision float64, ok bool) {
	wantTitle := indexers.StripBracketTags(want.Title)
	candTitle := indexers.StripBracketTags(rel.Title)
	wantTok := queue.Tokens(wantTitle)
	ct := queue.Tokens(candTitle)
	if len(ct) == 0 {
		return 0, 0, 0, false
	}
	inter := interCount(wantTok, ct)
	denom := len(wantTok)
	if denom < 1 {
		denom = 1
	}
	recall = float64(inter) / float64(denom)
	cden := len(ct)
	if cden < 1 {
		cden = 1
	}
	precision = float64(inter) / float64(cden)
	f1 := 2 * recall * precision / math.Max(1e-9, recall+precision)

	wantWords := wordSplit(wantTitle)
	candWords := wordSplit(candTitle)
	if len(wantWords) > 0 && len(candWords) > 0 {
		if equalSlices(candWords, wantWords) {
			f1 += 0.75
		} else if len(candWords) >= len(wantWords) && equalSlices(candWords[:len(wantWords)], wantWords) {
			nxt := ""
			if len(candWords) > len(wantWords) {
				nxt = candWords[len(wantWords)]
			}
			if !isAllDigits(nxt) && nxt != "2" {
				f1 += 0.5
			}
		}
	}

	author := config.NormalizeAuthor(want.Author)
	last := ""
	if strings.TrimSpace(want.Author) != "" {
		last = strings.ToLower(lastField(author))
	}
	switch last {
	case "author", "unknown", "anon", "anonymous", "na", "n/a":
		last = ""
	}
	if last != "" {
		authorBlob := strings.ToLower(rel.Author)
		hay := strings.ToLower(authorBlob + " " + rel.Title)
		if !strings.Contains(hay, last) {
			if strings.TrimSpace(authorBlob) != "" {
				return 0, 0, 0, false
			}
			f1 -= 0.5
		}
	}
	if f1 < 0.1 {
		return 0, 0, 0, false
	}

	preferred := strings.ToLower(strings.TrimSpace(want.PreferredFormat))
	if preferred == "" {
		preferred = "epub"
	}
	format := strings.ToLower(strings.TrimSpace(rel.Format))
	if format != "" {
		if format == preferred {
			f1 += 0.25
		} else if containsFold(allowedFormats, format) {
			f1 += 0.15
		}
	}
	if want.Year > 0 && rel.Year > 0 {
		d := want.Year - rel.Year
		if d < 0 {
			d = -d
		}
		if d <= 1 {
			f1 += 0.05
		}
	}
	if rel.Seeders != nil && *rel.Seeders >= 5 {
		f1 += 0.10
	}
	return round3(f1), round3(recall), round3(precision), true
}
