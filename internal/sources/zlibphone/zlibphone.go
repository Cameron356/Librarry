// Package zlibphone implements the optional, off-by-default z-library phone source.
package zlibphone

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/queue"
)

var BAD = regexp.MustCompile(`(?i)bundle|omnibus|box ?set|collection|3-book|3 book|trilogy|complete`)

type ZlibQuotaExceeded struct{}

func (ZlibQuotaExceeded) Error() string { return "Z-Library daily download limit reached" }

func getStr(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func lastField(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

// PickCard mirrors zlib_phone.pick_card.
func PickCard(cards []map[string]any, item map[string]any) map[string]any {
	want := queue.Tokens(queue.Str(item, "title"))
	last := strings.ToLower(lastField(config.NormalizeAuthor(queue.Str(item, "author"))))
	var best map[string]any
	bestScore := 0.0
	for _, cd := range cards {
		title := getStr(cd, "title")
		ct := queue.Tokens(title)
		if len(ct) == 0 || BAD.MatchString(title) {
			continue
		}
		inter := 0
		for t := range want {
			if ct[t] {
				inter++
			}
		}
		den := len(want)
		if den < 1 {
			den = 1
		}
		rec := float64(inter) / float64(den)
		if rec < 0.75 {
			continue
		}
		score := rec
		hay := strings.ToLower(getStr(cd, "author") + " " + title)
		if last != "" && !strings.Contains(hay, last) {
			score -= 0.4
		}
		if strings.ToLower(getStr(cd, "ext")) == "epub" {
			score += 0.1
		}
		if score > bestScore {
			best = cd
			bestScore = score
		}
	}
	if bestScore >= 0.7 {
		return best
	}
	return nil
}

// ZlibPhoneSource is the lazy phone source. Live CDP access requires an
// external plugin; without it fetch_item fails cleanly rather than touching adb.
type ZlibPhoneSource struct {
	Workdir string
	Outdir  string
}

func New(workdir string) *ZlibPhoneSource {
	return &ZlibPhoneSource{Workdir: workdir, Outdir: workdir + "/zlib-phone"}
}

func (z *ZlibPhoneSource) FetchItem(item map[string]any, log func(string)) map[string]any {
	if log == nil {
		log = func(string) {}
	}
	// The phone/CDP plugin is intentionally optional; report a clean failure.
	return map[string]any{
		"status": "failed",
		"source": "zlib-phone",
		"reason": "zlib phone CDP plugin is not available in this build",
	}
}
