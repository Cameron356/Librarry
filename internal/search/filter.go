package search

import (
	"regexp"
	"strings"

	"github.com/Cameron356/librarry/internal/indexers"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/sources/libgen"
	"github.com/Cameron356/librarry/internal/store"
	"github.com/Cameron356/librarry/internal/watch"
)

// Decision is the filter verdict for one release.
type Decision struct {
	CanGrab       bool     `json:"canGrab"`
	RejectReasons []string `json:"reject_reasons"`
	Score         float64  `json:"score"`
	Recall        float64  `json:"recall"`
	Precision     float64  `json:"precision"`
	Owned         bool     `json:"owned"`
	Blocklisted   bool     `json:"blocklisted"`
}

// DecisionContext carries all data needed by Decide.
type DecisionContext struct {
	OwnedSets       []map[string]bool
	BlocklistHashes map[string]bool
	BlocklistTitle  func(titleNorm string) bool
	AllowedFormats  []string
	RecallGate      float64
	MinScore        float64
	Automatic       bool
	PhoneGated      bool
	BookID          *int64
}

var (
	bracketTagRe = regexp.MustCompile(`\[[^\]]*\]`)
	extDotRe     = regexp.MustCompile(`(?i)\.(epub|pdf|mobi|azw3|azw|fb2|cbz|cbr)\b`)
)

// CleanTitle strips bracket/ext tags and trailing parentheticals for title
// blocklist matching (mirrors watch clean title semantics).
func CleanTitle(title string) string {
	t := strings.TrimSpace(bracketTagRe.ReplaceAllString(title, " "))
	t = extDotRe.ReplaceAllString(t, "")
	t = strings.TrimSpace(t)
	t = watch.CleanTitle(t)
	return t
}

func subsetOf(a, b map[string]bool) bool {
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func ownedHit(owned []map[string]bool, title string) bool {
	tt := queue.Tokens(title)
	if len(tt) == 0 {
		return false
	}
	for _, o := range owned {
		if len(o) == 0 {
			continue
		}
		if subsetOf(o, tt) || subsetOf(tt, o) {
			return true
		}
	}
	return false
}

// Decide evaluates every filter in spec order and records all reject reasons.
func Decide(rel indexers.Release, score, recall, precision float64, ctx DecisionContext) Decision {
	d := Decision{
		Score:         score,
		Recall:        recall,
		Precision:     precision,
		RejectReasons: []string{},
	}
	reasons := []string{}
	add := func(r string) { reasons = append(reasons, r) }

	// 1. blocklisted by hash (md5/infohash/guid, lowercased)
	hashes := []string{rel.MD5, rel.InfoHash, rel.GUID}
	blockedHash := false
	for _, h := range hashes {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" && ctx.BlocklistHashes[h] {
			blockedHash = true
			break
		}
	}
	if blockedHash {
		add("blocklisted")
		d.Blocklisted = true
	}
	// 2. blocklisted_title
	if ctx.BlocklistTitle != nil {
		tn := store.TitleNorm(CleanTitle(rel.Title))
		if tn != "" && ctx.BlocklistTitle(tn) {
			add("blocklisted_title")
			d.Blocklisted = true
		}
	}
	// 3. owned
	if ownedHit(ctx.OwnedSets, rel.Title) {
		d.Owned = true
		add("owned")
	}
	// 4. junk
	if watch.JUNK.MatchString(rel.Title) {
		add("junk")
	}
	// 5. bundle
	if libgen.BAD.MatchString(rel.Title) {
		add("bundle")
	}
	// 6. wrong_format
	format := strings.ToLower(strings.TrimSpace(rel.Format))
	if format == "" || !containsFold(ctx.AllowedFormats, format) {
		add("wrong_format")
	}
	// 7. non_english
	lang := strings.ToLower(strings.TrimSpace(rel.Language))
	if lang != "" && !strings.HasPrefix(lang, "en") && lang != "english" {
		add("non_english")
	}
	// 8. low_score (automatic only)
	if ctx.Automatic {
		if recall < ctx.RecallGate || score < ctx.MinScore {
			add("low_score")
		}
	}
	// 9. phone_gated
	if ctx.PhoneGated {
		add("phone_gated")
	}
	// 10. no_download_link
	if strings.TrimSpace(rel.MagnetURL) == "" && strings.TrimSpace(rel.InfoHash) == "" && strings.TrimSpace(rel.GUID) == "" {
		add("no_download_link")
	}

	d.RejectReasons = reasons
	d.CanGrab = len(reasons) == 0
	return d
}
