package jobs

import (
	"github.com/Cameron356/librarry/internal/watch"
)

func watchCleanTitle(t string) string { return watch.CleanTitle(t) }

func watchIntersects(title string, match []string) bool {
	return watch.IntersectsTokens(title, match)
}
