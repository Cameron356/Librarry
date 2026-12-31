package store

import (
	"regexp"
	"sort"
	"strings"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/seriesmap"
)

// NormName trims, collapses internal whitespace and lowercases (series/author identity).
func NormName(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

var titleTrailingParen = regexp.MustCompile(`\s*\([^)]*\)\s*$`)

// TitleNorm is the book identity normaliser within a series (mirrors watch._clean_title).
func TitleNorm(s string) string {
	t := strings.ToLower(strings.TrimSpace(s))
	t = titleTrailingParen.ReplaceAllString(t, "")
	t = strings.Join(strings.Fields(t), " ")
	return strings.Trim(t, " .-_")
}

// NormalizeAuthor converts "Dixon, Chuck" -> "Chuck Dixon" (empty -> "Unknown Author").
func NormalizeAuthor(s string) string { return config.NormalizeAuthor(s) }

// SweepTokens returns the sorted sweep tokens for a title (not stored in DB).
func SweepTokens(s string) []string {
	m := seriesmap.SweepTokens(s)
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Tokens returns the sorted queue title tokens (not stored in DB).
func Tokens(s string) []string {
	m := queue.Tokens(s)
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
