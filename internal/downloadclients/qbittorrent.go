package downloadclients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/store"
)

type qbClient struct {
	name     string
	protocol string
	base     string
	username string
	password string
	category string
	extra    map[string]any
	http     *http.Client

	mu       sync.Mutex
	loggedIn bool
}

func newQBittorrent(dc *store.DownloadClient, box *crypto.Box) *qbClient {
	scheme := "http"
	if dc.UseSSL {
		scheme = "https"
	}
	port := int64(8080)
	if dc.Port != nil && *dc.Port > 0 {
		port = *dc.Port
	}
	jar, _ := cookiejar.New(nil)
	base := fmt.Sprintf("%s://%s:%d%s", scheme, dc.Host, port, strings.TrimRight(dc.URLBase, "/"))
	return &qbClient{
		name:     dc.Name,
		protocol: dc.Protocol,
		base:     base,
		username: dc.Username,
		password: secretFrom(dc.PasswordEnc, box),
		category: dc.Category,
		extra:    extraMap(dc.Extra),
		http:     &http.Client{Timeout: 15 * time.Second, Jar: jar},
	}
}

func (q *qbClient) Kind() string     { return "qbittorrent" }
func (q *qbClient) Name() string     { return q.name }
func (q *qbClient) Protocol() string { return q.protocol }

func (q *qbClient) login(ctx context.Context) error {
	form := url.Values{"username": {q.username}, "password": {q.password}}
	req, err := http.NewRequestWithContext(ctx, "POST", q.base+"/api/v2/auth/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", q.base+"/")
	resp, err := q.http.Do(req)
	if err != nil {
		return errors.New(scrubQB(err.Error(), q.password))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	text := strings.TrimSpace(string(body))
	if strings.Contains(text, "Fails.") {
		return Permanent(errors.New("qBittorrent login failed (IP possibly banned)"))
	}
	if resp.StatusCode != 200 || (!strings.Contains(text, "Ok.") && text != "Ok") {
		return Permanent(fmt.Errorf("qBittorrent login failed (HTTP %d)", resp.StatusCode))
	}
	q.mu.Lock()
	q.loggedIn = true
	q.mu.Unlock()
	return nil
}

func scrubQB(msg, pass string) string {
	if pass != "" {
		msg = strings.ReplaceAll(msg, pass, "••••")
	}
	return msg
}

func (q *qbClient) ensureLogin(ctx context.Context) error {
	q.mu.Lock()
	ok := q.loggedIn
	q.mu.Unlock()
	if ok {
		return nil
	}
	return q.login(ctx)
}

// do performs an authenticated request, re-logging in once on 403.
func (q *qbClient) do(ctx context.Context, method, path string, build func() (*http.Request, error)) (*http.Response, error) {
	if err := q.ensureLogin(ctx); err != nil {
		return nil, err
	}
	for attempt := 0; attempt < 2; attempt++ {
		req, err := build()
		if err != nil {
			return nil, err
		}
		req.Method = method
		req.Header.Set("Referer", q.base+"/")
		resp, err := q.http.Do(req)
		if err != nil {
			return nil, errors.New(scrubQB(err.Error(), q.password))
		}
		if resp.StatusCode == http.StatusForbidden && attempt == 0 {
			resp.Body.Close()
			q.mu.Lock()
			q.loggedIn = false
			q.mu.Unlock()
			if lerr := q.login(ctx); lerr != nil {
				return nil, lerr
			}
			continue
		}
		return resp, nil
	}
	return nil, errors.New("qBittorrent request rejected (403)")
}

func (q *qbClient) getJSON(ctx context.Context, path string, dst any) (int, error) {
	resp, err := q.do(ctx, "GET", path, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, "GET", q.base+path, nil)
	})
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("qbittorrent HTTP %d", resp.StatusCode)
	}
	if dst != nil && len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, dst); err != nil {
			return resp.StatusCode, fmt.Errorf("invalid qbittorrent response: %s", truncate(string(body), 80))
		}
	}
	return resp.StatusCode, nil
}

func (q *qbClient) Test(ctx context.Context) TestResult {
	start := time.Now()
	res := TestResult{Details: map[string]any{}}
	defer func() { res.ElapsedMS = time.Since(start).Milliseconds() }()
	if err := q.login(ctx); err != nil {
		res.Message = err.Error()
		return res
	}
	res.Details["login_status"] = 200
	var version string
	req, err := q.do(ctx, "GET", "/api/v2/app/version", func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, "GET", q.base+"/api/v2/app/version", nil)
	})
	if err != nil {
		res.Message = err.Error()
		return res
	}
	vbody, _ := io.ReadAll(io.LimitReader(req.Body, 1024))
	req.Body.Close()
	status := req.StatusCode
	version = strings.TrimSpace(string(vbody))
	if status < 200 || status >= 300 {
		res.Message = fmt.Sprintf("qbittorrent HTTP %d", status)
		return res
	}
	res.Details["status"] = status
	if version == "" {
		res.Message = "unexpected response"
		return res
	}
	res.Details["version"] = version
	res.OK = true
	res.Message = "qbittorrent " + version
	var cats any
	if _, cerr := q.getJSON(ctx, "/api/v2/torrents/categories", &cats); cerr == nil {
		res.Details["categories"] = cats
	}
	return res
}

func parseMagnetHash(raw string) string {
	low := strings.ToLower(raw)
	i := strings.Index(low, "xt=urn:btih:")
	if i < 0 {
		return ""
	}
	rest := low[i+len("xt=urn:btih:"):]
	for j, r := range rest {
		if r == '&' || r == '#' {
			rest = rest[:j]
			break
		}
	}
	rest = strings.TrimSpace(rest)
	if len(rest) == 40 || len(rest) == 32 {
		return rest
	}
	return ""
}

func (q *qbClient) listCategoryHashes(ctx context.Context, cat string) (map[string]bool, error) {
	out := map[string]bool{}
	path := "/api/v2/torrents/info?limit=50"
	if cat != "" {
		path += "&category=" + url.QueryEscape(cat)
	}
	var list []map[string]any
	if _, err := q.getJSON(ctx, path, &list); err != nil {
		return nil, err
	}
	for _, t := range list {
		if h, ok := t["hash"].(string); ok && h != "" {
			out[strings.ToLower(h)] = true
		}
	}
	return out, nil
}

func (q *qbClient) Add(ctx context.Context, req AddRequest) (string, error) {
	if err := q.ensureLogin(ctx); err != nil {
		return "", err
	}
	cat := req.Category
	if cat == "" {
		cat = q.category
	}
	// createCategory: 409/Conflict means it already exists.
	form := url.Values{"category": {cat}, "savePath": {req.SavePath}}
	encoded := form.Encode()
	resp, err := q.do(ctx, "POST", "/api/v2/torrents/createCategory", func() (*http.Request, error) {
		r, err := http.NewRequestWithContext(ctx, "POST", q.base+"/api/v2/torrents/createCategory", strings.NewReader(encoded))
		if err != nil {
			return nil, err
		}
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r, nil
	})
	if err != nil {
		return "", err
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode == http.StatusConflict {
		// already exists
	} else if resp.StatusCode >= 400 {
		err := fmt.Errorf("qbittorrent createCategory HTTP %d", resp.StatusCode)
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return "", Permanent(err)
		}
		return "", err
	}

	hash := strings.ToLower(strings.TrimSpace(req.InfoHash))
	if hash == "" {
		hash = parseMagnetHash(req.URL)
	}
	var before map[string]bool
	if hash == "" {
		before, _ = q.listCategoryHashes(ctx, cat)
	}

	// torrents/add is multipart/form-data.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("urls", req.URL)
	_ = mw.WriteField("category", cat)
	_ = mw.WriteField("paused", "false")
	if req.SavePath != "" {
		_ = mw.WriteField("savepath", req.SavePath)
		_ = mw.WriteField("autoTMM", "false")
	}
	if err := mw.Close(); err != nil {
		return "", err
	}
	payload := buf.Bytes()
	contentType := mw.FormDataContentType()
	addResp, err := q.do(ctx, "POST", "/api/v2/torrents/add", func() (*http.Request, error) {
		r, err := http.NewRequestWithContext(ctx, "POST", q.base+"/api/v2/torrents/add", bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		r.Header.Set("Content-Type", contentType)
		return r, nil
	})
	if err != nil {
		return "", err
	}
	respBody, _ := io.ReadAll(io.LimitReader(addResp.Body, 4<<10))
	addResp.Body.Close()
	text := strings.TrimSpace(string(respBody))
	if strings.Contains(text, "Fails.") {
		return "", Permanent(errors.New("qbittorrent rejected the torrent add (Fails.)"))
	}
	if addResp.StatusCode >= 400 {
		err := fmt.Errorf("qbittorrent add HTTP %d", addResp.StatusCode)
		if addResp.StatusCode < 500 {
			return "", Permanent(err)
		}
		return "", err
	}
	if hash != "" {
		return hash, nil
	}
	after, err := q.listCategoryHashes(ctx, cat)
	if err != nil {
		return "", err
	}
	newHashes := []string{}
	for h := range after {
		if !before[h] {
			newHashes = append(newHashes, h)
		}
	}
	if len(newHashes) == 1 {
		return newHashes[0], nil
	}
	return "", Permanent(errors.New("could not resolve qbittorrent hash after add"))
}

func mapQBState(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "downloading", "stalleddl", "forceddl", "metadl", "queueddl", "checkingdl",
		"allocating", "checkingresumedata":
		return "downloading"
	case "uploading", "stalledup", "forcedup", "queuedup", "pausedup", "stoppedup", "completed":
		return "completed"
	case "pauseddl", "stoppeddl":
		return "paused"
	case "error", "missingfiles":
		return "failed"
	}
	return "unknown"
}

func (q *qbClient) Status(ctx context.Context, ids []string) (map[string]Status, error) {
	out := map[string]Status{}
	for _, id := range ids {
		out[strings.ToLower(id)] = Status{ID: id, State: "unknown"}
	}
	path := "/api/v2/torrents/info"
	if len(ids) > 0 {
		path += "?hashes=" + url.QueryEscape(strings.ToLower(strings.Join(ids, "|")))
	} else if q.category != "" {
		path += "?category=" + url.QueryEscape(q.category)
	}
	var list []map[string]any
	if _, err := q.getJSON(ctx, path, &list); err != nil {
		return nil, err
	}
	for _, t := range list {
		hash := strings.ToLower(strVal(t["hash"]))
		if hash == "" {
			continue
		}
		if len(ids) > 0 && !containsStrFold(ids, hash) {
			continue
		}
		savePath := strVal(t["content_path"])
		if savePath == "" {
			savePath = strVal(t["save_path"])
		}
		out[hash] = Status{
			ID:            hash,
			State:         mapQBState(strVal(t["state"])),
			Name:          strVal(t["name"]),
			SavePath:      savePath,
			Category:      strVal(t["category"]),
			Progress:      numVal(t["progress"]) * 100,
			SizeBytes:     numVal(t["size"]),
			SizeLeftBytes: numVal(t["amount_left"]),
		}
	}
	return out, nil
}

func containsStrFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

func (q *qbClient) Remove(ctx context.Context, id string, deleteFiles bool) error {
	form := url.Values{
		"hashes":      {id},
		"deleteFiles": {fmt.Sprintf("%v", deleteFiles)},
	}
	encoded := form.Encode()
	resp, err := q.do(ctx, "POST", "/api/v2/torrents/delete", func() (*http.Request, error) {
		r, err := http.NewRequestWithContext(ctx, "POST", q.base+"/api/v2/torrents/delete", strings.NewReader(encoded))
		if err != nil {
			return nil, err
		}
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r, nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("qbittorrent delete HTTP %d", resp.StatusCode)
	}
	return nil
}
