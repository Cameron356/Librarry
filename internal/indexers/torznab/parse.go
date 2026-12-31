package torznab

import (
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	htmlRe    = regexp.MustCompile(`(?i)^\s*(<!doctype\s+html|<html\b)`)
	tagRe     = regexp.MustCompile(`(?i)[\[\(]\s*(epub|pdf|mobi|azw3|azw|fb2|cbz|cbr|txt)\s*[\]\)]`)
	yearRe    = regexp.MustCompile(`\(((?:19|20)\d{2})\)`)
	hex40Re   = regexp.MustCompile(`(?i)^[0-9a-f]{40}$`)
	hex32Re   = regexp.MustCompile(`(?i)^[0-9a-f]{32}$`)
	btihRe    = regexp.MustCompile(`(?i)urn:btih:([0-9a-z]+)`)
	bracketRe = regexp.MustCompile(`\[[^\]]*\]`)
	authorSep = regexp.MustCompile(`\s+-\s+`)
)

func isHTMLBody(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if htmlRe.MatchString(s) {
		return true
	}
	// An HTML error page that does not start with a doctype.
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "<") && !strings.Contains(low, "<rss") &&
		!strings.Contains(low, "<caps") && !strings.Contains(low, "<channel") &&
		!strings.HasPrefix(low, "<?xml") {
		return strings.Contains(low, "<html") || strings.Contains(low, "<body") || strings.Contains(low, "<head")
	}
	return false
}

// charsetReader supports ISO-8859-1 / windows-1252 feeds without extra deps.
func charsetReader(charset string, input io.Reader) (io.Reader, error) {
	cs := strings.ToLower(strings.TrimSpace(charset))
	switch cs {
	case "iso-8859-1", "latin1", "latin-1", "iso8859-1", "windows-1252", "cp1252", "us-ascii", "ascii":
		raw, err := io.ReadAll(input)
		if err != nil {
			return nil, err
		}
		var b strings.Builder
		b.Grow(len(raw) * 2)
		for _, c := range raw {
			r := rune(c)
			if r >= 0x80 && r <= 0x9f && (cs == "windows-1252" || cs == "cp1252") {
				mapped := win1252Extra[r]
				if mapped == 0 {
					mapped = '?'
				}
				r = mapped
			}
			b.WriteRune(r)
		}
		return strings.NewReader(b.String()), nil
	}
	return nil, fmt.Errorf("unsupported charset %q", charset)
}

var win1252Extra = map[rune]rune{
	0x80: 0x20AC, 0x82: 0x201A, 0x83: 0x0192, 0x84: 0x201E, 0x85: 0x2026,
	0x86: 0x2020, 0x87: 0x2021, 0x88: 0x02C6, 0x89: 0x2030, 0x8A: 0x0160,
	0x8B: 0x2039, 0x8C: 0x0152, 0x8E: 0x017D, 0x91: 0x2018, 0x92: 0x2019,
	0x93: 0x201C, 0x94: 0x201D, 0x95: 0x2022, 0x96: 0x2013, 0x97: 0x2014,
	0x98: 0x02DC, 0x99: 0x2122, 0x9A: 0x0161, 0x9B: 0x203A, 0x9C: 0x0153,
	0x9E: 0x017E, 0x9F: 0x0178,
}

type rssDoc struct {
	Channel struct {
		Items []rssItem `xml:"item"`
	} `xml:"channel"`
}

type rawAttr struct {
	XMLName xml.Name
	Name    string `xml:"name,attr"`
	Value   string `xml:"value,attr"`
}

type rssItem struct {
	Title       string `xml:"title"`
	Guid        string `xml:"guid"`
	Link        string `xml:"link"`
	Comments    string `xml:"comments"`
	PubDate     string `xml:"pubDate"`
	Description string `xml:"description"`
	Enclosure   struct {
		URL    string `xml:"url,attr"`
		Type   string `xml:"type,attr"`
		Length string `xml:"length,attr"`
	} `xml:"enclosure"`
	Attrs []rawAttr `xml:",any"`
}

func parsePubDate(s string) *time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	for _, layout := range []string{
		time.RFC1123Z, time.RFC1123, time.RFC3339, time.RFC3339Nano,
		"Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST",
		"2006-01-02T15:04:05Z0700", "2006-01-02 15:04:05",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			u := t.UTC()
			return &u
		}
	}
	return nil
}

func stripTags(s string) string {
	return strings.TrimSpace(bracketRe.ReplaceAllString(s, " "))
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

type parseParams struct {
	IndexerID   int64
	IndexerName string
	Kind        string
	APIKey      string
}

// ParseSearch parses an RSS search response into releases.
func ParseSearch(body []byte, p parseParams) ([]Release, error) {
	txt := string(body)
	trimmed := strings.TrimSpace(txt)
	if trimmed == "" {
		return []Release{}, nil
	}
	if isHTMLBody(trimmed) {
		return nil, fmt.Errorf("unexpected HTML response (indexer rejected key or is down)")
	}
	var doc rssDoc
	dec := xml.NewDecoder(strings.NewReader(txt))
	dec.CharsetReader = charsetReader
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("invalid search XML: %v", err)
	}
	out := []Release{}
	seen := map[string]bool{}
	for _, it := range doc.Channel.Items {
		title := strings.TrimSpace(it.Title)
		if title == "" {
			continue
		}
		attrs := map[string]string{}
		cats := []int{}
		for _, a := range it.Attrs {
			name := strings.ToLower(strings.TrimSpace(a.Name))
			if name == "" {
				continue
			}
			attrs[name] = strings.TrimSpace(a.Value)
			if name == "category" {
				if n, err := strconv.Atoi(strings.TrimSpace(a.Value)); err == nil {
					cats = append(cats, n)
				}
			}
		}
		guid := firstNonEmpty(it.Guid, it.Link, it.Comments)
		guid = strings.TrimSpace(guid)
		dedupeKey := guid
		if dedupeKey == "" {
			dedupeKey = title
		}
		if seen[dedupeKey] {
			continue
		}
		seen[dedupeKey] = true

		protocol := p.Kind
		if protocol == "newznab" {
			protocol = "nzb"
		} else {
			protocol = "torrent"
		}
		encType := strings.ToLower(it.Enclosure.Type)
		encURL := strings.TrimSpace(it.Enclosure.URL)
		link := strings.TrimSpace(it.Link)
		if encType == "application/x-nzb" {
			protocol = "nzb"
		} else if encType == "application/x-bittorrent" {
			protocol = "torrent"
		}

		infoHash := strings.ToLower(strings.TrimSpace(attrs["infohash"]))
		if infoHash == "" {
			if m := btihRe.FindStringSubmatch(guid); m != nil {
				infoHash = strings.ToLower(m[1])
			} else if hex40Re.MatchString(guid) {
				infoHash = strings.ToLower(guid)
			} else if hex32Re.MatchString(guid) {
				infoHash = strings.ToLower(guid)
			}
		}
		md5 := ""
		if hex32Re.MatchString(guid) {
			md5 = strings.ToLower(guid)
		}
		if attrs["magneturl"] != "" || strings.TrimSpace(attrs["infohash"]) != "" {
			protocol = "torrent"
		} else if p.Kind != "newznab" && infoHash != "" {
			protocol = "torrent"
		}
		if encType == "application/x-nzb" {
			protocol = "nzb"
		}

		year := 0
		if y, err := strconv.Atoi(strings.TrimSpace(attrs["year"])); err == nil {
			year = y
		}
		if year == 0 {
			if m := yearRe.FindStringSubmatch(title); m != nil {
				if y, err := strconv.Atoi(m[1]); err == nil {
					year = y
				}
			}
		}
		format := strings.ToLower(strings.TrimSpace(attrs["format"]))
		if format == "" {
			format = strings.TrimPrefix(strings.ToLower(strings.TrimSpace(attrs["ext"])), ".")
		}
		if format == "" {
			if m := tagRe.FindStringSubmatch(title); m != nil {
				format = strings.ToLower(m[1])
			}
		}
		if format == "" {
			if m := regexp.MustCompile(`(?i)\.(epub|pdf|mobi|azw3|azw)\b`).FindStringSubmatch(title); m != nil {
				format = strings.ToLower(m[1])
			}
		}
		lang := attrs["language"]
		if lang == "" {
			lang = attrs["lang"]
		}
		if strings.TrimSpace(lang) == "" {
			lang = "en"
		}
		size := int64(0)
		if v, err := strconv.ParseInt(strings.TrimSpace(attrs["size"]), 10, 64); err == nil {
			size = v
		} else if v, err := strconv.ParseInt(strings.TrimSpace(it.Enclosure.Length), 10, 64); err == nil {
			size = v
		}
		author := strings.TrimSpace(attrs["author"])
		if author == "" {
			// Heuristic: "Author - Title ..." prefix.
			if parts := authorSep.Split(title, 2); len(parts) == 2 && len(parts[0]) <= 60 {
				author = strings.TrimSpace(parts[0])
			}
		}
		infoURL := strings.TrimSpace(it.Comments)
		if infoURL == "" && (strings.HasPrefix(strings.ToLower(guid), "http://") || strings.HasPrefix(strings.ToLower(guid), "https://")) {
			infoURL = guid
		}

		// Link normalisation (append apikey when missing on nzb links).
		nzbLink := firstNonEmpty(link, encURL)
		if protocol == "nzb" && nzbLink != "" && p.APIKey != "" && !strings.Contains(nzbLink, "apikey=") {
			sep := "?"
			if strings.Contains(nzbLink, "?") {
				sep = "&"
			}
			nzbLink = nzbLink + sep + "apikey=" + p.APIKey
		}
		if link != "" && protocol == "nzb" && p.APIKey != "" && !strings.Contains(link, "apikey=") {
			sep := "?"
			if strings.Contains(link, "?") {
				sep = "&"
			}
			link = link + sep + "apikey=" + p.APIKey
		}

		magnet := strings.TrimSpace(attrs["magneturl"])
		if protocol == "torrent" {
			if magnet == "" && infoHash != "" {
				magnet = "magnet:?xt=urn:btih:" + infoHash + "&dn=" + urlQueryEscape(title)
			}
			if magnet == "" {
				magnet = link
			}
		} else {
			magnet = ""
		}

		rel := Release{
			ID:          p.IndexerName + ":" + firstNonEmpty(guid, md5, title),
			Indexer:     p.IndexerName,
			IndexerID:   p.IndexerID,
			Kind:        p.Kind,
			GUID:        guid,
			Title:       title,
			Author:      author,
			Format:      format,
			Language:    lang,
			Year:        year,
			SizeBytes:   size,
			Categories:  cats,
			PublishDate: parsePubDate(it.PubDate),
			Protocol:    protocol,
			InfoURL:     infoURL,
			InfoHash:    infoHash,
			MD5:         md5,
			MagnetURL:   magnet,
			Link:        firstNonEmpty(nzbLink, link, encURL),
			Attrs:       attrs,
		}
		if v, ok := attrs["seeders"]; ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				rel.Seeders = &n
			}
		}
		if v, ok := attrs["leechers"]; ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				rel.Leechers = &n
			}
		}
		if v, ok := attrs["grabs"]; ok {
			if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				rel.Grabs = &n
			}
		}
		rel.Attrs["link"] = rel.Link
		out = append(out, rel)
	}
	return out, nil
}

func urlQueryEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else if c == ' ' {
			b.WriteByte('+')
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
