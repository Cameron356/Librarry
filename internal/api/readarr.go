package api

// Phase 7: Readarr v1 API shim for Prowlarr "Add Application -> Readarr".
//
// Prowlarr's Readarr application implementation (NzbDrone.Core/Applications/
// Readarr) talks to this subset of the Readarr v1 API:
//
//	GET    /api/v1/system/status            (ReadarrStatus: {"version": ...})
//	GET    /api/v1/rootfolder               (root folders, for app-sync fields)
//	GET    /api/v1/qualityprofile
//	GET    /api/v1/languageprofile
//	GET    /api/v1/metadataprofile
//	GET    /api/v1/indexer/schema           (Newznab + Torznab templates; Prowlarr
//	                                         builds its sync fields from this)
//	GET    /api/v1/indexer                  (JSON *array* of Readarr indexers)
//	POST   /api/v1/indexer[?forceSave=true] (add indexer; Prowlarr pushes a
//	                                         per-indexer Prowlarr Torznab proxy URL)
//	GET    /api/v1/indexer/{id}
//	PUT    /api/v1/indexer/{id}[?forceSave=true]
//	DELETE /api/v1/indexer/{id}
//	POST   /api/v1/indexer/test             (connection test during Add App)
//
// Auth is Prowlarr's convention: header X-Api-Key (case-insensitive) carrying a
// Librarry API key (bootstrap [api] api_key or one created with `librarry
// apikey create`), admin role for indexer mutations.
//
// The shim is mounted unambiguously at /readarr/api/v1 (Prowlarr "Readarr
// Server" = http://librarry:8787/readarr) and is also reachable on the normal
// /api/v1 paths when the request identifies itself as Prowlarr/Readarr (UA or
// ?readarr=1), keeping the native Librarry /api/v1/indexer shape unchanged.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Cameron356/librarry/internal/indexers"
	"github.com/Cameron356/librarry/internal/store"
)

const readarrMaskedKey = "********"

type readarrField struct {
	Name     string  `json:"name"`
	Value    any     `json:"value"`
	Type     string  `json:"type,omitempty"`
	Advanced bool    `json:"advanced,omitempty"`
	Section  *string `json:"section,omitempty"`
	Hidden   *string `json:"hidden,omitempty"`
}

type readarrIndexer struct {
	ID                      int64          `json:"id"`
	EnableRss               bool           `json:"enableRss"`
	EnableAutomaticSearch   bool           `json:"enableAutomaticSearch"`
	EnableInteractiveSearch bool           `json:"enableInteractiveSearch"`
	Priority                int            `json:"priority"`
	Name                    string         `json:"name"`
	ImplementationName      string         `json:"implementationName,omitempty"`
	Implementation          string         `json:"implementation"`
	ConfigContract          string         `json:"configContract,omitempty"`
	InfoLink                string         `json:"infoLink,omitempty"`
	DownloadClientID        *int64         `json:"downloadClientId"`
	Tags                    []int          `json:"tags"`
	Fields                  []readarrField `json:"fields"`
	Protocol                string         `json:"protocol,omitempty"`
}

var prowlarrIndexerIDRe = regexp.MustCompile(`/(\d{1,3})(?:/(?:api)?/?)?$`)

func parseProwlarrIndexerID(baseURL string) int64 {
	m := prowlarrIndexerIDRe.FindStringSubmatch(strings.TrimSpace(baseURL))
	if len(m) != 2 {
		return 0
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	return n
}

// joinTorznabURL combines a Readarr baseUrl ("http://prowlarr:9696/1/") and
// apiPath ("/api") into the full Torznab endpoint Librarry's client calls.
func joinTorznabURL(baseURL, apiPath string) string {
	b := strings.TrimSpace(baseURL)
	if b == "" {
		return ""
	}
	ap := strings.TrimSpace(apiPath)
	if ap == "" {
		ap = "/api"
	}
	if !strings.HasPrefix(ap, "/") {
		ap = "/" + ap
	}
	u := strings.TrimRight(b, "/")
	if strings.HasSuffix(strings.ToLower(u), strings.ToLower(strings.TrimRight(ap, "/"))) {
		return u
	}
	return u + ap
}

func (ri readarrIndexer) field(name string) *readarrField {
	for i := range ri.Fields {
		if strings.EqualFold(strings.TrimSpace(ri.Fields[i].Name), name) {
			return &ri.Fields[i]
		}
	}
	return nil
}

func (ri readarrIndexer) fieldStr(name string) string {
	f := ri.field(name)
	if f == nil || f.Value == nil {
		return ""
	}
	if s, ok := f.Value.(string); ok {
		return strings.TrimSpace(s)
	}
	return strings.TrimSpace(fmt.Sprintf("%v", f.Value))
}

func (ri readarrIndexer) fieldInt(name string) (int, bool) {
	f := ri.field(name)
	if f == nil || f.Value == nil {
		return 0, false
	}
	switch t := f.Value.(type) {
	case float64:
		return int(t), true
	case int:
		return t, true
	case int64:
		return int(t), true
	case json.Number:
		n, err := t.Int64()
		return int(n), err == nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		return n, err == nil
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func (ri readarrIndexer) fieldBool(name string) (bool, bool) {
	f := ri.field(name)
	if f == nil || f.Value == nil {
		return false, false
	}
	switch t := f.Value.(type) {
	case bool:
		return t, true
	case float64:
		return t != 0, true
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s == "true" || s == "1" || s == "yes", true
	}
	return false, false
}

func toIntList(v any) []int {
	out := []int{}
	add := func(x any) {
		switch t := x.(type) {
		case float64:
			out = append(out, int(t))
		case int:
			out = append(out, t)
		case int64:
			out = append(out, int(t))
		case json.Number:
			if n, err := t.Int64(); err == nil {
				out = append(out, int(n))
			}
		case string:
			for _, part := range strings.Split(t, ",") {
				part = strings.TrimSpace(part)
				if n, err := strconv.Atoi(part); err == nil {
					out = append(out, n)
				}
			}
		}
	}
	switch t := v.(type) {
	case []any:
		for _, x := range t {
			add(x)
		}
	case []int:
		out = append(out, t...)
	case []string:
		for _, x := range t {
			add(x)
		}
	case string:
		add(t)
	case float64, int, int64, json.Number:
		add(t)
	}
	return out
}

func (ri readarrIndexer) fieldCats() []int {
	f := ri.field("categories")
	if f == nil || f.Value == nil {
		return []int{}
	}
	return toIntList(f.Value)
}

func readarrImpl(impl, protocol string) string {
	switch strings.ToLower(strings.TrimSpace(impl)) {
	case "newznab":
		return "Newznab"
	case "torznab":
		return "Torznab"
	case "":
		if strings.EqualFold(protocol, "usenet") {
			return "Newznab"
		}
		return "Torznab"
	}
	if strings.EqualFold(strings.TrimSpace(impl), "torznab") {
		return "Torznab"
	}
	if strings.EqualFold(strings.TrimSpace(impl), "newznab") {
		return "Newznab"
	}
	return "Torznab"
}

func readarrProtocol(protocol, impl string) string {
	p := strings.ToLower(strings.TrimSpace(protocol))
	switch p {
	case "usenet", "nzb", "newznab":
		return "usenet"
	case "torrent", "torznab":
		return "torrent"
	}
	if strings.EqualFold(impl, "Newznab") {
		return "usenet"
	}
	return "torrent"
}

func readarrKindFor(impl string) string {
	if strings.EqualFold(impl, "Newznab") {
		return "newznab"
	}
	return "torznab"
}

func extraMap(row *store.Indexer) map[string]any {
	out := map[string]any{}
	if row == nil {
		return out
	}
	_ = json.Unmarshal([]byte(row.Extra), &out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

func extraString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func extraBoolFlag(m map[string]any, key string) bool {
	switch t := m[key].(type) {
	case bool:
		return t
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s == "true" || s == "1"
	case float64:
		return t != 0
	}
	return false
}

func decodeCatsJSON(raw string) []int {
	out := []int{}
	if strings.TrimSpace(raw) != "" {
		if json.Unmarshal([]byte(raw), &out) != nil {
			out = []int{}
		}
	}
	return out
}

// readarrFromRow renders a stored indexer as a Readarr IndexerResource. The
// original Prowlarr proxy baseUrl/apiPath/categories are preserved so Prowlarr
// can re-map remote indexer IDs (AppIndexerRegex on baseUrl).
func readarrFromRow(row *store.Indexer) readarrIndexer {
	ex := extraMap(row)
	impl := extraString(ex, "readarr_implementation")
	if impl == "" {
		switch row.Kind {
		case "newznab":
			impl = "Newznab"
		case "torznab":
			impl = "Torznab"
		case "libgen":
			impl = "Libgen"
		case "zlib_phone":
			impl = "ZlibPhone"
		default:
			impl = "Torznab"
		}
	}
	protocol := extraString(ex, "readarr_protocol")
	if protocol == "" {
		protocol = readarrProtocol("", impl)
	}
	baseURL := extraString(ex, "readarr_base_url")
	if baseURL == "" {
		baseURL = row.URL
	}
	apiPath := extraString(ex, "readarr_api_path")
	if apiPath == "" {
		apiPath = row.APIPath
	}
	if apiPath == "" {
		apiPath = "/api"
	}
	cats := decodeCatsJSON(row.Categories)
	if len(cats) == 0 {
		cats = []int{7000}
	}
	stored := map[string]any{}
	if m, ok := ex["readarr_fields"].(map[string]any); ok {
		stored = m
	}
	val := func(name string, def any) any {
		if v, ok := stored[name]; ok && v != nil {
			return v
		}
		return def
	}
	maskedKey := ""
	if row.APIKey != "" {
		maskedKey = readarrMaskedKey
	}
	fields := []readarrField{
		{Name: "baseUrl", Value: baseURL, Type: "url"},
		{Name: "apiPath", Value: apiPath, Type: "textbox"},
		{Name: "apiKey", Value: maskedKey, Type: "password"},
		{Name: "categories", Value: cats, Type: "select"},
		{Name: "minimumSeeders", Value: val("minimumSeeders", 1), Type: "number"},
		{Name: "seedCriteria.seedRatio", Value: val("seedCriteria.seedRatio", nil), Type: "number"},
		{Name: "seedCriteria.seedTime", Value: val("seedCriteria.seedTime", 0), Type: "number"},
		{Name: "seedCriteria.discographySeedTime", Value: val("seedCriteria.discographySeedTime", 0), Type: "number"},
		{Name: "rejectBlocklistedTorrentHashesWhileGrabbing", Value: val("rejectBlocklistedTorrentHashesWhileGrabbing", false), Type: "checkbox"},
	}
	// Preserve any additional non-Prowlarr fields stored from an update.
	seen := map[string]bool{}
	for _, f := range fields {
		seen[f.Name] = true
	}
	extraNames := make([]string, 0, len(stored))
	for name := range stored {
		if !seen[name] && !strings.EqualFold(name, "apiKey") && !strings.EqualFold(name, "baseUrl") &&
			!strings.EqualFold(name, "apiPath") && !strings.EqualFold(name, "categories") {
			extraNames = append(extraNames, name)
		}
	}
	sortStrings(extraNames)
	for _, name := range extraNames {
		fields = append(fields, readarrField{Name: name, Value: stored[name]})
	}
	return readarrIndexer{
		ID:                      row.ID,
		EnableRss:               true,
		EnableAutomaticSearch:   row.EnableAutomaticSearch,
		EnableInteractiveSearch: row.EnableInteractiveSearch,
		Priority:                row.Priority,
		Name:                    row.Name,
		ImplementationName:      impl,
		Implementation:          impl,
		ConfigContract:          impl + "Settings",
		InfoLink:                "https://wiki.servarr.com/readarr/settings#indexer-settings",
		DownloadClientID:        nil,
		Tags:                    []int{},
		Fields:                  fields,
		Protocol:                protocol,
	}
}

func sortStrings(v []string) {
	for i := 1; i < len(v); i++ {
		for j := i; j > 0 && v[j] < v[j-1]; j-- {
			v[j], v[j-1] = v[j-1], v[j]
		}
	}
}

func decodeReadarrIndexer(raw []byte) (readarrIndexer, error) {
	var ri readarrIndexer
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&ri); err != nil {
		return ri, err
	}
	if ri.Tags == nil {
		ri.Tags = []int{}
	}
	if ri.Fields == nil {
		ri.Fields = []readarrField{}
	}
	return ri, nil
}

// readarrIndexerFromBody builds/updates a store row from a Readarr payload.
func (s *Server) readarrIndexerFromBody(ri readarrIndexer, existing *store.Indexer) (*store.Indexer, error) {
	name := strings.TrimSpace(ri.Name)
	if name == "" {
		return nil, errors.New("name is required")
	}
	baseURL := ri.fieldStr("baseUrl")
	if baseURL == "" {
		return nil, errors.New("fields.baseUrl is required")
	}
	if u, err := url.Parse(baseURL); err != nil || u.Scheme == "" || u.Host == "" {
		return nil, errors.New("fields.baseUrl is not a valid URL")
	}
	apiPath := ri.fieldStr("apiPath")
	if apiPath == "" {
		apiPath = "/api"
	}
	if !strings.HasPrefix(apiPath, "/") {
		apiPath = "/" + apiPath
	}
	apiKey := ri.fieldStr("apiKey")
	if apiKey == readarrMaskedKey || strings.HasPrefix(apiKey, "••••") {
		apiKey = ""
	}
	if apiKey == "" && existing != nil {
		apiKey = existing.APIKey
	}
	impl := readarrImpl(ri.Implementation, ri.Protocol)
	protocol := readarrProtocol(ri.Protocol, impl)
	kind := readarrKindFor(impl)
	cats := ri.fieldCats()
	if len(cats) == 0 {
		if existing != nil {
			cats = decodeCatsJSON(existing.Categories)
		}
	}
	if len(cats) == 0 {
		cats = []int{7000, 7020}
	}
	priority := ri.Priority
	if priority <= 0 {
		if existing != nil && existing.Priority > 0 {
			priority = existing.Priority
		} else {
			priority = 25
		}
	}
	auto := ri.EnableAutomaticSearch
	inter := ri.EnableInteractiveSearch
	if !ri.EnableRss && !auto && !inter {
		auto, inter = true, true
	}
	ex := map[string]any{}
	if existing != nil {
		ex = extraMap(existing)
	}
	fieldsMap := map[string]any{}
	if old, ok := ex["readarr_fields"].(map[string]any); ok {
		for k, v := range old {
			fieldsMap[k] = v
		}
	}
	for _, f := range ri.Fields {
		n := strings.TrimSpace(f.Name)
		if n == "" || strings.EqualFold(n, "apiKey") || strings.EqualFold(n, "baseUrl") ||
			strings.EqualFold(n, "apiPath") || strings.EqualFold(n, "categories") {
			continue
		}
		fieldsMap[n] = f.Value
	}
	ex["readarr"] = true
	ex["readarr_base_url"] = baseURL
	ex["readarr_api_path"] = apiPath
	ex["readarr_implementation"] = impl
	ex["readarr_protocol"] = protocol
	ex["readarr_fields"] = fieldsMap
	if pid := parseProwlarrIndexerID(baseURL); pid > 0 {
		ex["prowlarr_indexer_id"] = pid
	}
	if p := strings.ToLower(strings.TrimSpace(protocol)); p != "" {
		ex["protocol"] = p
	}
	extraRaw, _ := json.Marshal(ex)
	catsRaw, _ := json.Marshal(cats)
	row := &store.Indexer{
		Name:                    name,
		Kind:                    kind,
		URL:                     joinTorznabURL(baseURL, apiPath),
		APIKey:                  apiKey,
		APIPath:                 apiPath,
		Categories:              string(catsRaw),
		Priority:                priority,
		Enabled:                 true,
		EnableAutomaticSearch:   auto,
		EnableInteractiveSearch: inter,
		Extra:                   string(extraRaw),
	}
	if existing != nil {
		row.ID = existing.ID
		row.CreatedAt = existing.CreatedAt
		row.UpdatedAt = existing.UpdatedAt
	}
	return row, nil
}

// isReadarrRequest reports whether a request on the shared /api/v1 routes
// should use Readarr shapes (Prowlarr/Readarr UA or explicit marker).
func isReadarrRequest(r *http.Request) bool {
	ua := strings.ToLower(r.Header.Get("User-Agent"))
	if strings.Contains(ua, "prowlarr") || strings.Contains(ua, "readarr") {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Librarry-Readarr")), "1") {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(r.URL.Query().Get("readarr"))) {
	case "1", "true", "yes":
		return true
	}
	return false
}

func looksLikeReadarrIndexerBody(raw []byte) bool {
	probe := map[string]json.RawMessage{}
	if json.Unmarshal(raw, &probe) != nil {
		return false
	}
	if _, ok := probe["fields"]; !ok {
		return false
	}
	_, hasImpl := probe["implementation"]
	return hasImpl
}

func readRawBody(r *http.Request) ([]byte, error) {
	if r.Body == nil {
		return nil, errors.New("request body required")
	}
	defer r.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("request body required")
	}
	return raw, nil
}

// ---- Readarr handlers ----

func (s *Server) readarrListIndexers(w http.ResponseWriter, r *http.Request) {
	rows, err := s.DB.ListIndexers(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]readarrIndexer, 0, len(rows))
	for i := range rows {
		out = append(out, readarrFromRow(&rows[i]))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) readarrGetIndexer(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid indexer id", nil)
		return
	}
	row, err := s.DB.GetIndexer(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "indexer not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, readarrFromRow(row))
}

func (s *Server) readarrCreateIndexerRaw(w http.ResponseWriter, r *http.Request, raw []byte) {
	ri, err := decodeReadarrIndexer(raw)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	if strings.TrimSpace(ri.Name) == "" {
		writeReadarrValidation(w, "name", "name is required", ri.Name)
		return
	}
	var existing *store.Indexer
	if row, gerr := s.DB.IndexerByName(r.Context(), strings.TrimSpace(ri.Name)); gerr == nil && row != nil {
		if !extraBoolFlag(extraMap(row), "readarr") {
			writeReadarrValidation(w, "name", "an indexer with this name already exists", ri.Name)
			return
		}
		existing = row
	}
	row, verr := s.readarrIndexerFromBody(ri, existing)
	if verr != nil {
		writeReadarrValidation(w, "fields", verr.Error(), ri.fieldStr("baseUrl"))
		return
	}
	if existing != nil {
		if err := s.DB.UpdateIndexer(r.Context(), row); err != nil {
			s.internalError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, readarrFromRow(row))
		return
	}
	if err := s.DB.CreateIndexer(r.Context(), row); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, readarrFromRow(row))
}

func (s *Server) readarrUpdateIndexerRaw(w http.ResponseWriter, r *http.Request, raw []byte) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid indexer id", nil)
		return
	}
	existing, err := s.DB.GetIndexer(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "indexer not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	ri, derr := decodeReadarrIndexer(raw)
	if derr != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", derr.Error(), nil)
		return
	}
	newName := strings.TrimSpace(ri.Name)
	if newName == "" {
		newName = existing.Name
		ri.Name = newName
	}
	if newName != existing.Name {
		if other, oerr := s.DB.IndexerByName(r.Context(), newName); oerr == nil && other != nil && other.ID != existing.ID {
			writeReadarrValidation(w, "name", "an indexer with this name already exists", newName)
			return
		}
	}
	row, verr := s.readarrIndexerFromBody(ri, existing)
	if verr != nil {
		writeReadarrValidation(w, "fields", verr.Error(), ri.fieldStr("baseUrl"))
		return
	}
	if err := s.DB.UpdateIndexer(r.Context(), row); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, readarrFromRow(row))
}

func (s *Server) readarrDeleteIndexer(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid indexer id", nil)
		return
	}
	if err := s.DB.DeleteIndexer(r.Context(), id); err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "indexer not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeNoContent(w)
}

func writeReadarrValidation(w http.ResponseWriter, property, message string, attempted any) {
	writeJSON(w, http.StatusBadRequest, []map[string]any{{
		"propertyName":   property,
		"errorMessage":   message,
		"severity":       "error",
		"attemptedValue": attempted,
	}})
}

func (s *Server) readarrTestIndexerRaw(w http.ResponseWriter, r *http.Request, raw []byte) {
	ri, err := decodeReadarrIndexer(raw)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "bad_request", err.Error(), nil)
		return
	}
	if err := s.probeReadarrIndexer(r.Context(), ri); err != nil {
		writeReadarrValidation(w, "baseUrl", err.Error(), ri.fieldStr("baseUrl"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "message": "Connection successful"})
}

func (s *Server) probeReadarrIndexer(ctx context.Context, ri readarrIndexer) error {
	base := ri.fieldStr("baseUrl")
	if base == "" {
		return errors.New("fields.baseUrl is required")
	}
	apiPath := ri.fieldStr("apiPath")
	if apiPath == "" {
		apiPath = "/api"
	}
	apiKey := ri.fieldStr("apiKey")
	target := joinTorznabURL(base, apiPath)
	u, err := url.Parse(target)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return errors.New("fields.baseUrl is not a valid URL")
	}
	q := u.Query()
	q.Set("t", "caps")
	if apiKey != "" && apiKey != readarrMaskedKey {
		q.Set("apikey", apiKey)
	}
	u.RawQuery = q.Encode()
	client := s.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, "GET", u.String(), nil)
	if err != nil {
		return errors.New("fields.baseUrl is not a valid URL")
	}
	if apiKey != "" && apiKey != readarrMaskedKey {
		req.Header.Set("X-Api-Key", apiKey)
	}
	req.Header.Set("User-Agent", "librarry-readarr-shim/"+s.Version)
	resp, err := client.Do(req)
	if err != nil {
		return errors.New(indexers.ScrubSecret(err.Error(), apiKey))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("unable to connect to indexer: HTTP %d", resp.StatusCode)
	}
	low := strings.ToLower(string(body))
	if !strings.Contains(low, "<caps") && !strings.Contains(low, "\"categories\"") {
		return errors.New("unable to connect to indexer: response is not Torznab/Newznab caps")
	}
	return nil
}

// readarrIndexerSchema returns the Newznab and Torznab templates Prowlarr
// reads from GET /api/v1/indexer/schema. Prowlarr copies only the syncFields
// (baseUrl, apiPath, apiKey, categories, minimumSeeders, seed criteria,
// rejectBlocklistedTorrentHashesWhileGrabbing), so all of them must exist.
func readarrIndexerSchema() []readarrIndexer {
	mkFields := func() []readarrField {
		return []readarrField{
			{Name: "baseUrl", Value: nil, Type: "url"},
			{Name: "apiPath", Value: "/api", Type: "textbox"},
			{Name: "apiKey", Value: nil, Type: "password"},
			{Name: "categories", Value: []int{7000}, Type: "select"},
			{Name: "minimumSeeders", Value: 1, Type: "number"},
			{Name: "seedCriteria.seedRatio", Value: nil, Type: "number"},
			{Name: "seedCriteria.seedTime", Value: 0, Type: "number"},
			{Name: "seedCriteria.discographySeedTime", Value: 0, Type: "number"},
			{Name: "rejectBlocklistedTorrentHashesWhileGrabbing", Value: false, Type: "checkbox"},
		}
	}
	mk := func(impl, protocol string) readarrIndexer {
		return readarrIndexer{
			EnableRss:               true,
			EnableAutomaticSearch:   true,
			EnableInteractiveSearch: true,
			Priority:                25,
			Name:                    impl,
			ImplementationName:      impl,
			Implementation:          impl,
			ConfigContract:          impl + "Settings",
			InfoLink:                "https://wiki.servarr.com/readarr/settings#indexer-settings",
			Tags:                    []int{},
			Fields:                  mkFields(),
			Protocol:                protocol,
		}
	}
	return []readarrIndexer{mk("Newznab", "usenet"), mk("Torznab", "torrent")}
}

func (s *Server) handleReadarrIndexerSchema(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, readarrIndexerSchema())
}

func (s *Server) readarrRootFolders(w http.ResponseWriter, r *http.Request) {
	path := "/books"
	if s.Cfg != nil && strings.TrimSpace(s.Cfg.LibraryDir) != "" {
		path = s.Cfg.LibraryDir
	}
	name := "Books"
	if i := strings.LastIndex(strings.TrimRight(path, "/"), "/"); i >= 0 && i+1 < len(strings.TrimRight(path, "/")) {
		name = strings.TrimRight(path, "/")[i+1:]
	}
	writeJSON(w, http.StatusOK, []map[string]any{{
		"id":                      1,
		"path":                    path,
		"name":                    name,
		"defaultMetadataProfileId": 1,
		"defaultQualityProfileId":  1,
		"defaultLanguageProfileId": 1,
		"defaultTags":             []int{},
		"isCalibreLibrary":        false,
		"freeSpace":               0,
		"totalSpace":              0,
		"unmappedFolders":         []any{},
		"accessible":              true,
		"isDefault":               true,
	}})
}

func (s *Server) readarrQualityProfiles(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, []map[string]any{{
		"id":                1,
		"name":              "Any",
		"upgradeAllowed":    false,
		"cutoff":            0,
		"items":             []any{},
		"minFormatScore":    0,
		"cutoffFormatScore": 0,
		"formatItems":       []any{},
	}})
}

func (s *Server) readarrLanguageProfiles(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, []map[string]any{{
		"id":             1,
		"name":           "English",
		"upgradeAllowed": false,
		"cutoff":         1,
		"languages": []map[string]any{{
			"id":       1,
			"name":     "English",
			"language": map[string]any{"id": 1, "name": "English"},
		}},
	}})
}

func (s *Server) readarrMetadataProfiles(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, []map[string]any{{
		"id":                 1,
		"name":               "Standard",
		"deleteEmptyFolders": false,
		"metadataSettings": map[string]any{
			"writeAudioTags":        "no",
			"scrubAudioTags":        false,
			"writeBookTags":         "newFiles",
			"updateCovers":          true,
		},
	}})
}

// readarrHandler is the standalone Readarr-compatible router mounted at
// /readarr/api/v1. All routes require an admin API key (Prowlarr X-Api-Key).
func (s *Server) readarrHandler() http.Handler {
	r := chi.NewRouter()
	r.Use(s.Auth.Middleware)
	r.Use(s.adminOnly)
	r.NotFound(func(w http.ResponseWriter, req *http.Request) {
		writeError(w, req, http.StatusNotFound, "not_found", "route not found", nil)
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, req *http.Request) {
		writeError(w, req, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil)
	})

	r.Get("/system/status", s.handleStatus)
	r.Get("/rootfolder", s.readarrRootFolders)
	r.Get("/qualityprofile", s.readarrQualityProfiles)
	r.Get("/languageprofile", s.readarrLanguageProfiles)
	r.Get("/metadataprofile", s.readarrMetadataProfiles)

	r.Get("/indexer/schema", s.handleReadarrIndexerSchema)
	r.Get("/indexer", s.readarrListIndexers)
	r.Post("/indexer", func(w http.ResponseWriter, req *http.Request) {
		raw, err := readRawBody(req)
		if err != nil {
			s.badBody(w, req, err)
			return
		}
		s.readarrCreateIndexerRaw(w, req, raw)
	})
	r.Post("/indexer/test", func(w http.ResponseWriter, req *http.Request) {
		raw, err := readRawBody(req)
		if err != nil {
			s.badBody(w, req, err)
			return
		}
		s.readarrTestIndexerRaw(w, req, raw)
	})
	r.Get("/indexer/{id}", s.readarrGetIndexer)
	r.Put("/indexer/{id}", func(w http.ResponseWriter, req *http.Request) {
		raw, err := readRawBody(req)
		if err != nil {
			s.badBody(w, req, err)
			return
		}
		s.readarrUpdateIndexerRaw(w, req, raw)
	})
	r.Delete("/indexer/{id}", s.readarrDeleteIndexer)
	return r
}

// ---- dual-dispatch wrappers for the shared /api/v1 namespace ----

func (s *Server) handleListIndexersDual(w http.ResponseWriter, r *http.Request) {
	if isReadarrRequest(r) {
		s.readarrListIndexers(w, r)
		return
	}
	s.handleListIndexers(w, r)
}

func (s *Server) handleGetIndexerDual(w http.ResponseWriter, r *http.Request) {
	if isReadarrRequest(r) {
		s.readarrGetIndexer(w, r)
		return
	}
	s.handleGetIndexer(w, r)
}

func (s *Server) handleCreateIndexerDual(w http.ResponseWriter, r *http.Request) {
	raw, err := readRawBody(r)
	if err != nil {
		s.badBody(w, r, err)
		return
	}
	if isReadarrRequest(r) || looksLikeReadarrIndexerBody(raw) {
		s.readarrCreateIndexerRaw(w, r, raw)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	s.handleCreateIndexer(w, r)
}

func (s *Server) handlePutIndexerDual(w http.ResponseWriter, r *http.Request) {
	raw, err := readRawBody(r)
	if err != nil {
		s.badBody(w, r, err)
		return
	}
	if isReadarrRequest(r) || looksLikeReadarrIndexerBody(raw) {
		s.readarrUpdateIndexerRaw(w, r, raw)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	s.handlePutIndexer(w, r)
}

func (s *Server) handleTestIndexerDual(w http.ResponseWriter, r *http.Request) {
	raw, err := readRawBody(r)
	if err != nil {
		s.badBody(w, r, err)
		return
	}
	if isReadarrRequest(r) || looksLikeReadarrIndexerBody(raw) {
		s.readarrTestIndexerRaw(w, r, raw)
		return
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	s.handleTestIndexerUnsaved(w, r)
}
