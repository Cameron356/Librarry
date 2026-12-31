package dbimport

import (
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/Cameron356/librarry/internal/seriesmap"
)

// SeriesMapEntry is one entry of series-map.json.
type SeriesMapEntry struct {
	Title       string   `json:"title"`
	AuthorLast  string   `json:"author_last"`
	TitleTokens []string `json:"title_tokens"`
	Dst         string   `json:"dst"`
	Filename    string   `json:"filename"`
}

// ParsedSeriesMap is a normalised series-map row ready for insertion.
type ParsedSeriesMap struct {
	SeriesName  string
	Author      string
	BookTitle   string
	NumRaw      string
	SeriesIndex *float64
	Dst         string
	Relpath     string
	Path        string
	Format      string
	Mismatch    bool
}

var seriesMapFilenameRe = regexp.MustCompile(`^(.+?) (\d{2,3}) - (.+?) - (.+)$`)

var allowedFormats = map[string]bool{
	"epub": true, "pdf": true, "mobi": true, "azw3": true, "azw": true, "cbz": true, "cbr": true, "other": true,
}

func splitDst(dst string) (author, series string) {
	d := strings.Trim(strings.ReplaceAll(dst, "\\", "/"), "/")
	parts := []string{}
	for _, p := range strings.Split(d, "/") {
		p = strings.TrimSpace(p)
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return "", ""
	}
	series = parts[len(parts)-1]
	if len(parts) > 1 {
		author = parts[0]
	}
	return author, series
}

func parseSeriesMap(entries []SeriesMapEntry, libraryRoot string) []ParsedSeriesMap {
	out := make([]ParsedSeriesMap, 0, len(entries))
	root := strings.TrimRight(strings.ReplaceAll(libraryRoot, "\\", "/"), "/")
	for _, e := range entries {
		dst := strings.Trim(strings.ReplaceAll(strings.TrimSpace(e.Dst), "\\", "/"), "/")
		if dst == "" {
			continue
		}
		dstAuthor, seriesName := splitDst(dst)
		if seriesName == "" {
			continue
		}
		filename := strings.TrimSpace(e.Filename)
		numRaw := ""
		var idx *float64
		bookTitle := strings.TrimSpace(e.Title)
		authorRaw := dstAuthor
		if m := seriesMapFilenameRe.FindStringSubmatch(filename); m != nil {
			numRaw = m[2]
			if f, err := strconv.ParseFloat(numRaw, 64); err == nil {
				idx = &f
			}
			if bookTitle == "" {
				bookTitle = strings.TrimSpace(m[3])
			}
			if authorRaw == "" {
				authorRaw = strings.TrimSpace(m[4])
			}
		}
		if bookTitle == "" {
			continue
		}
		mismatch := false
		if strings.TrimSpace(e.AuthorLast) != "" && authorRaw != "" {
			want := strings.ToLower(strings.TrimSpace(e.AuthorLast))
			got := seriesmap.SweepAuthorLast(authorRaw)
			if want != got {
				mismatch = true
			}
		}
		if len(e.TitleTokens) > 0 && strings.TrimSpace(e.Title) != "" {
			want := append([]string(nil), e.TitleTokens...)
			sort.Strings(want)
			gotMap := seriesmap.SweepTokens(e.Title)
			got := make([]string, 0, len(gotMap))
			for k := range gotMap {
				got = append(got, k)
			}
			sort.Strings(got)
			if strings.Join(want, " ") != strings.Join(got, " ") {
				mismatch = true
			}
		}
		ext := strings.ToLower(strings.TrimPrefix(path.Ext(filename), "."))
		format := "epub"
		nameWithExt := filename
		if allowedFormats[ext] && ext != "" {
			format = ext
		} else {
			nameWithExt = filename + ".epub"
		}
		relpath := dst + "/" + nameWithExt
		fullPath := relpath
		if root != "" {
			fullPath = root + "/" + relpath
		} else {
			fullPath = "/" + relpath
		}
		out = append(out, ParsedSeriesMap{
			SeriesName:  seriesName,
			Author:      authorRaw,
			BookTitle:   bookTitle,
			NumRaw:      numRaw,
			SeriesIndex: idx,
			Dst:         dst,
			Relpath:     relpath,
			Path:        fullPath,
			Format:      format,
			Mismatch:    mismatch,
		})
	}
	return out
}
