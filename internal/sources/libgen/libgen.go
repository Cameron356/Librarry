// Package libgen implements the direct libgen.gl source.
package libgen

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/verify"
)

const UA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36"

var (
	BAD           = regexp.MustCompile(`(?i)bundle|omnibus|box ?set|collection|3-book|3 book|trilogy|complete series`)
	FALLBACK_EXTS = []string{"pdf", "mobi", "azw3", "azw", "fb2", "doc", "rtf", "lit"}

	trRe       = regexp.MustCompile(`(?s)<tr[^>]*>(.*?)</tr>`)
	tdRe       = regexp.MustCompile(`(?s)<td[^>]*>(.*?)</td>`)
	titleARe   = regexp.MustCompile(`(?s)<a\b.*?href="edition\.php[^"]*".*?>(.*?)</a>`)
	stripTagRe = regexp.MustCompile(`<[^>]+>`)
	wsRe       = regexp.MustCompile(`\s+`)
	md5Re      = regexp.MustCompile(`ads\.php\?md5=([0-9a-f]{32})`)
	getLinkRe  = regexp.MustCompile(`href="(get\.php\?md5=[^"]+)"`)
	wordRe     = regexp.MustCompile(`[^a-z0-9 ]+`)
)

func BaseURL() string {
	return strings.TrimRight(config.GetSettings().LibgenBase, "/")
}

func FallbackURL() string {
	return strings.TrimRight(config.GetSettings().LibgenFallback, "/")
}

type uaTransport struct{ base http.RoundTripper }

func (t *uaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	if r.Header.Get("User-Agent") == "" {
		r.Header.Set("User-Agent", UA)
	}
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(r)
}

func Opener() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar, Transport: &uaTransport{}}
}

func httpGet(op *http.Client, rawurl string, timeout int, referer string, headers map[string]string) ([]byte, int, error) {
	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", rawurl, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("User-Agent", UA)
	if referer != "" {
		req.Header.Set("Referer", referer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := op.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if resp.StatusCode >= 400 {
		return nil, resp.StatusCode, fmt.Errorf("HTTP Error %d", resp.StatusCode)
	}
	return data, resp.StatusCode, nil
}

func StripTags(s string) string {
	s = stripTagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.TrimSpace(wsRe.ReplaceAllString(s, " "))
}

// PythonQuote mirrors urllib.parse.quote(s, safe='/').
func PythonQuote(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == '-' || c == '~' || c == '/' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func Search(op *http.Client, query string, timeout int) ([]map[string]any, error) {
	return SearchWithBase(op, BaseURL(), query, timeout)
}

// SearchWithBase queries an explicit libgen base URL (used by jobs/indexers).
func SearchWithBase(op *http.Client, base, query string, timeout int) ([]map[string]any, error) {
	rawurl := strings.TrimRight(base, "/") + "/index.php?req=" + PythonQuote(query)
	data, _, err := httpGet(op, rawurl, timeout, "", nil)
	if err != nil {
		return nil, err
	}
	h := strings.ToValidUTF8(string(data), "\uFFFD")
	rows := []map[string]any{}
	for _, m := range trRe.FindAllStringSubmatch(h, -1) {
		tr := m[1]
		if !strings.Contains(tr, "ads.php?md5=") {
			continue
		}
		tds := tdRe.FindAllStringSubmatch(tr, -1)
		if len(tds) < 8 {
			continue
		}
		titles := make([]string, len(tds))
		for i, td := range tds {
			titles[i] = td[1]
		}
		title := StripTags(titles[0])
		if tm := titleARe.FindStringSubmatch(titles[0]); tm != nil {
			title = StripTags(tm[1])
		}
		md5 := ""
		if mm := md5Re.FindStringSubmatch(tr); mm != nil {
			md5 = mm[1]
		}
		rows = append(rows, map[string]any{
			"title":  title,
			"author": StripTags(titles[1]),
			"year":   StripTags(titles[3]),
			"lang":   StripTags(titles[4]),
			"size":   StripTags(titles[6]),
			"ext":    strings.ToLower(StripTags(titles[7])),
			"md5":    md5,
		})
	}
	return rows, nil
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

func lastField(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

func wordSplit(s string) []string {
	s = strings.ToLower(wordRe.ReplaceAllString(s, " "))
	return strings.Fields(s)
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

func round3(x float64) float64 {
	return math.Round(x*1000) / 1000
}

func interCount(a, b map[string]bool) int {
	n := 0
	for k := range a {
		if b[k] {
			n++
		}
	}
	return n
}

func containsExt(exts []string, ext string) bool {
	for _, e := range exts {
		if e == ext {
			return true
		}
	}
	return false
}

// ScoreCandidates returns matching rows best-first with score/recall/precision.
func ScoreCandidates(rows []map[string]any, item map[string]any, exts []string) []map[string]any {
	if exts == nil {
		exts = []string{"epub"}
	}
	want := queue.Tokens(queue.Str(item, "title"))
	author := config.NormalizeAuthor(queue.Str(item, "author"))
	last := ""
	if author != "" {
		last = strings.ToLower(lastField(author))
	}
	switch last {
	case "author", "unknown", "anon", "anonymous", "na", "n/a":
		last = ""
	}
	scored := []map[string]any{}
	for _, r := range rows {
		ext := strings.ToLower(getStr(r, "ext"))
		if !containsExt(exts, ext) {
			continue
		}
		if BAD.MatchString(getStr(r, "title")) {
			continue
		}
		lang := strings.ToLower(getStr(r, "lang"))
		if lang != "" && !strings.HasPrefix(lang, "en") {
			continue
		}
		ct := queue.Tokens(getStr(r, "title"))
		if len(ct) == 0 {
			continue
		}
		inter := interCount(want, ct)
		denom := len(want)
		if denom < 1 {
			denom = 1
		}
		rec := float64(inter) / float64(denom)
		if rec < 0.75 {
			continue
		}
		cden := len(ct)
		if cden < 1 {
			cden = 1
		}
		prec := float64(inter) / float64(cden)
		f1 := 2 * rec * prec / math.Max(1e-9, rec+prec)
		wantWords := wordSplit(queue.Str(item, "title"))
		candWords := wordSplit(getStr(r, "title"))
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
		if last != "" {
			authorBlob := strings.ToLower(getStr(r, "author"))
			hay := strings.ToLower(authorBlob + " " + getStr(r, "title"))
			if !strings.Contains(hay, last) {
				if strings.TrimSpace(authorBlob) != "" {
					continue
				}
				f1 -= 0.5
			}
		}
		if f1 < 0.1 {
			continue
		}
		row := map[string]any{}
		for k, v := range r {
			row[k] = v
		}
		row["score"] = round3(f1)
		row["recall"] = round3(rec)
		row["precision"] = round3(prec)
		scored = append(scored, row)
	}
	sort.SliceStable(scored, func(i, j int) bool {
		si, _ := scored[i]["score"].(float64)
		sj, _ := scored[j]["score"].(float64)
		if si != sj {
			return si > sj
		}
		ri, _ := scored[i]["recall"].(float64)
		rj, _ := scored[j]["recall"].(float64)
		if ri != rj {
			return ri > rj
		}
		return getStr(scored[i], "md5") < getStr(scored[j], "md5")
	})
	return scored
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

func PickCandidates(rows []map[string]any, item map[string]any, exts []string) []map[string]any {
	return ScoreCandidates(rows, item, exts)
}

func truncStr(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func getFromHost(host, md5, destPath, ext string, op *http.Client, timeout int) (bool, string) {
	if op == nil {
		op = Opener()
	}
	referer := fmt.Sprintf("%s/ads.php?md5=%s", host, md5)
	adsData, _, err := httpGet(op, referer, 40, "", nil)
	if err != nil {
		return false, fmt.Sprintf("ads err: %s", truncStr(err.Error(), 80))
	}
	ads := strings.ToValidUTF8(string(adsData), "\uFFFD")
	m := getLinkRe.FindStringSubmatch(ads)
	if m == nil {
		return false, "no get link"
	}
	gl := host + "/" + strings.ReplaceAll(m[1], "&amp;", "&")
	data, _, err := httpGet(op, gl, timeout, referer, nil)
	if err != nil {
		return false, fmt.Sprintf("get err: %s", truncStr(err.Error(), 80))
	}
	if len(data) < 5000 {
		return false, fmt.Sprintf("too small (%d)", len(data))
	}
	low := strings.ToLower(string(data[:min(1024, len(data))]))
	if strings.Contains(low, "<html") || strings.Contains(low, "<!doctype html") {
		return false, "returned HTML"
	}
	if ext == "epub" && !strings.HasPrefix(string(data), "PK") {
		pre := data
		if len(pre) > 12 {
			pre = pre[:12]
		}
		return false, fmt.Sprintf("not a zip/epub (%q)", pre)
	}
	if err := os.WriteFile(destPath, data, 0o644); err != nil {
		return false, fmt.Sprintf("write err: %s", truncStr(err.Error(), 80))
	}
	return true, fmt.Sprintf("ok %d", len(data))
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func GetFile(op *http.Client, md5, destPath, ext string, timeout int) (bool, string) {
	ok, note := getFromHost(BaseURL(), md5, destPath, ext, op, timeout)
	if ok {
		return true, note
	}
	ok2, note2 := getFromHost(FallbackURL(), md5, destPath, ext, Opener(), 90)
	if ok2 {
		return true, "bz " + note2
	}
	return false, fmt.Sprintf("%s; bz %s", note, note2)
}

func QueriesFor(item map[string]any) []string {
	title := queue.Str(item, "title")
	author := config.NormalizeAuthor(queue.Str(item, "author"))
	custom := strings.TrimSpace(queue.Str(item, "query"))
	qs := []string{}
	if custom != "" {
		qs = append(qs, custom)
	}
	if author != "" && author != "Unknown Author" {
		qs = append(qs, title+" "+author)
		last := lastField(author)
		qs = append(qs, title+" "+last)
	}
	qs = append(qs, title)
	out := []string{}
	for _, q := range qs {
		q = strings.TrimSpace(wsRe.ReplaceAllString(q, " "))
		if q != "" && !containsStr(out, q) {
			out = append(out, q)
		}
	}
	return out
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func SummarizeCandidates(cands []map[string]any, limit int) []map[string]any {
	keep := []map[string]any{}
	for i, c := range cands {
		if i >= limit {
			break
		}
		row := map[string]any{}
		for _, k := range []string{"md5", "title", "author", "year", "lang", "size", "ext", "score", "recall", "precision"} {
			if v, ok := c[k]; ok {
				row[k] = v
			} else {
				row[k] = nil
			}
		}
		keep = append(keep, row)
	}
	return keep
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func joinWith(m map[string]any, extra map[string]any) map[string]any {
	out := copyMap(m)
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// FetchItem searches, picks, downloads and verifies/normalises one item.
func FetchItem(item map[string]any, outdir string, log func(string), maxCandidates int, maxQueries int) (map[string]any, error) {
	if log == nil {
		log = func(string) {}
	}
	if err := os.MkdirAll(outdir, 0o755); err != nil {
		return nil, err
	}
	queries := QueriesFor(item)
	if maxQueries > 0 && len(queries) > maxQueries {
		queries = queries[:maxQueries]
	}
	op := Opener()
	allRows := []map[string]any{}
	seenMd5 := map[string]bool{}
	queriesTried := []string{}
	searchErrors := []string{}
	for _, q := range queries {
		queriesTried = append(queriesTried, q)
		rows, err := Search(op, q, 40)
		if err != nil {
			searchErrors = append(searchErrors, fmt.Sprintf("%s: %s", q, truncStr(err.Error(), 80)))
			rows = nil
		}
		for _, r := range rows {
			md5 := getStr(r, "md5")
			if md5 != "" && !seenMd5[md5] {
				seenMd5[md5] = true
				allRows = append(allRows, r)
			}
		}
	}
	epubCands := ScoreCandidates(allRows, item, []string{"epub"})
	fallback := false
	var cands []map[string]any
	if len(epubCands) > 0 {
		cands = epubCands
	} else {
		cands = ScoreCandidates(allRows, item, FALLBACK_EXTS)
		fallback = len(cands) > 0
	}
	summaryCands := epubCands
	if len(summaryCands) == 0 {
		summaryCands = cands
	}
	baseState := map[string]any{
		"queries":       queriesTried,
		"search_errors": searchErrors,
		"rows_seen":     len(allRows),
		"candidates":    SummarizeCandidates(summaryCands, 20),
	}
	if len(cands) == 0 {
		if len(searchErrors) > 0 && len(searchErrors) == len(queriesTried) {
			lastErrs := searchErrors
			if len(lastErrs) > 2 {
				lastErrs = lastErrs[len(lastErrs)-2:]
			}
			return joinWith(baseState, map[string]any{
				"status": "failed",
				"reason": "search errors: " + strings.Join(lastErrs, "; "),
			}), nil
		}
		top := []map[string]any{}
		for i, r := range allRows {
			if i >= 8 {
				break
			}
			top = append(top, map[string]any{
				"title": truncStr(getStr(r, "title"), 80),
				"ext":   r["ext"],
				"lang":  r["lang"],
			})
		}
		return joinWith(baseState, map[string]any{
			"status":   "nopick",
			"reason":   fmt.Sprintf("no English matching candidate (%d rows checked)", len(allRows)),
			"top_rows": top,
		}), nil
	}

	tried := []map[string]any{}
	reasons := []string{}
	verifyRejected := []map[string]any{}
	maxC := maxCandidates
	if maxC > len(cands) {
		maxC = len(cands)
	}
	if maxC < 0 {
		maxC = 0
	}
	for _, cand := range cands[:maxC] {
		ext := strings.ToLower(getStr(cand, "ext"))
		if ext == "" {
			ext = "epub"
		}
		md5 := getStr(cand, "md5")
		tmp := filepath.Join(outdir, fmt.Sprintf("_tmp_%s.%s", truncStr(md5, 12), ext))
		os.Remove(tmp)
		ok, note := GetFile(op, md5, tmp, ext, 120)
		tried = append(tried, map[string]any{
			"md5": md5, "title": cand["title"], "ext": ext, "note": note,
		})
		log(fmt.Sprintf("  try %s %s | %s", truncStr(md5, 8), truncStr(getStr(cand, "title"), 55), note))
		if !ok {
			reasons = append(reasons, fmt.Sprintf("%s: %s", truncStr(md5, 8), note))
			os.Remove(tmp)
			continue
		}
		var sourceMeta map[string]any
		var normMeta *verify.EpubMeta
		if ext == "epub" {
			vok, vreason, meta := verify.VerifyEpub(tmp, queue.Item(item), true)
			if !vok {
				log(fmt.Sprintf("  reject %s: %s", truncStr(md5, 8), vreason))
				reasons = append(reasons, fmt.Sprintf("%s: %s", truncStr(md5, 8), vreason))
				verifyRejected = append(verifyRejected, map[string]any{"md5": md5, "reason": vreason})
				os.Remove(tmp)
				continue
			}
			sourceMeta = map[string]any{
				"title": meta.Title, "creator": meta.Creator,
				"language": meta.Language, "poor": meta.PoorOriginalMetadata,
			}
			num := queue.Str(item, "num")
			if num == "" {
				num = "1"
			}
			nm, err := verify.NormalizeEpubMetadata(tmp, queue.Str(item, "title"), queue.Str(item, "author"),
				queue.Str(item, "series"), num)
			if err != nil {
				os.Remove(tmp)
				return nil, err
			}
			normMeta = nm
		} else {
			vok, vreason := verify.VerifyNonEpub(tmp, ext)
			if !vok {
				log(fmt.Sprintf("  reject %s: %s", truncStr(md5, 8), vreason))
				reasons = append(reasons, fmt.Sprintf("%s: %s", truncStr(md5, 8), vreason))
				verifyRejected = append(verifyRejected, map[string]any{"md5": md5, "reason": vreason})
				os.Remove(tmp)
				continue
			}
			normMeta = verify.ReadEpubMeta(tmp)
		}
		if normMeta == nil {
			normMeta = &verify.EpubMeta{}
		}
		final := filepath.Join(outdir, config.SafeFilename(fmt.Sprintf("%s - %s.%s",
			queue.Str(item, "title"), config.NormalizeAuthor(queue.Str(item, "author")), ext)))
		os.Remove(final)
		if err := os.Rename(tmp, final); err != nil {
			return nil, err
		}
		absFinal, _ := filepath.Abs(final)
		st, _ := os.Stat(final)
		size := int64(0)
		if st != nil {
			size = st.Size()
		}
		pick := map[string]any{}
		for _, k := range []string{"md5", "title", "author", "year", "lang", "ext", "score"} {
			if v, ok := cand[k]; ok {
				pick[k] = v
			} else {
				pick[k] = nil
			}
		}
		var fallbackExt any
		if ext != "epub" {
			fallbackExt = ext
		}
		sm := map[string]any{}
		if ext == "epub" {
			sm = sourceMeta
		}
		state := joinWith(baseState, map[string]any{
			"status":          "downloaded",
			"stage":           "downloaded",
			"source":          "libgen-direct",
			"file":            absFinal,
			"ext":             ext,
			"size":            size,
			"md5":             md5,
			"pick":            pick,
			"epub_title":      normMeta.Title,
			"epub_author":     normMeta.Creator,
			"epub_language":   normMeta.Language,
			"source_meta":     sm,
			"fallback_ext":    fallbackExt,
			"tried":           tried,
			"verify_rejected": verifyRejected,
		})
		if fallback {
			state["non_epub_fallback"] = true
		}
		return state, nil
	}
	lastReasons := reasons
	if len(lastReasons) > 3 {
		lastReasons = lastReasons[len(lastReasons)-3:]
	}
	return joinWith(baseState, map[string]any{
		"status":          "failed",
		"reason":          "all candidate downloads rejected: " + strings.Join(lastReasons, "; "),
		"tried":           tried,
		"verify_rejected": verifyRejected,
	}), nil
}

var _ = errors.New
var _ = url.Values{}
