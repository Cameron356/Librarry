package api

// Phase 7: Torznab provider endpoint.
//
// Exposes Librarry's own multi-indexer search as a Torznab/Newznab-compatible
// source at GET /torznab/api:
//
//	/torznab/api?t=caps&apikey=KEY
//	/torznab/api?t=search&q=...&apikey=KEY
//	/torznab/api?t=booksearch&title=...&author=...&apikey=KEY
//
// API key auth accepts ?apikey=<key> (Torznab convention), X-Api-Key header,
// Authorization: Bearer <key>, or a session cookie (same keys as /api/v1).

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/auth"
	"github.com/Cameron356/librarry/internal/search"
)

const torznabXMLNS = "http://torznab.com/schemas/2015/feed"

func xmlEsc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func torznabErr(body *bytes.Buffer, code int, desc string) {
	body.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	body.WriteString(fmt.Sprintf(`<error code="%d" description="%s"/>`, code, xmlEsc(desc)))
}

func writeTorznabError(w http.ResponseWriter, status, code int, desc string) {
	var b bytes.Buffer
	torznabErr(&b, code, desc)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(b.Bytes())
}

// authenticateTorznab accepts the key via ?apikey=, header, or cookie.
func (s *Server) authenticateTorznab(r *http.Request) (*auth.Identity, bool) {
	if key := strings.TrimSpace(r.URL.Query().Get("apikey")); key != "" {
		req := r.Clone(r.Context())
		req.Header.Set("x-api-key", key)
		if id, err := s.Auth.Authenticate(req); err == nil {
			return id, true
		}
		return nil, false
	}
	if id, err := s.Auth.Authenticate(r); err == nil {
		return id, true
	}
	return nil, false
}

func torznabCapsXML(version string) string {
	if strings.TrimSpace(version) == "" {
		version = "dev"
	}
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString("<caps>\n")
	b.WriteString(fmt.Sprintf(`  <server title="Librarry" version="%s"/>`+"\n", xmlEsc(version)))
	b.WriteString(`  <limits max="100" default="50"/>` + "\n")
	b.WriteString("  <searching>\n")
	b.WriteString(`    <search available="yes" supported="yes" supportedParams="q,author"/>` + "\n")
	b.WriteString(`    <booksearch available="yes" supported="yes" supportedParams="q,title,author"/>` + "\n")
	b.WriteString(`    <tvsearch available="no" supported="no"/>` + "\n")
	b.WriteString(`    <movie available="no" supported="no"/>` + "\n")
	b.WriteString(`    <music available="no" supported="no"/>` + "\n")
	b.WriteString("  </searching>\n")
	b.WriteString("  <categories>\n")
	b.WriteString(`    <category id="3000" name="Audio">` + "\n")
	b.WriteString(`      <subcat id="3030" name="Audio/Audiobook"/>` + "\n")
	b.WriteString("    </category>\n")
	b.WriteString(`    <category id="7000" name="Books">` + "\n")
	b.WriteString(`      <subcat id="7010" name="Books/Mags"/>` + "\n")
	b.WriteString(`      <subcat id="7020" name="Books/EBook"/>` + "\n")
	b.WriteString(`      <subcat id="7030" name="Books/Comics"/>` + "\n")
	b.WriteString(`      <subcat id="7040" name="Books/Technical"/>` + "\n")
	b.WriteString(`      <subcat id="7050" name="Books/Other"/>` + "\n")
	b.WriteString(`      <subcat id="7060" name="Books/Unknown"/>` + "\n")
	b.WriteString("    </category>\n")
	b.WriteString("  </categories>\n")
	b.WriteString("</caps>\n")
	return b.String()
}

func torznabBaseLink(r *http.Request, cfgPublicURL string) string {
	if pub := strings.TrimSpace(cfgPublicURL); pub != "" {
		return strings.TrimRight(pub, "/") + "/torznab/api"
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if xf := strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")); xf != "" {
		if i := strings.Index(xf, ","); i >= 0 {
			xf = xf[:i]
		}
		scheme = strings.TrimSpace(xf)
	}
	return scheme + "://" + r.Host + "/torznab/api"
}

func torznabItemXML(b *bytes.Buffer, h search.Hit, fallbackIndex int) {
	rel := h.Release
	guid := firstNonEmpty(rel.GUID, rel.InfoHash, rel.MD5, rel.ID)
	if guid == "" {
		guid = fmt.Sprintf("librarry-%d", fallbackIndex)
	}
	link := firstNonEmpty(rel.Link, rel.InfoURL, rel.MagnetURL)
	title := strings.TrimSpace(rel.Title)
	if title == "" {
		title = guid
	}
	size := rel.SizeBytes
	if size <= 0 {
		if rel.Attrs != nil {
			size = parseSizeBytes(rel.Attrs["size"])
		}
	}
	cats := rel.Categories
	if len(cats) == 0 {
		cats = []int{7020}
	}
	encType := "application/octet-stream"
	switch strings.ToLower(rel.Protocol) {
	case "torrent":
		encType = "application/x-bittorrent"
	case "nzb", "usenet":
		encType = "application/x-nzb"
	}
	pub := time.Now().UTC()
	if rel.PublishDate != nil {
		pub = rel.PublishDate.UTC()
	}

	b.WriteString("    <item>\n")
	b.WriteString("      <title>" + xmlEsc(title) + "</title>\n")
	b.WriteString(`      <guid isPermaLink="false">` + xmlEsc(guid) + "</guid>\n")
	if link != "" {
		b.WriteString("      <link>" + xmlEsc(link) + "</link>\n")
	}
	if rel.InfoURL != "" {
		b.WriteString("      <comments>" + xmlEsc(rel.InfoURL) + "</comments>\n")
	}
	b.WriteString("      <pubDate>" + pub.Format(time.RFC1123Z) + "</pubDate>\n")
	b.WriteString(fmt.Sprintf("      <size>%d</size>\n", size))
	for _, c := range cats {
		b.WriteString(fmt.Sprintf("      <category>%d</category>\n", c))
	}
	if link != "" {
		b.WriteString(fmt.Sprintf(`      <enclosure url="%s" length="%d" type="%s"/>`+"\n",
			xmlEsc(link), size, encType))
	}
	attr := func(name, value string) {
		if value == "" {
			return
		}
		b.WriteString(fmt.Sprintf(`      <torznab:attr name="%s" value="%s"/>`+"\n", xmlEsc(name), xmlEsc(value)))
	}
	for _, c := range cats {
		attr("category", strconv.Itoa(c))
	}
	if size > 0 {
		attr("size", strconv.FormatInt(size, 10))
	}
	attr("author", rel.Author)
	if title != "" {
		attr("booktitle", title)
	}
	if rel.Year > 0 {
		attr("year", strconv.Itoa(rel.Year))
	}
	attr("language", rel.Language)
	attr("format", rel.Format)
	attr("indexer", rel.Indexer)
	if rel.InfoHash != "" {
		attr("infohash", rel.InfoHash)
	}
	if strings.HasPrefix(strings.TrimSpace(rel.MagnetURL), "magnet:") {
		attr("magneturl", rel.MagnetURL)
	}
	if rel.Seeders != nil {
		attr("seeders", strconv.Itoa(*rel.Seeders))
	}
	if rel.Leechers != nil {
		attr("peers", strconv.Itoa(*rel.Leechers))
	}
	if rel.Grabs != nil {
		attr("grabs", strconv.Itoa(*rel.Grabs))
	}
	attr("downloadvolumefactor", "0")
	attr("uploadvolumefactor", "1")
	b.WriteString("    </item>\n")
}

func torznabSearchXML(baseLink, version string, hits []search.Hit) string {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(fmt.Sprintf(`<rss version="2.0" xmlns:atom="http://www.w3.org/2005/Atom" xmlns:torznab="%s">`+"\n", torznabXMLNS))
	b.WriteString("  <channel>\n")
	b.WriteString("    <title>Librarry</title>\n")
	b.WriteString("    <link>" + xmlEsc(baseLink) + "</link>\n")
	b.WriteString("    <description>Librarry Torznab provider</description>\n")
	b.WriteString("    <language>en-us</language>\n")
	b.WriteString(fmt.Sprintf("    <generator>Librarry %s</generator>\n", xmlEsc(version)))
	for i, h := range hits {
		torznabItemXML(&b, h, i)
	}
	b.WriteString("  </channel>\n")
	b.WriteString("</rss>\n")
	return b.String()
}

func (s *Server) handleTorznab(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeTorznabError(w, http.StatusMethodNotAllowed, 201, "Unsupported method")
		return
	}
	if _, ok := s.authenticateTorznab(r); !ok {
		writeTorznabError(w, http.StatusUnauthorized, 100, "Invalid API key")
		return
	}
	q := r.URL.Query()
	t := strings.ToLower(strings.TrimSpace(q.Get("t")))
	switch t {
	case "caps":
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write([]byte(torznabCapsXML(s.Version)))
		}
		return
	case "search", "booksearch":
		s.handleTorznabSearch(w, r, t)
		return
	case "":
		writeTorznabError(w, http.StatusBadRequest, 201, "Missing parameter: t")
		return
	default:
		writeTorznabError(w, http.StatusBadRequest, 201, "Unsupported function: t="+t)
		return
	}
}

func (s *Server) handleTorznabSearch(w http.ResponseWriter, r *http.Request, t string) {
	q := r.URL.Query()
	query := strings.TrimSpace(q.Get("q"))
	title := strings.TrimSpace(q.Get("title"))
	author := strings.TrimSpace(q.Get("author"))
	if t == "booksearch" && query == "" {
		query = title
	}
	if query == "" {
		query = title
	}
	if query == "" && author != "" {
		query = author
	}
	if query == "" {
		writeTorznabError(w, http.StatusBadRequest, 201, "Missing parameter: q")
		return
	}
	limit := 50
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > 100 {
		limit = 100
	}
	offset := 0
	if raw := strings.TrimSpace(q.Get("offset")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			offset = n
		}
	}
	cats := []int{}
	if raw := strings.TrimSpace(q.Get("cat")); raw != "" {
		for _, part := range strings.Split(raw, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && n > 0 {
				cats = append(cats, n)
			}
		}
	}
	eng := search.NewEngine(s.DB, s.Cfg)
	res, err := eng.Search(r.Context(), search.Request{
		Query:      query,
		Title:      title,
		Author:     author,
		Limit:      offset + limit,
		Mode:       search.ModeInteractive,
		Categories: cats,
	})
	if err != nil {
		writeTorznabError(w, http.StatusInternalServerError, 900, "Internal search error")
		return
	}
	hits := res.Releases
	if offset > 0 {
		if offset >= len(hits) {
			hits = nil
		} else {
			hits = hits[offset:]
		}
	}
	if len(hits) > limit {
		hits = hits[:limit]
	}
	publicURL := ""
	if s.Cfg != nil {
		publicURL = s.Cfg.API.PublicURL
	}
	baseLink := torznabBaseLink(r, publicURL)
	out := torznabSearchXML(baseLink, s.Version, hits)
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(out))
	}
}

var _ = url.QueryEscape
