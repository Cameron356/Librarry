package downloadclients

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/store"
)

type sabClient struct {
	name     string
	protocol string
	base     string
	apiKey   string
	user     string
	pass     string
	category string
	extra    map[string]any
	http     *http.Client

	catMu     sync.Mutex
	catsReady bool
	cats      map[string]bool
}

func newSABnzbd(dc *store.DownloadClient, box *crypto.Box) *sabClient {
	scheme := "http"
	if dc.UseSSL {
		scheme = "https"
	}
	port := int64(8080)
	if dc.Port != nil && *dc.Port > 0 {
		port = *dc.Port
	}
	base := fmt.Sprintf("%s://%s:%d%s", scheme, dc.Host, port, strings.TrimRight(dc.URLBase, "/"))
	return &sabClient{
		name:     dc.Name,
		protocol: dc.Protocol,
		base:     base + "/api",
		apiKey:   secretFrom(dc.APIKeyEnc, box),
		user:     dc.Username,
		pass:     secretFrom(dc.PasswordEnc, box),
		category: dc.Category,
		extra:    extraMap(dc.Extra),
		http:     &http.Client{Timeout: 15 * time.Second},
	}
}

func (s *sabClient) Kind() string     { return "sabnzbd" }
func (s *sabClient) Name() string     { return s.name }
func (s *sabClient) Protocol() string { return s.protocol }

// call performs one form-encoded POST to /api and decodes the JSON response,
// trimming any JSONP prefix. Error messages are scrubbed of the API key.
func (s *sabClient) call(ctx context.Context, params url.Values) (map[string]any, int, error) {
	params.Set("output", "json")
	if s.apiKey != "" {
		params.Set("apikey", s.apiKey)
	} else {
		if s.user != "" {
			params.Set("ma_username", s.user)
		}
		if s.pass != "" {
			params.Set("ma_password", s.pass)
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, "POST", s.base, strings.NewReader(params.Encode()))
	if err != nil {
		return nil, 0, errors.New(scrubSAB(err.Error(), s.apiKey))
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, 0, errors.New(scrubSAB(err.Error(), s.apiKey))
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if rerr != nil {
		return nil, resp.StatusCode, errors.New(scrubSAB(rerr.Error(), s.apiKey))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.StatusCode, fmt.Errorf("sabnzbd HTTP %d", resp.StatusCode)
	}
	text := strings.TrimSpace(string(body))
	if i := strings.Index(text, "{"); i > 0 {
		text = text[i:]
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return nil, resp.StatusCode, errors.New(scrubSAB("invalid sabnzbd response: "+truncate(text, 80), s.apiKey))
	}
	return out, resp.StatusCode, nil
}

func scrubSAB(msg, key string) string {
	if key != "" {
		msg = strings.ReplaceAll(msg, key, "••••")
	}
	return msg
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

func (s *sabClient) Test(ctx context.Context) TestResult {
	start := time.Now()
	res := TestResult{Details: map[string]any{}}
	defer func() { res.ElapsedMS = time.Since(start).Milliseconds() }()
	out, status, err := s.call(ctx, url.Values{"mode": {"version"}})
	if err != nil {
		res.Message = err.Error()
		return res
	}
	res.Details["status"] = status
	version, _ := out["version"].(string)
	if version == "" {
		res.Message = "unexpected response"
		return res
	}
	res.Details["version"] = version
	res.OK = true
	res.Message = "sabnzbd " + version
	if cats, _, cerr := s.call(ctx, url.Values{"mode": {"get_cats"}}); cerr == nil {
		res.Details["categories"] = sabCategories(cats)
	}
	return res
}

func sabCategories(m map[string]any) []string {
	out := []string{}
	list, _ := m["categories"].([]any)
	for _, e := range list {
		switch t := e.(type) {
		case string:
			out = append(out, t)
		case map[string]any:
			name, _ := t["category"].(string)
			if name == "" {
				name, _ = t["name"].(string)
			}
			if name != "" {
				out = append(out, name)
			}
		}
	}
	return out
}

func (s *sabClient) ensureCategory(ctx context.Context, cat string) error {
	if cat == "" {
		return nil
	}
	s.catMu.Lock()
	defer s.catMu.Unlock()
	if !s.catsReady {
		s.cats = map[string]bool{}
		if out, _, err := s.call(ctx, url.Values{"mode": {"get_cats"}}); err == nil {
			for _, c := range sabCategories(out) {
				s.cats[strings.ToLower(c)] = true
			}
			s.catsReady = true
		}
	}
	if s.cats[strings.ToLower(cat)] {
		return nil
	}
	params := url.Values{"mode": {"add_cat"}, "name": {cat}}
	if dir := extraString(s.extra, "category_dir"); dir != "" {
		params.Set("dir", dir)
	}
	out, _, err := s.call(ctx, params)
	if err != nil {
		return err
	}
	if ok, exists := out["status"].(bool); exists && !ok {
		if msg, _ := out["error"].(string); msg != "" && !strings.Contains(strings.ToLower(msg), "exist") {
			return errors.New(scrubSAB(msg, s.apiKey))
		}
	}
	s.cats[strings.ToLower(cat)] = true
	return nil
}

func (s *sabClient) Add(ctx context.Context, req AddRequest) (string, error) {
	cat := req.Category
	if cat == "" {
		cat = s.category
	}
	if err := s.ensureCategory(ctx, cat); err != nil {
		return "", err
	}
	params := url.Values{
		"mode":    {"addurl"},
		"name":    {req.URL},
		"cat":     {cat},
		"nzbname": {req.Title},
	}
	if p := extraInt(s.extra, "priority"); p != 0 {
		params.Set("priority", strconv.Itoa(p))
	}
	out, _, err := s.call(ctx, params)
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 4") {
			return "", Permanent(err)
		}
		return "", err
	}
	if ok, exists := out["status"].(bool); exists && !ok {
		msg, _ := out["error"].(string)
		if msg == "" {
			msg = "sabnzbd addurl failed"
		}
		return "", Permanent(errors.New(scrubSAB(msg, s.apiKey)))
	}
	ids, _ := out["nzo_ids"].([]any)
	if len(ids) == 0 {
		return "", Permanent(errors.New("sabnzbd addurl returned no nzo_ids"))
	}
	last, _ := ids[len(ids)-1].(string)
	if last == "" {
		return "", Permanent(errors.New("sabnzbd addurl returned empty nzo id"))
	}
	return last, nil
}

func numVal(v any) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case string:
		f, _ := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f
	}
	return 0
}

func strVal(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func mapSabQueueState(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch {
	case s == "":
		return "unknown"
	case s == "queued":
		return "queued"
	case s == "completed":
		return "completed"
	case strings.HasPrefix(s, "paused"):
		return "paused"
	case s == "downloading" || s == "fetching" || s == "grabbing" || s == "propagating" ||
		s == "checking" || s == "quickcheck" || strings.Contains(s, "downloading"):
		return "downloading"
	case strings.Contains(s, "fail"):
		return "failed"
	}
	return "unknown"
}

func (s *sabClient) Status(ctx context.Context, ids []string) (map[string]Status, error) {
	out := map[string]Status{}
	for _, id := range ids {
		out[id] = Status{ID: id, State: "unknown"}
	}
	queueOut, _, qerr := s.call(ctx, url.Values{"mode": {"queue"}})
	histOut, _, herr := s.call(ctx, url.Values{"mode": {"history"}, "limit": {"100"}})
	if qerr != nil && herr != nil {
		return nil, qerr
	}
	if qerr == nil {
		if qm, ok := queueOut["queue"].(map[string]any); ok {
			if slots, ok := qm["slots"].([]any); ok {
				for _, e := range slots {
					slot, ok := e.(map[string]any)
					if !ok {
						continue
					}
					id := strVal(slot["nzo_id"])
					if id == "" {
						continue
					}
					mb := numVal(slot["mb"])
					mbleft := numVal(slot["mbleft"])
					out[id] = Status{
						ID:            id,
						Name:          strVal(slot["filename"]),
						State:         mapSabQueueState(strVal(slot["status"])),
						Progress:      numVal(slot["percentage"]),
						SizeBytes:     mb * 1e6,
						SizeLeftBytes: mbleft * 1e6,
						Category:      strVal(slot["cat"]),
					}
				}
			}
		}
	}
	if herr == nil {
		if hm, ok := histOut["history"].(map[string]any); ok {
			if slots, ok := hm["slots"].([]any); ok {
				for _, e := range slots {
					slot, ok := e.(map[string]any)
					if !ok {
						continue
					}
					id := strVal(slot["nzo_id"])
					if id == "" {
						continue
					}
					st := Status{
						ID:       id,
						Name:     strVal(slot["name"]),
						SavePath: strVal(slot["storage"]),
						Category: strVal(slot["category"]),
					}
					raw := strings.ToLower(strings.TrimSpace(strVal(slot["status"])))
					switch {
					case raw == "completed":
						st.State = "completed"
						st.Progress = 100
					case strings.Contains(raw, "fail"):
						st.State = "failed"
						st.Message = strVal(slot["fail_message"])
					default:
						st.State = "unknown"
					}
					// Terminal history entries are authoritative; an unknown
					// history status only fills in ids not seen in the queue.
					if st.State != "unknown" {
						out[id] = st
					} else if _, exists := out[id]; !exists && (len(ids) == 0 || containsStr(ids, id)) {
						out[id] = st
					}
				}
			}
		}
	}
	return out, nil
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func (s *sabClient) Remove(ctx context.Context, id string, deleteFiles bool) error {
	del := "0"
	if deleteFiles {
		del = "1"
	}
	var firstErr error
	for _, mode := range []string{"queue", "history"} {
		params := url.Values{
			"mode":      {mode},
			"name":      {"delete"},
			"value":     {id},
			"del_files": {del},
		}
		out, _, err := s.call(ctx, params)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if ok, exists := out["status"].(bool); exists && !ok {
			msg, _ := out["error"].(string)
			low := strings.ToLower(msg)
			if strings.Contains(low, "not ") || strings.Contains(low, "no such") || strings.Contains(low, "does not exist") || strings.Contains(low, "missing") {
				continue
			}
			if firstErr == nil && msg != "" {
				firstErr = errors.New(scrubSAB(msg, s.apiKey))
			}
		}
	}
	return firstErr
}
