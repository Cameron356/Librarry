package jobs

import (
	"net/http"

	"github.com/Cameron356/librarry/internal/watch"
)

func watchSearchRows(op *http.Client, entry map[string]any, base string) []map[string]any {
	return watch.SearchRowsAt(op, entry, base)
}

func watchFilterCandidates(rows []map[string]any, entry map[string]any, owned []map[string]bool) []map[string]any {
	return watch.FilterCandidates(rows, entry, owned)
}

func watchDistinctVolumes(cands []map[string]any) []map[string]any {
	return watch.DistinctVolumes(cands)
}

func watchCleanTitle(t string) string { return watch.CleanTitle(t) }

func watchIntersects(title string, match []string) bool {
	return watch.IntersectsTokens(title, match)
}
