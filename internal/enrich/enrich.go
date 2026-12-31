// Package enrich implements metadata lookup (Open Library / Google Books) and
// cover embedding. It never blocks ingest.
package enrich

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/verify"
)

const UA = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0 Safari/537.36"

type Candidate struct {
	Source      string  `json:"source"`
	Title       string  `json:"title"`
	Author      string  `json:"author"`
	Language    string  `json:"language"`
	Year        *string `json:"year"`
	Description *string `json:"description"`
	CoverURL    *string `json:"cover_url"`
	Key         *string `json:"key"`
}

type CoverImage struct {
	ID      string
	Href    string
	Zipname string
	Ext     string
	Mime    string
	Size    int
}

type CoverInfo struct {
	Valid      bool
	Referenced bool
	Image      *CoverImage
	OpfPath    string
}

func SniffImage(data []byte) (string, string, bool) {
	if len(data) < 200 {
		return "", "", false
	}
	if bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}) {
		return "jpg", "image/jpeg", true
	}
	if bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
		return "png", "image/png", true
	}
	if bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a")) {
		return "gif", "image/gif", true
	}
	return "", "", false
}

var (
	itemTagRe   = regexp.MustCompile(`(?is)<item\b[^>]*>`)
	idAttrRe    = regexp.MustCompile(`\bid=["']([^"']+)["']`)
	hrefAttrRe  = regexp.MustCompile(`\bhref=["']([^"']+)["']`)
	mtypeAttrRe = regexp.MustCompile(`media-type=["']([^"']+)["']`)
	propsAttrRe = regexp.MustCompile(`properties=["']([^"']+)["']`)
	netagRe     = regexp.MustCompile(`(?is)<meta\b[^>]*>`)
	nameCoverRe = regexp.MustCompile(`(?i)name=["']cover["']`)
	contentRe   = regexp.MustCompile(`content=["']([^"']+)["']`)
	fullPathRe  = regexp.MustCompile(`full-path="([^"]+)"`)
)

func zipNames(zr *zip.Reader) map[string]bool {
	m := map[string]bool{}
	for _, f := range zr.File {
		m[f.Name] = true
	}
	return m
}

func readZipFile(f *zip.File) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func InspectCover(p string) CoverInfo {
	out := CoverInfo{}
	zr, err := zip.OpenReader(p)
	if err != nil {
		return out
	}
	defer zr.Close()
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	cf, ok := files["META-INF/container.xml"]
	if !ok {
		return out
	}
	cdata, err := readZipFile(cf)
	if err != nil {
		return out
	}
	m := fullPathRe.FindStringSubmatch(string(cdata))
	if m == nil {
		return out
	}
	opfPath := m[1]
	out.OpfPath = opfPath
	of, ok := files[opfPath]
	if !ok {
		return out
	}
	odata, err := readZipFile(of)
	if err != nil {
		return out
	}
	opf := string(odata)
	base := path.Dir(opfPath)
	if base == "." {
		base = ""
	}
	type itemInfo struct {
		id, href, media, props string
	}
	var items []itemInfo
	itemByID := map[string]itemInfo{}
	for _, tag := range itemTagRe.FindAllString(opf, -1) {
		mid := idAttrRe.FindStringSubmatch(tag)
		href := hrefAttrRe.FindStringSubmatch(tag)
		if mid == nil || href == nil {
			continue
		}
		it := itemInfo{id: mid[1], href: html.UnescapeString(href[1])}
		if mt := mtypeAttrRe.FindStringSubmatch(tag); mt != nil {
			it.media = strings.ToLower(mt[1])
		}
		if pr := propsAttrRe.FindStringSubmatch(tag); pr != nil {
			it.props = pr[1]
		}
		items = append(items, it)
		itemByID[it.id] = it
	}
	coverIDs := map[string]bool{}
	for _, tag := range netagRe.FindAllString(opf, -1) {
		if nameCoverRe.MatchString(tag) {
			if c := contentRe.FindStringSubmatch(tag); c != nil {
				coverIDs[c[1]] = true
			}
		}
	}
	for _, it := range items {
		for _, w := range strings.Fields(it.props) {
			if w == "cover-image" {
				coverIDs[it.id] = true
			}
		}
	}
	names := zipNames(&zr.Reader)
	zipname := func(href string) string {
		rel := path.Clean(path.Join(base, href))
		return strings.TrimPrefix(rel, "/")
	}
	for _, it := range items {
		if it.media != "image/jpeg" && it.media != "image/png" && it.media != "image/gif" {
			continue
		}
		zn := zipname(it.href)
		if !names[zn] {
			continue
		}
		f := files[zn]
		if f == nil {
			continue
		}
		data, err := readZipFile(f)
		if err != nil {
			continue
		}
		ext, mime, ok := SniffImage(data)
		if !ok {
			continue
		}
		cand := &CoverImage{ID: it.id, Href: it.href, Zipname: zn, Ext: ext, Mime: mime, Size: len(data)}
		looksCover := coverIDs[it.id] || strings.Contains(strings.ToLower(it.id+" "+it.href), "cover")
		if looksCover {
			out.Image = cand
		} else if out.Image == nil {
			out.Image = cand
		}
	}
	// cover_ids order: iterate items first (covers usually listed), then any leftover ids
	var orderedIDs []string
	seenID := map[string]bool{}
	for _, it := range items {
		if coverIDs[it.id] && !seenID[it.id] {
			orderedIDs = append(orderedIDs, it.id)
			seenID[it.id] = true
		}
	}
	for cid := range coverIDs {
		if !seenID[cid] {
			orderedIDs = append(orderedIDs, cid)
			seenID[cid] = true
		}
	}
	for _, cid := range orderedIDs {
		it, ok := itemByID[cid]
		if !ok {
			continue
		}
		zn := zipname(it.href)
		if !names[zn] {
			continue
		}
		f := files[zn]
		if f == nil {
			continue
		}
		data, err := readZipFile(f)
		if err != nil {
			continue
		}
		ext, mime, ok := SniffImage(data)
		if ok {
			out.Referenced = true
			out.Valid = true
			out.Image = &CoverImage{ID: cid, Href: it.href, Zipname: zn, Ext: ext, Mime: mime, Size: len(data)}
			break
		}
	}
	return out
}

func HasValidCover(p string) bool {
	return InspectCover(p).Valid
}

var wordRe = regexp.MustCompile(`[^a-z0-9 ]+`)

func wordSplit(s string) []string {
	s = strings.ToLower(wordRe.ReplaceAllString(s, " "))
	return strings.Fields(s)
}

func lastField(s string) string {
	f := strings.Fields(s)
	if len(f) == 0 {
		return ""
	}
	return f[len(f)-1]
}

func equalPrefix(a, b []string) bool {
	if len(a) < len(b) {
		return false
	}
	for i := range b {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func scoreCandidate(title string, authors []string, itemTitle, itemAuthor string) *float64 {
	wantTitle := itemTitle
	if wantTitle == "" {
		wantTitle = title
	}
	want := queue.Tokens(wantTitle)
	got := queue.Tokens(title)
	if len(want) == 0 || len(got) == 0 {
		return nil
	}
	inter := 0
	for t := range want {
		if got[t] {
			inter++
		}
	}
	den := len(want)
	if den < 1 {
		den = 1
	}
	rec := float64(inter) / float64(den)
	if rec < 0.75 {
		return nil
	}
	last := strings.ToLower(lastField(config.NormalizeAuthor(itemAuthor)))
	authorBlob := strings.ToLower(strings.Join(authors, " "))
	score := rec
	if last != "" && !strings.Contains(authorBlob, last) {
		score -= 0.4
	}
	words := wordSplit(title)
	wantWords := wordSplit(wantTitle)
	if len(wantWords) > 0 && equalPrefix(words, wantWords) {
		score += 0.3
	}
	return &score
}

func lang2(code string) string {
	c := strings.ToLower(strings.TrimSpace(code))
	switch c {
	case "eng", "english", "en-us", "en-gb":
		return "en"
	}
	if len(c) >= 2 {
		return c[:2]
	}
	return ""
}

func httpGetBody(rawurl string, timeout int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", rawurl, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", UA)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP Error %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

func asMap(v any) map[string]any {
	if m, ok := v.(map[string]any); ok {
		return m
	}
	return nil
}

func asSlice(v any) []any {
	if s, ok := v.([]any); ok {
		return s
	}
	return nil
}

func asString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func asStringSlice(v any) []string {
	out := []string{}
	for _, e := range asSlice(v) {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func truthyAny(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case string:
		return t != ""
	case float64:
		return t != 0
	case bool:
		return t
	}
	return true
}

func numString(v any) string {
	switch t := v.(type) {
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10)
		}
		return strconv.FormatFloat(t, 'f', -1, 64)
	case string:
		return t
	default:
		return fmt.Sprintf("%v", v)
	}
}

func strPtr(s string) *string { return &s }

func LookupOpenLibrary(title, author string, timeout int) *Candidate {
	vals := url.Values{}
	vals.Set("title", title)
	vals.Set("author", author)
	vals.Set("limit", "5")
	rawurl := "https://openlibrary.org/search.json?" + vals.Encode()
	data, err := httpGetBody(rawurl, timeout)
	if err != nil {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil
	}
	var best *Candidate
	bestScore := 0.0
	for _, dv := range asSlice(root["docs"]) {
		doc := asMap(dv)
		if doc == nil {
			continue
		}
		dt := asString(doc["title"])
		authors := asStringSlice(doc["author_name"])
		sc := scoreCandidate(dt, authors, title, author)
		if sc == nil {
			continue
		}
		var coverURL *string
		if truthyAny(doc["cover_i"]) {
			u := fmt.Sprintf("https://covers.openlibrary.org/b/id/%s-L.jpg", numString(doc["cover_i"]))
			coverURL = &u
		} else if isbns := asStringSlice(doc["isbn"]); len(isbns) > 0 {
			u := fmt.Sprintf("https://covers.openlibrary.org/b/isbn/%s-L.jpg", isbns[0])
			coverURL = &u
		}
		langs := asStringSlice(doc["language"])
		lang := "en"
		for _, l := range langs {
			l2 := lang2(l)
			if l2 == "en" {
				lang = "en"
				break
			}
			if l2 != "" && lang == "en" {
				lang = l2
			}
		}
		var year *string
		if truthyAny(doc["first_publish_year"]) {
			y := numString(doc["first_publish_year"])
			year = &y
		}
		var key *string
		if k := asString(doc["key"]); k != "" {
			key = strPtr(k)
		}
		authorsOut := authors
		if len(authorsOut) > 2 {
			authorsOut = authorsOut[:2]
		}
		cand := &Candidate{
			Source:   "openlibrary",
			Title:    dt,
			Author:   strings.Join(authorsOut, ", "),
			Language: lang,
			Year:     year,
			CoverURL: coverURL,
			Key:      key,
		}
		eff := *sc
		if coverURL != nil {
			eff += 1.0
		}
		if eff > bestScore {
			best, bestScore = cand, eff
		}
	}
	return best
}

var yearRe = regexp.MustCompile(`^\d{4}`)

func LookupGoogleBooks(title, author string, timeout int) *Candidate {
	q := "intitle:" + title
	if author != "" {
		q += " inauthor:" + author
	}
	vals := url.Values{}
	vals.Set("q", q)
	vals.Set("maxResults", "5")
	rawurl := "https://www.googleapis.com/books/v1/volumes?" + vals.Encode()
	data, err := httpGetBody(rawurl, timeout)
	if err != nil {
		return nil
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		return nil
	}
	var best *Candidate
	bestScore := 0.0
	for _, ev := range asSlice(root["items"]) {
		ent := asMap(ev)
		if ent == nil {
			continue
		}
		vi := asMap(ent["volumeInfo"])
		if vi == nil {
			vi = map[string]any{}
		}
		dt := asString(vi["title"])
		dtFull := dt
		if sub := asString(vi["subtitle"]); sub != "" {
			dtFull = dt + ": " + sub
		}
		authors := asStringSlice(vi["authors"])
		sc := scoreCandidate(dt, authors, title, author)
		if sc == nil {
			continue
		}
		links := asMap(vi["imageLinks"])
		var coverURL *string
		if links != nil {
			for _, k := range []string{"large", "medium", "thumbnail", "smallThumbnail"} {
				if v := asString(links[k]); v != "" {
					v = strings.ReplaceAll(v, "http://", "https://")
					coverURL = &v
					break
				}
			}
		}
		var year *string
		pd := asString(vi["publishedDate"])
		if yearRe.MatchString(pd) {
			y := pd[:4]
			year = &y
		}
		lang := lang2(asString(vi["language"]))
		if lang == "" {
			lang = "en"
		}
		var desc *string
		if dv, ok := vi["description"]; ok && dv != nil {
			if s, ok := dv.(string); ok {
				desc = &s
			}
		}
		var key *string
		if k := asString(ent["id"]); k != "" {
			key = strPtr(k)
		}
		authorsOut := authors
		if len(authorsOut) > 2 {
			authorsOut = authorsOut[:2]
		}
		cand := &Candidate{
			Source:      "googlebooks",
			Title:       dtFull,
			Author:      strings.Join(authorsOut, ", "),
			Language:    lang,
			Year:        year,
			Description: desc,
			CoverURL:    coverURL,
			Key:         key,
		}
		eff := *sc
		if coverURL != nil {
			eff += 1.0
		}
		if eff > bestScore {
			best, bestScore = cand, eff
		}
	}
	return best
}

type LookupFunc func(title, author string) *Candidate

func LookupMetadata(title, author string, log func(string), providers []LookupFunc) *Candidate {
	if log == nil {
		log = func(string) {}
	}
	names := []string{"lookup_openlibrary", "lookup_googlebooks"}
	if providers == nil {
		providers = []LookupFunc{
			func(t, a string) *Candidate { return LookupOpenLibrary(t, a, 12) },
			func(t, a string) *Candidate { return LookupGoogleBooks(t, a, 12) },
		}
	}
	results := []*Candidate{}
	for i, fn := range providers {
		name := "lookup"
		if i < len(names) {
			name = names[i]
		}
		var r *Candidate
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					log(fmt.Sprintf("  metadata lookup %s error: %s", name, trunc(fmt.Sprintf("%v", rec), 100)))
					r = nil
				}
			}()
			r = fn(title, author)
		}()
		if r != nil {
			cover := "no"
			if r.CoverURL != nil && *r.CoverURL != "" {
				cover = "yes"
			}
			log(fmt.Sprintf("  metadata lookup hit (%s): '%s' / '%s' cover=%s", r.Source, r.Title, r.Author, cover))
			results = append(results, r)
		}
	}
	if len(results) == 0 {
		return nil
	}
	for _, r := range results {
		if r.CoverURL != nil && *r.CoverURL != "" {
			return r
		}
	}
	return results[0]
}

func DownloadCover(rawurl string, timeout int) ([]byte, string, string, bool) {
	if rawurl == "" {
		return nil, "", "", false
	}
	if strings.HasPrefix(rawurl, "http://") {
		rawurl = "https://" + rawurl[len("http://"):]
	}
	data, err := httpGetBody(rawurl, timeout)
	if err != nil {
		return nil, "", "", false
	}
	ext, mime, ok := SniffImage(data)
	if !ok {
		return nil, "", "", false
	}
	return data, ext, mime, true
}

func trunc(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

var (
	coverMetaRemoveRe = regexp.MustCompile(`(?is)<(?:opf:)?meta\b[^>]*name=["']cover["'][^>]*/>\s*`)
	manifestCloseRe   = regexp.MustCompile(`(?i)</(?:opf:)?manifest>`)
	metadataCloseRe   = regexp.MustCompile(`(?i)</(?:opf:)?metadata>`)
	metadataOpenRe    = regexp.MustCompile(`(?is)<(?:opf:)?metadata\b[^>]*>`)
	opfPackageRe      = regexp.MustCompile(`<opf:package\b`)
	itemAnyRe         = regexp.MustCompile(`(?is)<(?:opf:)?item\b[^>]*>`)
	propsUpdateRe     = regexp.MustCompile(`properties="([^"]*)"`)
	idPresenceRe      = regexp.MustCompile(`(?i)<dc:date\b`)
	descPresenceRe    = regexp.MustCompile(`(?i)<dc:description\b`)
	baCoverIDRe       = regexp.MustCompile(`\bid=["']ba-cover-image["']`)
)

type CoverPayload struct {
	Data []byte
	Ext  string
	Mime string
}

func fullPath(zr *zip.Reader) (string, *zip.File, map[string]*zip.File, error) {
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	cf, ok := files["META-INF/container.xml"]
	if !ok {
		return "", nil, nil, fmt.Errorf("container.xml missing")
	}
	cdata, err := readZipFile(cf)
	if err != nil {
		return "", nil, nil, err
	}
	m := fullPathRe.FindStringSubmatch(string(cdata))
	if m == nil {
		return "", nil, nil, fmt.Errorf("no OPF rootfile")
	}
	opfPath := m[1]
	of, ok := files[opfPath]
	if !ok {
		return "", nil, nil, fmt.Errorf("OPF missing")
	}
	return opfPath, of, files, nil
}

func injectCoverAndExtra(p, title, author, language string, year, description *string, cover *CoverPayload, useExisting *CoverImage) (bool, error) {
	tmp := p + ".enrich"
	coverEmbedded := false
	zin, err := zip.OpenReader(p)
	if err != nil {
		return false, err
	}
	defer zin.Close()
	opfPath, of, files, err := fullPath(&zin.Reader)
	if err != nil {
		return false, err
	}
	odata, err := readZipFile(of)
	if err != nil {
		return false, err
	}
	opf := string(odata)
	base := path.Dir(opfPath)
	if base == "." {
		base = ""
	}
	extraFiles := map[string][]byte{}
	var extraOrder []string
	coverItemID, coverHref, coverMime := "", "", ""
	if cover != nil {
		data, ext, mime := cover.Data, cover.Ext, cover.Mime
		n := 0
		var fname string
		for {
			if n == 0 {
				fname = "ba-cover." + ext
			} else {
				fname = fmt.Sprintf("ba-cover-%d.%s", n, ext)
			}
			zpath := strings.TrimPrefix(path.Clean(path.Join(base, fname)), "/")
			if files[zpath] == nil && extraFiles[zpath] == nil {
				break
			}
			n++
		}
		rel := fname
		zpath := strings.TrimPrefix(path.Clean(path.Join(base, rel)), "/")
		coverHref, coverMime = rel, mime
		if baCoverIDRe.MatchString(opf) {
			coverItemID = fmt.Sprintf("ba-cover-image-%d", n)
		} else {
			coverItemID = "ba-cover-image"
		}
		extraFiles[zpath] = data
		extraOrder = append(extraOrder, zpath)
		coverEmbedded = true
	} else if useExisting != nil {
		coverItemID = useExisting.ID
		coverHref = useExisting.Href
		coverMime = useExisting.Mime
		opf = itemAnyRe.ReplaceAllStringFunc(opf, func(tag string) string {
			if !(strings.Contains(tag, `id="`+coverItemID+`"`) || strings.Contains(tag, `id='`+coverItemID+`'`)) {
				return tag
			}
			if strings.Contains(tag, "properties=") {
				if !strings.Contains(tag, "cover-image") {
					tag = propsUpdateRe.ReplaceAllStringFunc(tag, func(mm string) string {
						sub := propsUpdateRe.FindStringSubmatch(mm)
						if sub == nil {
							return mm
						}
						return fmt.Sprintf(`properties="%s cover-image"`, sub[1])
					})
				}
			} else {
				if strings.HasSuffix(tag, "/>") {
					tag = strings.TrimRight(tag[:len(tag)-2], " \t\r\n") + ` properties="cover-image"/>`
				} else {
					tag = strings.TrimRight(tag[:len(tag)-1], " \t\r\n") + ` properties="cover-image">`
				}
			}
			return tag
		})
	}
	opfPfx := ""
	if opfPackageRe.MatchString(opf) {
		opfPfx = "opf:"
	}
	if coverItemID != "" {
		opf = coverMetaRemoveRe.ReplaceAllString(opf, "")
		if cover != nil {
			itemTag := fmt.Sprintf(`<%sitem id="%s" href="%s" media-type="%s" properties="cover-image"/>`,
				opfPfx, coverItemID, verify.XMLEscape(coverHref), coverMime)
			if loc := manifestCloseRe.FindStringIndex(opf); loc != nil {
				opf = opf[:loc[0]] + itemTag + opf[loc[0]:]
			} else {
				return false, fmt.Errorf("OPF has no manifest close")
			}
		}
		metaTag := fmt.Sprintf(`<%smeta name="cover" content="%s"/>`, opfPfx, verify.XMLEscape(coverItemID))
		if loc := metadataCloseRe.FindStringIndex(opf); loc != nil {
			opf = opf[:loc[0]] + metaTag + opf[loc[0]:]
		}
	}
	if year != nil && *year != "" && !idPresenceRe.MatchString(opf) {
		tag := fmt.Sprintf("<dc:date>%s</dc:date>", verify.XMLEscape(*year))
		if loc := metadataOpenRe.FindStringIndex(opf); loc != nil {
			opf = opf[:loc[1]] + "\n    " + tag + opf[loc[1]:]
		}
	}
	if description != nil && *description != "" && !descPresenceRe.MatchString(opf) {
		desc := *description
		if r := []rune(desc); len(r) > 4000 {
			desc = string(r[:4000])
		}
		tag := fmt.Sprintf("<dc:description>%s</dc:description>", verify.XMLEscape(desc))
		if loc := metadataOpenRe.FindStringIndex(opf); loc != nil {
			opf = opf[:loc[1]] + "\n    " + tag + opf[loc[1]:]
		}
	}
	if err := verify.ValidateXML(opf); err != nil {
		return false, err
	}
	zin.Close()
	if err := copyZipEnrich(p, tmp, opfPath, []byte(opf), extraFiles, extraOrder); err != nil {
		os.Remove(tmp)
		return false, err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return false, err
	}
	if err := zipTest(p); err != nil {
		return false, fmt.Errorf("zip test failed after enrichment")
	}
	return coverEmbedded, nil
}

func copyZipEnrich(srcPath, dstPath, replaceName string, replaceData []byte, extra map[string][]byte, extraOrder []string) error {
	zin, err := zip.OpenReader(srcPath)
	if err != nil {
		return err
	}
	defer zin.Close()
	out, err := os.Create(dstPath)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(out)
	for _, f := range zin.File {
		data, err := readZipFile(f)
		if err != nil {
			out.Close()
			return err
		}
		if f.Name == replaceName {
			data = replaceData
		}
		h := f.FileHeader
		h.CRC32, h.CompressedSize, h.UncompressedSize = 0, 0, 0
		h.CompressedSize64, h.UncompressedSize64 = 0, 0
		// archive/zip re-adds the data-descriptor flag (bit 3, 0x8) on
		// CreateHeader whenever CRC/sizes are written at Close; clearing Flags
		// here would be dead code, so the header flags are left as-is.
		w, err := zw.CreateHeader(&h)
		if err != nil {
			out.Close()
			return err
		}
		if _, err := w.Write(data); err != nil {
			out.Close()
			return err
		}
	}
	for _, name := range extraOrder {
		h := zip.FileHeader{Name: name, Method: zip.Deflate}
		w, err := zw.CreateHeader(&h)
		if err != nil {
			out.Close()
			return err
		}
		if _, err := w.Write(extra[name]); err != nil {
			out.Close()
			return err
		}
	}
	if err := zw.Close(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

func zipTest(p string) error {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return err
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, rc)
		rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

type EnrichInfo struct {
	Performed         bool       `json:"performed"`
	NeededCover       bool       `json:"needed_cover"`
	NeededMetadata    bool       `json:"needed_metadata"`
	CoverEmbedded     bool       `json:"cover_embedded"`
	Lookup            *Candidate `json:"lookup"`
	Error             *string    `json:"error"`
	UsedExistingCover bool       `json:"used_existing_cover,omitempty"`
	Language          string     `json:"language,omitempty"`
	Year              *string    `json:"year,omitempty"`
}

type EnrichOptions struct {
	SourceMeta *verify.EpubMeta
	Log        func(string)
	LookupFn   func(title, author string) *Candidate
	DownloadFn func(url string) ([]byte, string, string, bool)
	Providers  []LookupFunc
}

// SourceMetaFromMap converts a state source_meta map to EpubMeta.
func SourceMetaFromMap(m map[string]any) *verify.EpubMeta {
	if m == nil {
		return nil
	}
	sm := &verify.EpubMeta{}
	if v, ok := m["title"].(string); ok {
		sm.Title = v
	}
	if v, ok := m["creator"].(string); ok {
		sm.Creator = v
	}
	if v, ok := m["language"].(string); ok {
		sm.Language = v
	}
	if v, ok := m["poor"].(bool); ok {
		sm.PoorOriginalMetadata = v
	}
	return sm
}

func EnrichEpub(p string, item queue.Item, opts EnrichOptions) EnrichInfo {
	log := opts.Log
	if log == nil {
		log = func(string) {}
	}
	info := EnrichInfo{}
	setErr := func(s string) { info.Error = &s }
	defer func() {
		if rec := recover(); rec != nil {
			setErr(trunc(fmt.Sprintf("%v", rec), 200))
		}
	}()
	coverInfo := InspectCover(p)
	meta := verify.ReadEpubMeta(p)
	if meta == nil {
		meta = &verify.EpubMeta{}
	}
	checkMeta := meta
	if opts.SourceMeta != nil {
		checkMeta = opts.SourceMeta
	}
	poorMeta := verify.MetadataIsPoorStrings(checkMeta.Title, checkMeta.Creator, checkMeta.Language)
	needsCover := !coverInfo.Valid
	info.NeededCover = needsCover
	info.NeededMetadata = poorMeta
	if !needsCover && !poorMeta {
		return info
	}
	info.Performed = true
	title := queue.Str(item, "title")
	author := config.NormalizeAuthor(queue.Str(item, "author"))
	if verify.IsGenericTitle(title) || verify.IsGenericCreator(author) {
		if !(title != "" && !verify.IsGenericTitle(title)) {
			if meta.Title != "" {
				title = meta.Title
			}
		}
		if !(author != "" && !verify.IsGenericCreator(author)) {
			if meta.Creator != "" {
				author = meta.Creator
			}
		}
	}
	lookupFn := opts.LookupFn
	if lookupFn == nil {
		lookupFn = func(t, a string) *Candidate {
			return LookupMetadata(t, a, log, opts.Providers)
		}
	}
	var found *Candidate
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				log(fmt.Sprintf("  metadata lookup failed: %s", trunc(fmt.Sprintf("%v", rec), 120)))
				found = nil
			}
		}()
		found = lookupFn(title, author)
	}()
	hit := "miss"
	if found != nil {
		hit = "hit"
	}
	log(fmt.Sprintf("  metadata enrichment needed: cover=%v metadata=%v; lookup=%s", needsCover, poorMeta, hit))
	if found == nil {
		if needsCover && coverInfo.Image != nil {
			_, err := injectCoverAndExtra(p, queue.Str(item, "title"), queue.Str(item, "author"),
				"en", nil, nil, nil, coverInfo.Image)
			if err != nil {
				setErr(fmt.Sprintf("existing cover wire failed: %s", trunc(err.Error(), 150)))
			} else {
				info.CoverEmbedded = true
				info.UsedExistingCover = true
			}
		}
		return info
	}
	info.Lookup = found
	canonicalTitle := queue.Str(item, "title")
	if canonicalTitle == "" {
		canonicalTitle = found.Title
	}
	canonicalAuthor := config.NormalizeAuthor(queue.Str(item, "author"))
	if verify.IsGenericTitle(canonicalTitle) && found.Title != "" {
		canonicalTitle = found.Title
	}
	if verify.IsGenericCreator(canonicalAuthor) && found.Author != "" {
		canonicalAuthor = config.NormalizeAuthor(found.Author)
	}
	language := found.Language
	if language == "" {
		language = "en"
	}
	if !strings.HasPrefix(language, "en") {
		language = "en"
	}
	year := found.Year
	description := found.Description
	var coverPayload *CoverPayload
	if needsCover {
		if coverInfo.Image != nil {
			// never replace a good existing image
		} else if found.CoverURL != nil && *found.CoverURL != "" {
			dl := opts.DownloadFn
			if dl == nil {
				dl = func(u string) ([]byte, string, string, bool) { return DownloadCover(u, 20) }
			}
			var data []byte
			var ext, mime string
			var ok bool
			func() {
				defer func() {
					if rec := recover(); rec != nil {
						log(fmt.Sprintf("  cover download error: %s", trunc(fmt.Sprintf("%v", rec), 100)))
						ok = false
					}
				}()
				data, ext, mime, ok = dl(*found.CoverURL)
			}()
			if ok {
				coverPayload = &CoverPayload{Data: data, Ext: ext, Mime: mime}
				log(fmt.Sprintf("  cover downloaded (%d bytes, %s)", len(data), ext))
			} else {
				log("  cover download failed; continuing without new cover")
			}
		}
	}
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				setErr(fmt.Sprintf("enrichment patch failed: %s", trunc(fmt.Sprintf("%v", rec), 150)))
				log("  " + *info.Error)
			}
		}()
		series := queue.Str(item, "series")
		num := queue.Str(item, "num")
		if num == "" {
			num = "1"
		}
		if _, err := verify.NormalizeEpubMetadata(p, canonicalTitle, canonicalAuthor, series, num); err != nil {
			setErr(fmt.Sprintf("enrichment patch failed: %s", trunc(err.Error(), 150)))
			log("  " + *info.Error)
			return
		}
		var useExisting *CoverImage
		if needsCover && coverPayload == nil {
			useExisting = coverInfo.Image
		}
		embedded, err := injectCoverAndExtra(p, canonicalTitle, canonicalAuthor, language, year, description, coverPayload, useExisting)
		if err != nil {
			setErr(fmt.Sprintf("enrichment patch failed: %s", trunc(err.Error(), 150)))
			log("  " + *info.Error)
			return
		}
		if needsCover && (embedded || (coverInfo.Image != nil && coverPayload == nil)) {
			info.CoverEmbedded = true
			if coverPayload == nil {
				info.UsedExistingCover = true
			}
		}
		info.Language = language
		info.Year = year
	}()
	return info
}
