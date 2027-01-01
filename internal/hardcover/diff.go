package hardcover

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

// bundleRe matches bundle/omnibus/collection titles that should never be
// treated as a single new volume (Hardcover community data includes e.g.
// "Complete Series", "Volumes 1-6").
var bundleRe = regexp.MustCompile(`(?i)(complete\s+series|\bcomplete\b|\bomnibus\b|\bbundle\b|box\s?set|\bboxed\b|\bcollection\b|\bvolumes?\b|\bbooks?\s*\d+\s*[-–—]\s*\d+|\b\d+\s*[-–—]\s*\d+\b|\btrilogy\b|\bbook\s*set\b|\bvol\.?\s*\d+\s*[-–—]\s*\d+\b)`)

// IsBundleTitle reports whether a title looks like a multi-volume bundle.
func IsBundleTitle(title string) bool {
	return bundleRe.MatchString(title)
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

// DiffVolumes compares Hardcover's volume list with owned titles by normalised
// title set. Bundle rows are skipped and never count as new volumes.
func DiffVolumes(vols []Volume, ownedTitles []string) DiffResult {
	owned := map[string]bool{}
	for _, t := range ownedTitles {
		if n := NormalizeTitle(t); n != "" {
			owned[n] = true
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
		if IsBundleTitle(title) {
			out.Bundles = append(out.Bundles, v)
			continue
		}
		if seen[norm] {
			continue
		}
		seen[norm] = true
		if owned[norm] {
			out.Owned = append(out.Owned, v)
		} else {
			out.New = append(out.New, v)
		}
	}
	return out
}

// MaxVolumePosition returns the largest whole-number position among non-bundle
// volumes (0 if none). Fractional novellas (2.5) do not raise the count.
func MaxVolumePosition(vols []Volume) int {
	max := 0
	for _, v := range vols {
		if !v.IsCanonical() {
			continue
		}
		if IsBundleTitle(v.Title) {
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
