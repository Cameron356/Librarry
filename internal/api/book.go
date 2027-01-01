package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/store"
)

func (s *Server) httpClient() *http.Client {
	if s.HTTPClient != nil {
		return s.HTTPClient
	}
	return &http.Client{Timeout: 8 * time.Second}
}

func (s *Server) handleListBooks(w http.ResponseWriter, r *http.Request) {
	page, pageSize, offset, err := parsePage(r)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	seriesID, err := parseInt64Query(r, "series_id")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	mon, err := parseBoolQuery(r, "monitored")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	hasFile, err := parseBoolQuery(r, "has_file")
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	q := r.URL.Query()
	items, total, err := s.DB.ListBooks(r.Context(), store.BookFilter{
		SeriesID: seriesID, Monitored: mon, Status: q.Get("status"), Query: q.Get("q"),
		HasFile: hasFile, Limit: pageSize, Offset: offset,
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		out = append(out, structToMap(&items[i]))
	}
	writeCollection(w, page, pageSize, total, out)
}

func (s *Server) historyJSON(h *store.History) map[string]any {
	return map[string]any{
		"id":          h.ID,
		"book_id":     h.BookID,
		"series_id":   h.SeriesID,
		"series":      h.Series,
		"title":       h.Title,
		"num":         h.Num,
		"event_type":  h.EventType,
		"source":      h.Source,
		"download_id": h.DownloadID,
		"data":        jsonValueOr(h.Data, "{}"),
		"occurred_at": h.OccurredAt,
	}
}

func (s *Server) bookDetail(r *http.Request, b *store.Book) (map[string]any, error) {
	out := structToMap(b)
	files, err := s.DB.ListFilesByBook(r.Context(), b.ID)
	if err != nil {
		return nil, err
	}
	filesOut := make([]map[string]any, 0, len(files))
	for i := range files {
		filesOut = append(filesOut, structToMap(&files[i]))
	}
	out["files"] = filesOut
	editions, err := s.DB.ListEditionsByBook(r.Context(), b.ID)
	if err != nil {
		return nil, err
	}
	edOut := make([]map[string]any, 0, len(editions))
	for i := range editions {
		edOut = append(edOut, structToMap(&editions[i]))
	}
	out["editions"] = edOut
	if q, err := s.DB.QueueByBook(r.Context(), b.ID); err == nil && q != nil {
		out["queue"] = map[string]any{
			"id": q.ID, "status": q.Status, "stage": q.Stage, "verified": q.Verified, "reason": q.Reason,
		}
	} else {
		out["queue"] = nil
	}
	hist, err := s.DB.HistoryByBook(r.Context(), b.ID, 50)
	if err != nil {
		return nil, err
	}
	hOut := make([]map[string]any, 0, len(hist))
	for i := range hist {
		hOut = append(hOut, s.historyJSON(&hist[i]))
	}
	out["history"] = hOut
	return out, nil
}

func (s *Server) handleGetBook(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid book id", nil)
		return
	}
	b, err := s.DB.GetBook(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "book not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	out, err := s.bookDetail(r, b)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleCreateBook(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SeriesID    *int64   `json:"series_id"`
		SeriesIndex *float64 `json:"series_index"`
		Title       string   `json:"title"`
		Author      string   `json:"author"`
		Year        *int64   `json:"year"`
		ISBN        string   `json:"isbn"`
		Monitored   *bool    `json:"monitored"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	title := strings.TrimSpace(body.Title)
	if title == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "title is required", map[string]any{"field": "title"})
		return
	}
	if body.SeriesID != nil {
		if _, err := s.DB.GetSeries(r.Context(), *body.SeriesID); err != nil {
			if isNotExist(err) {
				writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "series_id does not exist", map[string]any{"field": "series_id"})
				return
			}
			s.internalError(w, r, err)
			return
		}
	}
	tn := store.TitleNorm(title)
	if existing, err := s.DB.BookBySeriesTitle(r.Context(), body.SeriesID, tn); err == nil && existing != nil {
		writeError(w, r, http.StatusConflict, "conflict", "book already exists in this series",
			map[string]any{"code": "book_exists", "existing_id": existing.ID})
		return
	}
	monitored := true
	if body.Monitored != nil {
		monitored = *body.Monitored
	}
	b := &store.Book{
		SeriesID: body.SeriesID, SeriesIndex: body.SeriesIndex, Title: title, TitleNorm: tn,
		Author: body.Author, Year: body.Year, ISBN: body.ISBN, Language: "en",
		Monitored: monitored, Sources: []string{"api"},
	}
	if body.SeriesIndex != nil {
		b.SeriesIndexRaw = strings.TrimRight(strings.TrimRight(fmt.Sprintf("%g", *body.SeriesIndex), "0"), ".")
	}
	if monitored {
		b.Status = "wanted"
	} else {
		b.Status = "unmonitored"
	}
	if err := s.DB.CreateBook(r.Context(), b); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeError(w, r, http.StatusConflict, "conflict", "book already exists in this series", map[string]any{"code": "book_exists"})
			return
		}
		s.internalError(w, r, err)
		return
	}
	if fresh, err := s.DB.GetBook(r.Context(), b.ID); err == nil {
		b = fresh
	}
	w.Header().Set("Location", "/api/v1/book/"+itoa(b.ID))
	writeJSON(w, http.StatusCreated, structToMap(b))
}

var validBookStatuses = map[string]bool{
	"wanted": true, "searching": true, "grabbed": true, "imported": true,
	"missing": true, "failed": true, "unmonitored": true,
}

func (s *Server) handlePatchBook(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid book id", nil)
		return
	}
	b, err := s.DB.GetBook(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "book not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	var body struct {
		Title          *string  `json:"title"`
		SeriesIndex    *float64 `json:"series_index"`
		SeriesIndexRaw *string  `json:"series_index_raw"`
		Year           *int64   `json:"year"`
		ISBN           *string  `json:"isbn"`
		Monitored      *bool    `json:"monitored"`
		Status         *string  `json:"status"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	if body.Title != nil {
		t := strings.TrimSpace(*body.Title)
		if t == "" {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "title cannot be empty", map[string]any{"field": "title"})
			return
		}
		tn := store.TitleNorm(t)
		if tn != b.TitleNorm {
			if existing, qerr := s.DB.BookBySeriesTitle(r.Context(), b.SeriesID, tn); qerr == nil && existing != nil && existing.ID != b.ID {
				writeError(w, r, http.StatusConflict, "conflict", "book title clashes", map[string]any{"code": "book_exists", "existing_id": existing.ID})
				return
			}
		}
		b.Title = t
		b.TitleNorm = tn
	}
	if body.SeriesIndex != nil {
		b.SeriesIndex = body.SeriesIndex
	}
	if body.SeriesIndexRaw != nil {
		b.SeriesIndexRaw = *body.SeriesIndexRaw
	}
	if body.Year != nil {
		b.Year = body.Year
	}
	if body.ISBN != nil {
		b.ISBN = *body.ISBN
	}
	if body.Status != nil {
		if !validBookStatuses[*body.Status] {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "invalid status", map[string]any{"field": "status"})
			return
		}
		b.Status = *body.Status
	}
	if body.Monitored != nil {
		b.Monitored = *body.Monitored
		if !*body.Monitored {
			b.Status = "unmonitored"
		} else if b.Status == "unmonitored" {
			b.Status = "wanted"
		}
	}
	if err := s.DB.UpdateBook(r.Context(), b); err != nil {
		s.internalError(w, r, err)
		return
	}
	if fresh, err := s.DB.GetBook(r.Context(), id); err == nil {
		b = fresh
	}
	writeJSON(w, http.StatusOK, structToMap(b))
}

func (s *Server) handleDeleteBook(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid book id", nil)
		return
	}
	force := r.URL.Query().Get("force") == "true"
	if _, err := s.DB.GetBook(r.Context(), id); err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "book not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	qN, hN, err := s.DB.BookTrackedCounts(r.Context(), id)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if (qN > 0 || hN > 0) && !force {
		writeError(w, r, http.StatusConflict, "conflict", "book has tracked items",
			map[string]any{"code": "book_has_tracked_items", "queue": qN, "history": hN})
		return
	}
	if force {
		err = s.DB.CascadeDeleteBook(r.Context(), id)
	} else {
		err = s.DB.DeleteBook(r.Context(), id)
	}
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "book not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeNoContent(w)
}

// ---- external metadata lookup (no DB writes) ----

type lookupResult struct {
	Title        string `json:"title"`
	Author       string `json:"author"`
	Year         any    `json:"year"`
	ISBN         string `json:"isbn"`
	Language     string `json:"language"`
	Publisher    string `json:"publisher"`
	Pages        any    `json:"pages"`
	CoverURL     string `json:"cover_url"`
	Description  string `json:"description,omitempty"`
	Source       string `json:"source"`
	SourceID     string `json:"source_id"`
	EditionCount any    `json:"edition_count"`
}

func (s *Server) handleBookLookup(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	free := strings.TrimSpace(q.Get("q"))
	isbn := strings.TrimSpace(q.Get("isbn"))
	title := strings.TrimSpace(q.Get("title"))
	author := strings.TrimSpace(q.Get("author"))
	if free == "" && isbn == "" && title == "" && author == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "q, isbn, title or author is required", map[string]any{"field": "q"})
		return
	}
	query := free
	if query == "" {
		parts := []string{}
		if isbn != "" {
			parts = append(parts, "isbn:"+isbn)
		}
		if title != "" {
			parts = append(parts, "title:"+title)
		}
		if author != "" {
			parts = append(parts, "author:"+author)
		}
		query = strings.Join(parts, " ")
	}
	resp := map[string]any{"query": query, "results": []lookupResult{}}
	results, err := s.lookupOpenLibrary(r, query)
	if err != nil || len(results) == 0 {
		if gres, gerr := s.lookupGoogleBooks(r, query); gerr == nil && len(gres) > 0 {
			results = gres
			err = nil
		}
	}
	if err != nil {
		resp["note"] = "provider unavailable: " + err.Error()
		writeJSON(w, http.StatusOK, resp)
		return
	}
	if results == nil {
		results = []lookupResult{}
	}
	resp["results"] = results
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) lookupOpenLibrary(r *http.Request, query string) ([]lookupResult, error) {
	u := "https://openlibrary.org/search.json?limit=5&q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(r.Context(), "GET", u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "librarry/"+s.Version)
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("openlibrary HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Docs []struct {
			Title            string   `json:"title"`
			AuthorName       []string `json:"author_name"`
			FirstPublishYear any      `json:"first_publish_year"`
			ISBN             []string `json:"isbn"`
			Language         []string `json:"language"`
			Publisher        []string `json:"publisher"`
			Pages            any      `json:"number_of_pages_median"`
			CoverID          any      `json:"cover_i"`
			Key              string   `json:"key"`
			EditionCount     any      `json:"edition_count"`
			FirstSentence    []string `json:"first_sentence"`
		} `json:"docs"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	out := []lookupResult{}
	for _, d := range parsed.Docs {
		res := lookupResult{
			Title: d.Title, Author: strings.Join(d.AuthorName, ", "),
			Year: d.FirstPublishYear, Pages: d.Pages,
			Source: "openlibrary", SourceID: d.Key, EditionCount: d.EditionCount,
		}
		if len(d.FirstSentence) > 0 {
			res.Description = truncateSnippet(strings.Join(d.FirstSentence, " "), 240)
		}
		if len(d.ISBN) > 0 {
			res.ISBN = d.ISBN[0]
		}
		if len(d.Language) > 0 {
			res.Language = strings.TrimPrefix(d.Language[0], "/languages/")
		}
		if len(d.Publisher) > 0 {
			res.Publisher = d.Publisher[0]
		}
		if id, ok := numToInt(d.CoverID); ok {
			res.CoverURL = fmt.Sprintf("https://covers.openlibrary.org/b/id/%d-M.jpg", id)
		}
		out = append(out, res)
	}
	return out, nil
}

func (s *Server) lookupGoogleBooks(r *http.Request, query string) ([]lookupResult, error) {
	u := "https://www.googleapis.com/books/v1/volumes?maxResults=5&q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(r.Context(), "GET", u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := s.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("googlebooks HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Items []struct {
			ID         string `json:"id"`
			VolumeInfo struct {
				Title         string   `json:"title"`
				Authors       []string `json:"authors"`
				PublishedDate string   `json:"publishedDate"`
				Publisher     string   `json:"publisher"`
				PageCount     any      `json:"pageCount"`
				Language      string   `json:"language"`
				Description   string   `json:"description"`
				ImageLinks    struct {
					Thumbnail string `json:"thumbnail"`
				} `json:"imageLinks"`
				IndustryIdentifiers []struct {
					Type       string `json:"type"`
					Identifier string `json:"identifier"`
				} `json:"industryIdentifiers"`
			} `json:"volumeInfo"`
		} `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, err
	}
	out := []lookupResult{}
	for _, it := range parsed.Items {
		vi := it.VolumeInfo
		res := lookupResult{
			Title: vi.Title, Author: strings.Join(vi.Authors, ", "),
			Publisher: vi.Publisher, Pages: vi.PageCount, Language: vi.Language,
			CoverURL: vi.ImageLinks.Thumbnail, Source: "googlebooks", SourceID: it.ID,
			Description: truncateSnippet(vi.Description, 240),
		}
		if y := parseYear(vi.PublishedDate); y != 0 {
			res.Year = y
		}
		for _, id := range vi.IndustryIdentifiers {
			if strings.HasPrefix(id.Type, "ISBN") {
				res.ISBN = id.Identifier
				break
			}
		}
		out = append(out, res)
	}
	return out, nil
}

func truncateSnippet(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return strings.TrimSpace(s[:n]) + "…"
}

func parseYear(s string) int {
	if len(s) >= 4 {
		if y, err := strconv.Atoi(s[:4]); err == nil {
			return y
		}
	}
	return 0
}

func numToInt(v any) (int64, bool) {
	switch t := v.(type) {
	case float64:
		return int64(t), true
	case int64:
		return t, true
	case json.Number:
		n, err := t.Int64()
		return n, err == nil
	}
	return 0, false
}
