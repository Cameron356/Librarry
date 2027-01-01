package hardcover

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// bundleRe matches bundle/omnibus/collection titles that should never be
// treated as a single new volume (Hardcover community data includes e.g.
// "Complete Series", "Volumes 1-6", "Illustrated Edition", "Quintet").
var bundleRe = regexp.MustCompile(`(?i)(complete\s+series|\bcomplete\b|\bomnibus\b|\bbundle\b|box\s?set|\bboxed\b|\bcollection\b|\bvolumes?\b|\bbooks?\s*\d+\s*[-–—]\s*\d+|\b\d+\s*[-–—]\s*\d+\b|\btrilogy\b|\bbook\s*set\b|\bvol\.?\s*\d+\s*[-–—]\s*\d+\b|\bpack\b|\bquintet\b|\bedition\b|\b1st\b|\bcases\b|\b\d{1,2}\s+\d{1,2}\s*$)`)

// IsBundleTitle reports whether a title looks like a multi-volume bundle.
// An optional series name lets it also reject malformed rows that are just
// the series name (optionally author-prefixed) or carry a series-name prefix
// followed by junk such as a volume number or punctuation.
func IsBundleTitle(title string, seriesName ...string) bool {
	if bundleRe.MatchString(title) {
		return true
	}
	if len(seriesName) == 0 {
		return false
	}
	return isSeriesNameRow(title, seriesName[0])
}

var stopwords = map[string]bool{
	"the": true, "a": true, "an": true, "of": true, "and": true,
	"to": true, "in": true, "on": true, "for": true, "with": true,
}

var wordRe = regexp.MustCompile(`[a-z0-9]+`)

// titleTokens lowercases, splits on non-alphanumerics and drops stopwords.
func titleTokens(s string) []string {
	words := wordRe.FindAllString(strings.ToLower(s), -1)
	out := make([]string, 0, len(words))
	for _, w := range words {
		if stopwords[w] {
			continue
		}
		out = append(out, w)
	}
	return out
}

func tokensHavePrefix(tokens, prefix []string) bool {
	if len(prefix) == 0 || len(tokens) < len(prefix) {
		return false
	}
	for i := range prefix {
		if tokens[i] != prefix[i] {
			return false
		}
	}
	return true
}

func tokenSet(tokens []string) map[string]bool {
	out := make(map[string]bool, len(tokens))
	for _, t := range tokens {
		out[t] = true
	}
	return out
}

// isSeriesNameRow reports whether a volume title is a series-name artifact:
// identical to the series name, author-prefixed series name, or the series
// name followed by malformed junk (a number, punctuation or a junk word).
// A normal volume prefixed by the series name ("Levon Cade Run") is kept.
func isSeriesNameRow(title, seriesName string) bool {
	nt := NormalizeTitle(title)
	ns := NormalizeTitle(seriesName)
	if nt == "" || ns == "" {
		return false
	}
	if nt == ns {
		return true
	}
	// Series name appears in the title at a word boundary.
	idx := strings.Index(nt, ns)
	if idx >= 0 {
		if idx == 0 || !isWordByte(nt[idx-1]) {
			rest := strings.TrimSpace(nt[idx+len(ns):])
			if rest == "" {
				return true
			}
			if rest[0] >= '0' && rest[0] <= '9' {
				return true
			}
			if strings.ContainsRune(",;:–—-", rune(rest[0])) {
				return true
			}
		}
	}
	// Token-based leading series prefix with junk remainder.
	tt := titleTokens(nt)
	st := titleTokens(ns)
	if len(st) > 0 && len(tt) > len(st) && tokensHavePrefix(tt, st) {
		rest := tt[len(st):]
		if len(rest) == 0 {
			return true
		}
		if isNumericToken(rest[0]) {
			return true
		}
		if len(rest) == 1 && junkRemainderWords[rest[0]] {
			return true
		}
	}
	return false
}

var junkRemainderWords = map[string]bool{
	"pack": true, "quintet": true, "cases": true, "collection": true,
	"edition": true, "mysteries": true, "set": true, "series": true,
	"bundle": true, "omnibus": true,
}

func isNumericToken(s string) bool {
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

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9')
}

var trailingParen = regexp.MustCompile(`\s*\([^)]*\)\s*$`)
var wsRe = regexp.MustCompile(`\s+`)

// NormalizeTitle normalises a volume title for title-set diffing (same shape
// as store.TitleNorm: lowercase, drop trailing parenthetical, collapse spaces).
func NormalizeTitle(s string) string {
	t := strings.ToLower(strings.TrimSpace(s))
	t = trailingParen.ReplaceAllString(t, "")
	t = wsRe.ReplaceAllString(t, " ")
	return strings.Trim(t, " .-_")
}

// FormatPosition renders a Hardcover position as our series_index_raw string.
// "2.5" stays "2.5"; whole numbers render without a decimal point.
func FormatPosition(pos float64) string {
	if pos <= 0 || math.IsNaN(pos) || math.IsInf(pos, 0) {
		return ""
	}
	if pos == math.Trunc(pos) {
		return strconv.FormatInt(int64(pos), 10)
	}
	return strconv.FormatFloat(pos, 'f', -1, 64)
}

// DiffResult is the title-set diff output.
type DiffResult struct {
	New     []Volume // non-bundle volumes not present in owned titles
	Owned   []Volume // non-bundle volumes already owned
	Bundles []Volume // rows skipped because they look like bundles
}

// stripLeadingSeries removes a leading series-name token sequence from a
// volume title's tokens if present.
func stripLeadingSeries(tokens []string, seriesName string) []string {
	st := titleTokens(seriesName)
	if len(st) > 0 && len(tokens) > len(st) && tokensHavePrefix(tokens, st) {
		return tokens[len(st):]
	}
	return tokens
}

// tokenSubset reports whether the smaller token set is contained in the larger
// one. A minimum of two tokens on the smaller side avoids over-matching
// single-word titles.
func tokenSubset(a, b map[string]bool) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(a) < 2 {
		return false
	}
	for t := range a {
		if !b[t] {
			return false
		}
	}
	return true
}

// TitleMatchesOwned reports whether a Hardcover volume title fuzzily matches
// one of the owned titles: token containment after dropping stopwords and
// stripping an optional leading series-name prefix from the volume title.
func TitleMatchesOwned(title, seriesName string, ownedSets []map[string]bool) bool {
	volTokens := stripLeadingSeries(titleTokens(title), seriesName)
	if len(volTokens) == 0 {
		return false
	}
	volSet := tokenSet(volTokens)
	for _, owned := range ownedSets {
		if tokenSubset(volSet, owned) {
			return true
		}
	}
	return false
}

// DiffVolumes compares Hardcover's volume list with owned titles by normalised
// title equality and fuzzy token containment. Bundle rows and series-name
// artifacts are skipped and never count as new volumes. An optional series
// name enables title==series-name and leading-series-prefix filtering.
func DiffVolumes(vols []Volume, ownedTitles []string, seriesName ...string) DiffResult {
	sName := ""
	if len(seriesName) > 0 {
		sName = seriesName[0]
	}
	sNorm := NormalizeTitle(sName)
	owned := map[string]bool{}
	ownedSets := make([]map[string]bool, 0, len(ownedTitles))
	for _, t := range ownedTitles {
		if n := NormalizeTitle(t); n != "" {
			owned[n] = true
		}
		if toks := titleTokens(t); len(toks) > 0 {
			ownedSets = append(ownedSets, tokenSet(toks))
		}
	}
	out := DiffResult{}
	seen := map[string]bool{}
	for _, v := range vols {
		// Non-canonical rows are translations/alternate editions of a work
		// already represented by the canonical volume: never treat them as a
		// new/owned/bundle volume.
		if !v.IsCanonical() {
			continue
		}
		title := strings.TrimSpace(v.Title)
		if title == "" {
			continue
		}
		norm := NormalizeTitle(title)
		if norm == "" {
			continue
		}
		// A row whose title is just the series name is never a volume.
		if sNorm != "" && norm == sNorm {
			continue
		}
		if IsBundleTitle(title, sName) {
			out.Bundles = append(out.Bundles, v)
			continue
		}
		if seen[norm] {
			continue
		}
		seen[norm] = true
		if owned[norm] || TitleMatchesOwned(title, sName, ownedSets) {
			out.Owned = append(out.Owned, v)
		} else {
			out.New = append(out.New, v)
		}
	}
	return out
}

// MaxVolumePosition returns the largest whole-number position among non-bundle
// volumes (0 if none). Fractional novellas (2.5) do not raise the count.
func MaxVolumePosition(vols []Volume, seriesName ...string) int {
	sName := ""
	if len(seriesName) > 0 {
		sName = seriesName[0]
	}
	sNorm := NormalizeTitle(sName)
	max := 0
	for _, v := range vols {
		if !v.IsCanonical() {
			continue
		}
		if sNorm != "" && NormalizeTitle(v.Title) == sNorm {
			continue
		}
		if IsBundleTitle(v.Title, sName) {
			continue
		}
		if v.Position <= 0 {
			continue
		}
		n := int(math.Floor(v.Position))
		if n > max {
			max = n
		}
	}
	return max
}
