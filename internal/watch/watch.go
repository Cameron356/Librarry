// Package watch follows series for new volumes.
package watch

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/remote"
	"github.com/Cameron356/librarry/internal/runner"
	"github.com/Cameron356/librarry/internal/sources/libgen"
	"github.com/Cameron356/librarry/internal/verify"
)

const WatchName = "watchlist.json"

var EXTS = map[string]bool{"epub": true, "pdf": true, "mobi": true, "azw3": true, "azw": true}

var JUNK = regexp.MustCompile(`(?i)(bundle|omnibus|box ?set|boxed|collection|complete\b|volumes?\b|book\s*set|\bset\b|trilogy|companion|diaries|study guide|summary|trivia|powerpack|\d+\s*(?:-|–|—|\bto\b)\s*\d+)`)

func WatchPath(settings *config.Settings) string {
	return filepath.Join(settings.Home, WatchName)
}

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

func toStringList(v any) []string {
	out := []string{}
	switch t := v.(type) {
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok {
				out = append(out, s)
			} else if e != nil {
				out = append(out, fmt.Sprintf("%v", e))
			}
		}
	case []string:
		out = append(out, t...)
	case string:
		out = append(out, t)
	}
	return out
}

func LoadWatchlist(settings *config.Settings) []map[string]any {
	p := WatchPath(settings)
	raw, err := os.ReadFile(p)
	if err != nil {
		return []map[string]any{}
	}
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return []map[string]any{}
	}
	list, ok := data.([]any)
	if !ok {
		return []map[string]any{}
	}
	out := []map[string]any{}
	for _, e := range list {
		if m, ok := e.(map[string]any); ok && getStr(m, "series") != "" {
			// Normalise numeric and list shapes from JSON to Python-like types.
			if ln, ok := m["last_num"].(float64); ok && ln == float64(int(ln)) {
				m["last_num"] = int(ln)
			}
			if ml, ok := m["match"].([]any); ok {
				strs := make([]string, 0, len(ml))
				for _, x := range ml {
					strs = append(strs, fmt.Sprintf("%v", x))
				}
				m["match"] = strs
			}
			out = append(out, m)
		}
	}
	return out
}

func SaveWatchlist(settings *config.Settings, items []map[string]any) error {
	if items == nil {
		items = []map[string]any{}
	}
	return config.AtomicWriteJSON(WatchPath(settings), items)
}

var splitMatchRe = regexp.MustCompile(`[,;]`)

func normMatch(match any) []string {
	var items []string
	if s, ok := match.(string); ok {
		for _, m := range splitMatchRe.Split(s, -1) {
			if strings.TrimSpace(m) != "" {
				items = append(items, m)
			}
		}
	} else {
		items = toStringList(match)
	}
	outSet := map[string]bool{}
	for _, m := range items {
		for t := range queue.Tokens(m) {
			outSet[t] = true
		}
	}
	out := make([]string, 0, len(outSet))
	for k := range outSet {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func toIntFloat(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case float64:
		return int(t), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err == nil {
			return int(f), true
		}
	case json.Number:
		f, err := t.Float64()
		if err == nil {
			return int(f), true
		}
	}
	return 0, false
}

func AddWatch(settings *config.Settings, series, author string, match any, lastNum any, query string) (map[string]any, error) {
	wl := LoadWatchlist(settings)
	series = strings.TrimSpace(series)
	if series == "" {
		return nil, fmt.Errorf("series is required")
	}
	var entry map[string]any
	for _, e := range wl {
		if strings.EqualFold(getStr(e, "series"), series) {
			entry = e
			break
		}
	}
	if entry == nil {
		entry = map[string]any{
			"series": series, "author": "", "match": []string{},
			"last_num": nil, "query": "",
		}
		wl = append(wl, entry)
	}
	if author != "" {
		entry["author"] = config.NormalizeAuthor(author)
	}
	m := []string{}
	if match != nil {
		if !isFalsy(match) {
			m = normMatch(match)
		}
	}
	if len(m) > 0 {
		existing := map[string]bool{}
		for _, x := range toStringList(entry["match"]) {
			existing[x] = true
		}
		for _, x := range m {
			existing[x] = true
		}
		merged := make([]string, 0, len(existing))
		for k := range existing {
			merged = append(merged, k)
		}
		sort.Strings(merged)
		entry["match"] = merged
	}
	if lastNum != nil {
		if s, ok := lastNum.(string); !ok || s != "" {
			if n, ok := toIntFloat(lastNum); ok {
				entry["last_num"] = n
			}
		}
	}
	if query != "" {
		entry["query"] = strings.TrimSpace(query)
	}
	if len(toStringList(entry["match"])) == 0 {
		mt := queue.Tokens(series)
		out := make([]string, 0, len(mt))
		for k := range mt {
			out = append(out, k)
		}
		sort.Strings(out)
		entry["match"] = out
	}
	if err := SaveWatchlist(settings, wl); err != nil {
		return nil, err
	}
	return entry, nil
}

func isFalsy(v any) bool {
	switch t := v.(type) {
	case nil:
		return true
	case string:
		return t == ""
	case bool:
		return !t
	case []any:
		return len(t) == 0
	case []string:
		return len(t) == 0
	}
	return false
}

func RemoveWatch(settings *config.Settings, series string) int {
	wl := LoadWatchlist(settings)
	want := strings.ToLower(strings.TrimSpace(series))
	keep := []map[string]any{}
	for _, e := range wl {
		if strings.ToLower(getStr(e, "series")) != want {
			keep = append(keep, e)
		}
	}
	SaveWatchlist(settings, keep)
	return len(wl) - len(keep)
}

func ownedSets(series string, q []queue.Item, state map[string]map[string]any) []map[string]bool {
	low := strings.ToLower(series)
	sets := []map[string]bool{}
	for _, it := range q {
		if strings.ToLower(queue.Str(it, "series")) == low {
			t := queue.Tokens(queue.Str(it, "title"))
			if len(t) > 0 {
				sets = append(sets, t)
			}
		}
	}
	for key := range state {
		s := key
		title := ""
		if i := strings.Index(key, "|"); i != -1 {
			s = key[:i]
			title = key[i+1:]
		} else {
			title = ""
		}
		if strings.ToLower(s) == low {
			t := queue.Tokens(title)
			if len(t) > 0 {
				sets = append(sets, t)
			}
		}
	}
	return sets
}

const seriesMapOwnedCode = `
import json
with open(args["path"], encoding="utf-8") as fh:
    data = json.load(fh)
leaf = (args["leaf"] or "").lower()
out = []
for e in data:
    dst = e.get("dst") or ""
    if dst.rsplit("/", 1)[-1].lower() == leaf:
        out.append(e.get("title") or "")
return {"titles": out}
`

func seriesMapOwned(settings *config.Settings, series string) []map[string]bool {
	if settings.Backend != "ssh" || settings.SeriesMap == "" {
		return nil
	}
	res, err := remote.RemotePython(seriesMapOwnedCode, map[string]any{
		"path": settings.SeriesMap, "leaf": series,
	}, 60)
	if err != nil {
		return nil
	}
	titles := toStringList(res["titles"])
	out := []map[string]bool{}
	for _, t := range titles {
		tk := queue.Tokens(t)
		if len(tk) > 0 {
			out = append(out, tk)
		}
	}
	return out
}

func lastField(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

func searchRows(op *http.Client, entry map[string]any) []map[string]any {
	return searchRowsAt(op, entry, libgen.BaseURL())
}

func searchRowsAt(op *http.Client, entry map[string]any, baseURL string) []map[string]any {
	series := getStr(entry, "series")
	author := getStr(entry, "author")
	surname := strings.ToLower(lastField(config.NormalizeAuthor(author)))
	queries := []string{}
	if q := getStr(entry, "query"); q != "" {
		queries = append(queries, q)
	}
	if surname != "" {
		queries = append(queries, series+" "+surname)
	}
	if author != "" {
		queries = append(queries, series+" "+author)
	}
	if len(queries) == 0 {
		queries = append(queries, series)
	}
	seen := map[string]bool{}
	rows := []map[string]any{}
	for _, q := range queries {
		found, err := libgen.SearchWithBase(op, baseURL, q, 40)
		if err != nil {
			continue
		}
		for _, r := range found {
			md5 := getStr(r, "md5")
			if md5 == "" || seen[md5] {
				continue
			}
			seen[md5] = true
			rows = append(rows, r)
		}
	}
	return rows
}

// SearchRowsAt is the exported search helper used by the jobs package.
func SearchRowsAt(op *http.Client, entry map[string]any, baseURL string) []map[string]any {
	return searchRowsAt(op, entry, baseURL)
}

// FilterCandidates exposes the ported watch candidate filters.
func FilterCandidates(rows []map[string]any, entry map[string]any, owned []map[string]bool) []map[string]any {
	return candidates(rows, entry, owned)
}

// DistinctVolumes exposes the ported distinct-volume collapsing.
func DistinctVolumes(cands []map[string]any) []map[string]any {
	return distinctVolumes(cands)
}

// OwnedTokens returns the token set for a title (helper for DB-backed owned sets).
func OwnedTokens(title string) map[string]bool { return queue.Tokens(title) }

// IntersectsTokens reports whether a title's tokens hit the match set.
func IntersectsTokens(title string, match []string) bool {
	set := map[string]bool{}
	for _, m := range match {
		set[m] = true
	}
	return intersects(queue.Tokens(title), set)
}

func subsetOf(a, b map[string]bool) bool {
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func intersects(a, b map[string]bool) bool {
	for k := range a {
		if b[k] {
			return true
		}
	}
	return false
}

func candidates(rows []map[string]any, entry map[string]any, owned []map[string]bool) []map[string]any {
	matchList := toStringList(entry["match"])
	matchSet := map[string]bool{}
	for _, m := range matchList {
		matchSet[m] = true
	}
	if len(matchSet) == 0 {
		matchSet = queue.Tokens(getStr(entry, "series"))
	}
	surname := strings.ToLower(lastField(config.NormalizeAuthor(getStr(entry, "author"))))
	seriesTokens := queue.Tokens(getStr(entry, "series"))
	out := []map[string]any{}
	for _, r := range rows {
		ext := strings.ToLower(getStr(r, "ext"))
		if !EXTS[ext] {
			continue
		}
		lang := strings.ToLower(getStr(r, "lang"))
		if lang != "" && !strings.HasPrefix(lang, "en") {
			continue
		}
		title := getStr(r, "title")
		if libgen.BAD.MatchString(title) {
			continue
		}
		if JUNK.MatchString(title) {
			continue
		}
		tt := queue.Tokens(title)
		if len(tt) == 0 || !intersects(tt, matchSet) {
			continue
		}
		if subsetOf(tt, seriesTokens) {
			continue
		}
		hay := strings.ToLower(getStr(r, "author") + " " + title)
		if surname != "" && !strings.Contains(hay, surname) {
			continue
		}
		ownedHit := false
		for _, o := range owned {
			if subsetOf(o, tt) || subsetOf(tt, o) {
				ownedHit = true
				break
			}
		}
		if ownedHit {
			continue
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		ei := 0
		if strings.ToLower(getStr(out[i], "ext")) == "epub" {
			ei = 0
		} else {
			ei = 1
		}
		ej := 0
		if strings.ToLower(getStr(out[j], "ext")) == "epub" {
			ej = 0
		} else {
			ej = 1
		}
		if ei != ej {
			return ei < ej
		}
		li := len(queue.Tokens(getStr(out[i], "title")))
		lj := len(queue.Tokens(getStr(out[j], "title")))
		if li != lj {
			return li < lj
		}
		return getStr(out[i], "md5") < getStr(out[j], "md5")
	})
	return out
}

func distinctVolumes(cands []map[string]any) []map[string]any {
	picked := []map[string]any{}
	seenSets := []map[string]bool{}
	for _, c := range cands {
		ct := queue.Tokens(getStr(c, "title"))
		same := false
		for _, s := range seenSets {
			inter := 0
			union := map[string]bool{}
			for k := range ct {
				union[k] = true
				if s[k] {
					inter++
				}
			}
			for k := range s {
				union[k] = true
			}
			ul := len(union)
			if ul < 1 {
				ul = 1
			}
			if float64(inter)/float64(ul) >= 0.5 {
				same = true
				break
			}
		}
		if same {
			continue
		}
		picked = append(picked, c)
		seenSets = append(seenSets, ct)
	}
	return picked
}

var trailingParenRe = regexp.MustCompile(`\s*\([^)]*\)\s*$`)
var wsRe = regexp.MustCompile(`\s+`)

func CleanTitle(title string) string {
	t := trailingParenRe.ReplaceAllString(strings.TrimSpace(title), "")
	if strings.Contains(t, ":") {
		head := strings.TrimSpace(strings.SplitN(t, ":", 2)[0])
		if len(queue.Tokens(head)) >= 1 {
			t = head
		}
	}
	t = wsRe.ReplaceAllString(t, " ")
	t = strings.Trim(t, " .-_")
	return t
}

func peekEpub(op *http.Client, row map[string]any, workdir string) (string, string, bool) {
	ext := strings.ToLower(getStr(row, "ext"))
	if ext == "" {
		ext = "epub"
	}
	os.MkdirAll(workdir, 0o755)
	md5 := getStr(row, "md5")
	if len(md5) > 12 {
		md5 = md5[:12]
	}
	dest := filepath.Join(workdir, fmt.Sprintf("_watch_%s.%s", md5, ext))
	ok, _ := libgen.GetFile(op, getStr(row, "md5"), dest, ext, 120)
	if !ok {
		os.Remove(dest)
		return "", "", false
	}
	title, creator := "", ""
	found := false
	if ext == "epub" {
		meta := verify.ReadEpubMeta(dest)
		if meta != nil {
			title = strings.TrimSpace(meta.Title)
			creator = strings.TrimSpace(meta.Creator)
			if title != "" {
				found = true
			}
		}
	}
	os.Remove(dest)
	return title, creator, found
}

func Scan(settings *config.Settings, queuePath string, grab bool, log func(string), maxPerSeries int) (map[string]any, error) {
	if log == nil {
		log = func(string) {}
	}
	wl := LoadWatchlist(settings)
	out := map[string]any{"new": []any{}, "checked": len(wl)}
	if len(wl) == 0 {
		return out, nil
	}
	q, err := queue.LoadQueue(queuePath)
	if err != nil {
		return nil, err
	}
	state := queue.LoadState(settings.State)
	op := libgen.Opener()
	workdir := filepath.Join(settings.Work, "watch")
	changedWL := false
	newList := []any{}

	for _, entry := range wl {
		series := getStr(entry, "series")
		owned := ownedSets(series, q, state)
		owned = append(owned, seriesMapOwned(settings, series)...)
		rows := searchRows(op, entry)
		cands := candidates(rows, entry, owned)
		if len(cands) == 0 {
			continue
		}
		distinct := distinctVolumes(cands)
		if maxPerSeries >= 0 && len(distinct) > maxPerSeries {
			distinct = distinct[:maxPerSeries]
		}
		for _, cand := range distinct {
			rec := map[string]any{
				"series": series, "author": getStr(entry, "author"),
				"row_title": cand["title"], "ext": cand["ext"],
				"md5": cand["md5"], "title": nil, "num": nil,
				"status": "candidate",
			}
			var pTitle, pCreator string
			var peekOK bool
			if grab {
				pTitle, pCreator, peekOK = peekEpub(op, cand, workdir)
			}
			if peekOK {
				rec["title"] = pTitle
				rec["creator"] = pCreator
			}
			if grab {
				if rt, ok := rec["title"].(string); ok && rt != "" {
					title := CleanTitle(rt)
					rec["title"] = title
					last := entry["last_num"]
					if last != nil && title != "" {
						matchSet := map[string]bool{}
						for _, m := range toStringList(entry["match"]) {
							matchSet[m] = true
						}
						if intersects(queue.Tokens(title), matchSet) {
							lastInt, ok := toIntFloat(last)
							if !ok {
								lastInt = 0
							}
							num := lastInt + 1
							item, err := queue.AddItem(settings.Queue, series, strconv.Itoa(num), title,
								getStr(entry, "author"), "")
							if err != nil {
								return nil, err
							}
							entry["last_num"] = num
							changedWL = true
							rec["num"] = num
							rec["item"] = item
							rec["status"] = "queued"
						}
					}
				}
			}
			newList = append(newList, rec)
		}
	}
	out["new"] = newList
	if changedWL {
		if err := SaveWatchlist(settings, wl); err != nil {
			return nil, err
		}
	}
	if grab {
		anyQueued := false
		for _, r := range newList {
			if getStr(r.(map[string]any), "status") == "queued" {
				anyQueued = true
				break
			}
		}
		if anyQueued {
			rc, err := runner.Run(settings.Queue, settings, runner.RunOptions{
				Limit: nil, UseZlib: false, Workers: 3, MaxCandidates: 4,
				ScanWait: 15, RefreshWait: 10,
			})
			if err != nil {
				return nil, err
			}
			out["run_rc"] = rc
			for _, rv := range newList {
				r := rv.(map[string]any)
				if getStr(r, "status") == "queued" {
					if rc == 0 {
						r["status"] = "ran"
					} else {
						r["status"] = fmt.Sprintf("run_rc=%d", rc)
					}
				}
			}
		}
	}
	return out, nil
}
