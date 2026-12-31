// Package verify implements EPUB/PDF verification and OPF metadata normalisation.
package verify

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/queue"
)

const dcNS = "http://purl.org/dc/elements/1.1/"

var GenericTitles = map[string]bool{
	"": true, "unknown": true, "unknown title": true, "untitled": true,
	"ebook": true, "e-book": true, "book": true, "title": true,
	"no title": true, "n/a": true, "none": true, "document": true,
}

var GenericCreators = map[string]bool{
	"": true, "unknown": true, "unknown author": true, "anonymous": true,
	"author": true, "n/a": true, "none": true, "various": true,
}

var wsRe = regexp.MustCompile(`\s+`)

func IsGenericTitle(title string) bool {
	t := strings.ToLower(strings.TrimSpace(title))
	t = strings.TrimSpace(wsRe.ReplaceAllString(t, " "))
	t = strings.Trim(t, " ._-")
	return GenericTitles[t] || len(t) < 2
}

func IsGenericCreator(author string) bool {
	a := strings.ToLower(strings.TrimSpace(author))
	a = strings.TrimSpace(wsRe.ReplaceAllString(a, " "))
	a = strings.Trim(a, " ._-")
	return GenericCreators[a] || len(a) < 2
}

func MetadataIsPoor(meta *EpubMeta) bool {
	if meta == nil {
		return true
	}
	return IsGenericTitle(meta.Title) || IsGenericCreator(meta.Creator) || strings.TrimSpace(meta.Language) == ""
}

// MetadataIsPoorStrings mirrors metadata_is_poor for plain dicts.
func MetadataIsPoorStrings(title, creator, language string) bool {
	return IsGenericTitle(title) || IsGenericCreator(creator) || strings.TrimSpace(language) == ""
}

type EpubMeta struct {
	Title                string
	Creator              string
	Language             string
	OpfPath              string
	PoorOriginalMetadata bool
}

var (
	fullPathRe = regexp.MustCompile(`full-path="([^"]+)"`)
	dcTagRe    = map[string]*regexp.Regexp{
		"title":    regexp.MustCompile(`(?is)<dc:title[^>]*>(.*?)</dc:title>`),
		"creator":  regexp.MustCompile(`(?is)<dc:creator[^>]*>(.*?)</dc:creator>`),
		"language": regexp.MustCompile(`(?is)<dc:language[^>]*>(.*?)</dc:language>`),
	}
	htmlTagRe = regexp.MustCompile(`<[^>]+>`)
)

func testZipFiles(zr *zip.Reader) error {
	for _, f := range zr.File {
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, rc)
		cerr := rc.Close()
		if err != nil {
			return err
		}
		if cerr != nil {
			return cerr
		}
	}
	return nil
}

func openZipValid(path string) (*zip.ReadCloser, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	if err := testZipFiles(&zr.Reader); err != nil {
		zr.Close()
		return nil, err
	}
	return zr, nil
}

func xmlCharsetReader(charset string, input io.Reader) (io.Reader, error) {
	return input, nil
}

func extractDCMeta(raw string) (title, creator, language string, ok bool) {
	dec := xml.NewDecoder(strings.NewReader(raw))
	dec.CharsetReader = xmlCharsetReader
	dec.Strict = true
	found := map[string]string{}
	got := map[string]bool{}
	type ctx struct {
		field string
		depth int
	}
	var cur *ctx
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", "", "", false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if cur != nil {
				cur.depth++
				continue
			}
			for _, field := range []string{"title", "creator", "language"} {
				if !got[field] && t.Name.Space == dcNS && t.Name.Local == field {
					cur = &ctx{field: field, depth: 1}
					got[field] = true
					break
				}
			}
		case xml.CharData:
			if cur != nil {
				found[cur.field] += string(t)
			}
		case xml.EndElement:
			if cur != nil {
				cur.depth--
				if cur.depth == 0 {
					cur = nil
				}
			}
		}
	}
	return strings.TrimSpace(found["title"]), strings.TrimSpace(found["creator"]), strings.TrimSpace(found["language"]), true
}

// ReadEpubMeta returns metadata or nil for a broken epub.
func ReadEpubMeta(p string) *EpubMeta {
	st, err := os.Stat(p)
	if err != nil || st.Size() <= 5000 {
		return nil
	}
	zr, err := openZipValid(p)
	if err != nil {
		return nil
	}
	defer zr.Close()
	var opfPath string
	var opfRaw string
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}
	cf, ok := files["META-INF/container.xml"]
	if !ok {
		return nil
	}
	rc, err := cf.Open()
	if err != nil {
		return nil
	}
	cdata, err := io.ReadAll(rc)
	rc.Close()
	if err != nil {
		return nil
	}
	container := string(cdata)
	m := fullPathRe.FindStringSubmatch(container)
	if m == nil {
		return nil
	}
	opfPath = m[1]
	of, ok := files[opfPath]
	if !ok {
		return nil
	}
	orc, err := of.Open()
	if err != nil {
		return nil
	}
	odata, err := io.ReadAll(orc)
	orc.Close()
	if err != nil {
		return nil
	}
	opfRaw = string(odata)
	title, creator, language, ok := extractDCMeta(strings.TrimPrefix(opfRaw, "\ufeff"))
	if !ok {
		grab := func(tag string) string {
			mm := dcTagRe[tag].FindStringSubmatch(opfRaw)
			if mm == nil {
				return ""
			}
			inner := htmlTagRe.ReplaceAllString(mm[1], "")
			return strings.TrimSpace(html.UnescapeString(inner))
		}
		title = grab("title")
		creator = grab("creator")
		language = grab("language")
	}
	return &EpubMeta{Title: title, Creator: creator, Language: language, OpfPath: opfPath}
}

func TitleRecall(wantTitle, gotTitle string) float64 {
	want := queue.Tokens(wantTitle)
	if len(want) == 0 {
		return 1.0
	}
	got := queue.Tokens(gotTitle)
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
	return float64(inter) / float64(den)
}

func AuthorOk(wantAuthor, gotAuthor, filename string) bool {
	if wantAuthor == "" {
		return true
	}
	fields := strings.Fields(config.NormalizeAuthor(wantAuthor))
	if len(fields) == 0 {
		return true
	}
	last := strings.ToLower(fields[len(fields)-1])
	hay := strings.ToLower(gotAuthor + " " + filename)
	return strings.Contains(hay, last)
}

func VerifyEpub(p string, item queue.Item, checkLanguage bool) (bool, string, *EpubMeta) {
	st, err := os.Stat(p)
	if err != nil {
		return false, "file missing", nil
	}
	if st.Size() <= 5000 {
		return false, "file <= 5 KB", nil
	}
	meta := ReadEpubMeta(p)
	if meta == nil {
		return false, "invalid epub (zip/container/OPF)", nil
	}
	if !IsGenericTitle(meta.Title) {
		rec := TitleRecall(queue.Str(item, "title"), meta.Title)
		if rec < 0.75 {
			return false, fmt.Sprintf("title mismatch (recall %.2f: '%s')", rec, meta.Title), meta
		}
	}
	if !IsGenericCreator(meta.Creator) {
		if !AuthorOk(queue.Str(item, "author"), meta.Creator, path.Base(p)) {
			return false, fmt.Sprintf("author mismatch ('%s')", meta.Creator), meta
		}
	}
	lang := strings.ToLower(strings.TrimSpace(meta.Language))
	if checkLanguage && lang != "" && !strings.HasPrefix(lang, "en") {
		return false, fmt.Sprintf("non-English language ('%s')", meta.Language), meta
	}
	if MetadataIsPoor(meta) {
		cp := *meta
		cp.PoorOriginalMetadata = true
		meta = &cp
	}
	return true, "ok", meta
}

func VerifyNonEpub(p, ext string) (bool, string) {
	st, err := os.Stat(p)
	if err != nil {
		return false, "file missing"
	}
	size := st.Size()
	if size <= 5000 {
		return false, fmt.Sprintf("file too small (%d B)", size)
	}
	f, err := os.Open(p)
	if err != nil {
		return false, "file missing"
	}
	defer f.Close()
	head := make([]byte, 1024)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	low := bytes.ToLower(head)
	if bytes.Contains(low, []byte("<html")) || bytes.Contains(low, []byte("<!doctype html")) {
		return false, "downloaded HTML instead of book"
	}
	if ext == "pdf" && !bytes.HasPrefix(bytes.TrimLeft(head, " \t\r\n\v\f"), []byte("%PDF")) {
		return false, "not a PDF (missing %PDF header)"
	}
	if ext == "epub" && !bytes.HasPrefix(head, []byte("PK")) {
		return false, "not an epub (missing PK header)"
	}
	return true, "ok"
}

// XMLEscape mirrors html.escape(s, quote=True).
func XMLEscape(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	s = strings.ReplaceAll(s, `"`, "&quot;")
	s = strings.ReplaceAll(s, "'", "&#x27;")
	return s
}

func firstIndex(opf string, re *regexp.Regexp) (int, int, bool) {
	loc := re.FindStringIndex(opf)
	if loc == nil {
		return 0, 0, false
	}
	return loc[0], loc[1], true
}

func fixWrappedMetadata(opf string) string {
	mi := strings.Index(opf, "<manifest")
	mcRe := regexp.MustCompile(`(?i)</(?:opf:)?metadata>`)
	loc := mcRe.FindStringIndex(opf)
	if mi == -1 || loc == nil || loc[0] < mi {
		return opf
	}
	before, after := opf[:mi], opf[mi:]
	sp := strings.Index(after, "</spine>")
	if sp != -1 {
		tailStart := sp + len("</spine>")
		tailEndRel := strings.Index(after[tailStart:], "</metadata>")
		if tailEndRel != -1 {
			tailEnd := tailStart + tailEndRel
			tailmeta := after[tailStart:tailEnd]
			rest := after[:tailStart] + after[tailEnd+len("</metadata>"):]
			return before + tailmeta + "</metadata>\n  " + rest
		}
	}
	return before + "</metadata>\n  " + after
}

func ValidateXML(raw string) error {
	dec := xml.NewDecoder(strings.NewReader(raw))
	dec.CharsetReader = xmlCharsetReader
	dec.Strict = true
	for {
		_, err := dec.Token()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

var (
	dcTitleRe    = regexp.MustCompile(`(?is)<dc:title\b[^>]*>.*?</dc:title>\s*`)
	dcCreatorRe  = regexp.MustCompile(`(?is)<dc:creator\b[^>]*>.*?</dc:creator>\s*`)
	dcLangRe     = regexp.MustCompile(`(?is)<dc:language\b[^>]*>.*?</dc:language>\s*`)
	metaTagRe    = regexp.MustCompile(`(?is)<(?:opf:)?meta\b[^>]*?/?>`)
	seriesNameRe = regexp.MustCompile(`(?i)name=["']calibre:series(?:_index)?["']`)
	metaOpenRe   = regexp.MustCompile(`(?is)<(?:opf:)?metadata\b[^>]*>`)
	packageRe    = regexp.MustCompile(`(?is)<package\b[^>]*>`)
	metaCloseRe  = regexp.MustCompile(`(?i)</(?:opf:)?metadata>`)
)

func PatchOpf(opf, title, author, series, index string) (string, error) {
	opf = fixWrappedMetadata(opf)
	author = config.NormalizeAuthor(author)
	opf = dcTitleRe.ReplaceAllString(opf, "")
	opf = dcCreatorRe.ReplaceAllString(opf, "")
	opf = dcLangRe.ReplaceAllString(opf, "")
	opf = metaTagRe.ReplaceAllStringFunc(opf, func(tag string) string {
		if seriesNameRe.MatchString(tag) {
			return ""
		}
		return tag
	})
	newTags := fmt.Sprintf("<dc:title>%s</dc:title>\n    <dc:creator>%s</dc:creator>\n    <dc:language>en</dc:language>\n    ",
		XMLEscape(title), XMLEscape(author))
	if s, e, ok := firstIndex(opf, metaOpenRe); ok {
		opf = opf[:e] + "\n    " + newTags + opf[e:]
		_ = s
	} else {
		meta := `<metadata xmlns:dc="http://purl.org/dc/elements/1.1/">` + newTags + `</metadata>`
		if s, e, ok := firstIndex(opf, packageRe); ok {
			opf = opf[:e] + meta + opf[e:]
			_ = s
		}
	}
	if series != "" {
		idx := index
		if idx == "" {
			idx = "1"
		}
		inject := fmt.Sprintf(`<meta name="calibre:series" content="%s"/><meta name="calibre:series_index" content="%s"/>`,
			XMLEscape(series), XMLEscape(idx))
		s, _, ok := firstIndex(opf, metaCloseRe)
		if !ok {
			return "", errors.New("no metadata close tag in OPF")
		}
		opf = opf[:s] + inject + opf[s:]
	}
	if err := ValidateXML(opf); err != nil {
		return "", err
	}
	return opf, nil
}

func writeZipEntry(zw *zip.Writer, h zip.FileHeader, data []byte) error {
	hh := h
	hh.CRC32 = 0
	hh.CompressedSize = 0
	hh.UncompressedSize = 0
	hh.CompressedSize64 = 0
	hh.UncompressedSize64 = 0
	// archive/zip re-adds the data-descriptor flag (bit 3, 0x8) on CreateHeader
	// whenever the writer defers the CRC/sizes until Close; clearing Flags here
	// would be dead code, so the header's flags are intentionally left as-is.
	w, err := zw.CreateHeader(&hh)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	return err
}

func copyZipReplace(srcPath, dstPath, replaceName string, replaceData []byte, extra map[string][]byte, extraOrder []string) error {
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
		rc, err := f.Open()
		if err != nil {
			out.Close()
			return err
		}
		data, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			out.Close()
			return err
		}
		if f.Name == replaceName && replaceData != nil {
			data = replaceData
		}
		if err := writeZipEntry(zw, f.FileHeader, data); err != nil {
			out.Close()
			return err
		}
	}
	if extra != nil {
		names := extraOrder
		if len(names) == 0 {
			for k := range extra {
				names = append(names, k)
			}
		}
		for _, name := range names {
			data, ok := extra[name]
			if !ok {
				continue
			}
			h := zip.FileHeader{Name: name, Method: zip.Deflate}
			if err := writeZipEntry(zw, h, data); err != nil {
				out.Close()
				return err
			}
		}
	}
	if err := zw.Close(); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return nil
}

func zipTest(path string) error {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer zr.Close()
	return testZipFiles(&zr.Reader)
}

func NormalizeEpubMetadata(p, title, author, series, index string) (*EpubMeta, error) {
	tmp := p + ".norm"
	zin, err := openZipValid(p)
	if err != nil {
		return nil, err
	}
	var opfPath, opf string
	files := map[string]*zip.File{}
	for _, f := range zin.File {
		files[f.Name] = f
	}
	cf, ok := files["META-INF/container.xml"]
	if !ok {
		zin.Close()
		return nil, errors.New("container.xml missing")
	}
	rc, err := cf.Open()
	if err != nil {
		zin.Close()
		return nil, err
	}
	cdata, _ := io.ReadAll(rc)
	rc.Close()
	m := fullPathRe.FindStringSubmatch(string(cdata))
	if m == nil {
		zin.Close()
		return nil, errors.New("container.xml has no rootfile")
	}
	opfPath = m[1]
	of, ok := files[opfPath]
	if !ok {
		zin.Close()
		return nil, errors.New("OPF missing")
	}
	orc, err := of.Open()
	if err != nil {
		zin.Close()
		return nil, err
	}
	odata, _ := io.ReadAll(orc)
	orc.Close()
	opf = string(odata)
	newOpf, err := PatchOpf(opf, title, author, series, index)
	if err != nil {
		zin.Close()
		return nil, err
	}
	zin.Close()
	if err := copyZipReplace(p, tmp, opfPath, []byte(newOpf), nil, nil); err != nil {
		os.Remove(tmp)
		return nil, err
	}
	if err := os.Rename(tmp, p); err != nil {
		os.Remove(tmp)
		return nil, err
	}
	if err := zipTest(p); err != nil {
		return nil, errors.New("zip test failed after metadata normalisation")
	}
	return ReadEpubMeta(p), nil
}

func StagedFilename(item queue.Item, ext string) string {
	return config.SafeFilename(fmt.Sprintf("%s - %s.%s",
		queue.Str(item, "title"), config.NormalizeAuthor(queue.Str(item, "author")), ext))
}

var _ = strconv.Itoa
