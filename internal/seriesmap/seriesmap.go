// Package seriesmap manages series-map.json entries on the remote host.
package seriesmap

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/remote"
)

var SweepStop = map[string]bool{
	"the": true, "a": true, "of": true, "to": true, "in": true, "and": true,
	"episode": true, "volume": true, "vol": true, "book": true,
}

var (
	parenRe = regexp.MustCompile(`\(.*?\)`)
	nonAln  = regexp.MustCompile(`[^a-z0-9 ]`)
	digits  = regexp.MustCompile(`^\d+$`)
	splitRe = regexp.MustCompile(`[ ,]`)
)

func SweepTokens(s string) map[string]bool {
	s = parenRe.ReplaceAllString(s, " ")
	s = strings.ToLower(s)
	s = nonAln.ReplaceAllString(s, " ")
	out := map[string]bool{}
	for _, t := range strings.Fields(s) {
		if !SweepStop[t] {
			out[t] = true
		}
	}
	return out
}

func SweepAuthorLast(author string) string {
	if author == "" {
		return ""
	}
	parts := splitRe.Split(author, -1)
	if len(parts) == 0 {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(parts[len(parts)-1]))
}

func FormatNum(num string) string {
	raw := strings.TrimSpace(num)
	if raw == "" {
		raw = "1"
	}
	if digits.MatchString(raw) {
		var n int
		fmt.Sscanf(raw, "%d", &n)
		return fmt.Sprintf("%02d", n)
	}
	if raw == "" {
		return "01"
	}
	return raw
}

func GetStr(m map[string]any, key string) string {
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

func sortedTokens(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func lastSplit(s, sep string) string {
	i := strings.LastIndex(s, sep)
	if i == -1 {
		return s
	}
	return s[i+len(sep):]
}

func BuildEntry(item map[string]any) map[string]any {
	author := config.NormalizeAuthor(GetStr(item, "author"))
	series := GetStr(item, "series")
	if series == "" {
		series = GetStr(item, "title")
	}
	series = strings.TrimSpace(series)
	title := strings.TrimSpace(GetStr(item, "title"))
	nn := FormatNum(GetStr(item, "num"))
	dst := config.CleanFilenamePart(author) + "/" + config.CleanFilenamePart(series)
	filename := fmt.Sprintf("%s %s - %s - %s",
		config.CleanFilenamePart(series), nn,
		config.CleanFilenamePart(title), config.CleanFilenamePart(author))
	who := lastSplit(filename, " - ")
	return map[string]any{
		"title":        title,
		"dst":          dst,
		"filename":     filename,
		"author_last":  SweepAuthorLast(who),
		"title_tokens": sortedTokens(SweepTokens(title)),
	}
}

func ExpectedLibraryRelpath(item map[string]any, ext string) string {
	e := BuildEntry(item)
	ext = strings.TrimLeft(ext, ".")
	if ext == "" {
		ext = "epub"
	}
	return fmt.Sprintf("%s/%s.%s", GetStr(e, "dst"), GetStr(e, "filename"), ext)
}

func subset(a, b map[string]bool) bool {
	for k := range a {
		if !b[k] {
			return false
		}
	}
	return true
}

func LookupIn(entries []map[string]any, title, author string) map[string]any {
	tt := SweepTokens(title)
	if len(tt) == 0 {
		return nil
	}
	al := SweepAuthorLast(author)
	for _, e := range entries {
		et := SweepTokens(GetStr(e, "title"))
		if len(et) > 0 && subset(et, tt) {
			exp := strings.ToLower(GetStr(e, "author_last"))
			if exp != "" && al != "" && exp != al {
				continue
			}
			return e
		}
	}
	return nil
}

const ensureEntryCode = `
map_path = args["map_path"]
entry = args["entry"]
import json, os, shutil, time

with open(map_path, encoding="utf-8") as fh:
    original = json.load(fh)
entries = list(original)

def norm_tokens(s):
    import re
    s = re.sub(r"\(.*?\)", " ", s or "")
    s = re.sub(r"[^a-z0-9 ]", " ", s.lower())
    stop = ("the", "a", "of", "to", "in", "and", "episode", "volume", "vol", "book", "star wars")
    return {t for t in s.split() if t not in stop}

def author_last(e):
    fn = e.get("filename") or ""
    who = fn.rsplit(" - ", 1)[-1] if " - " in fn else ""
    return who.split()[-1].lower() if who else ""

def matches(e):
    return (norm_tokens(e.get("title")) == norm_tokens(entry["title"])
            and e.get("dst") == entry["dst"]
            and e.get("filename") == entry["filename"])

if any(matches(e) for e in entries):
    return {"ok": True, "action": "present", "entry": entry,
            "count": len(entries), "backup": None}

new_entry = dict(entry)
entries.append(new_entry)
# sort longest-title-token first so short titles cannot shadow longer ones (stable)
entries = sorted(entries, key=lambda e: -len(norm_tokens(e.get("title") or "")))
for e in entries:
    if not e.get("author_last"):
        e["author_last"] = author_last(e)
    if not e.get("title_tokens"):
        e["title_tokens"] = sorted(norm_tokens(e.get("title") or ""))

# simulate sweep lookup for this book
tt = norm_tokens(entry["title"])
al = author_last(entry)
hit = None
for e in entries:
    et = norm_tokens(e.get("title") or "")
    if et and et <= tt:
        exp = (e.get("author_last") or author_last(e) or "").lower()
        if exp and al and exp != al:
            continue
        hit = e
        break
if not hit or hit.get("filename") != entry["filename"] or hit.get("dst") != entry["dst"]:
    raise RuntimeError("series-map entry is shadowed by another entry: %r" % (hit,))

ts = time.strftime("%Y%m%d-%H%M%S")
backup = "%s.bak-%s" % (map_path, ts)
n = 2
while os.path.exists(backup):
    backup = "%s.bak-%s-%d" % (map_path, ts, n)
    n += 1
shutil.copy2(map_path, backup)
tmp = map_path + ".tmp-%d" % os.getpid()
with open(tmp, "w", encoding="utf-8") as fh:
    json.dump(entries, fh, indent=1, ensure_ascii=False)
    fh.write("\n")
os.replace(tmp, map_path)
return {"ok": True, "action": "added", "entry": entry,
        "count": len(entries), "backup": backup, "changed": len(entries) - len(original)}
`

func EnsureEntry(item map[string]any) (map[string]any, error) {
	entry := BuildEntry(item)
	s := config.GetSettings()
	return remote.RemotePython(ensureEntryCode, map[string]any{
		"map_path": s.SeriesMap,
		"entry":    entry,
	}, 60)
}
