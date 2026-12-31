package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/store"
)

func (s *Server) decryptSecret(blob []byte) string {
	if len(blob) == 0 || s.Box == nil {
		return ""
	}
	plain, err := s.Box.Decrypt(blob)
	if err != nil {
		return ""
	}
	var str string
	if json.Unmarshal(plain, &str) == nil {
		return str
	}
	return string(plain)
}

func (s *Server) encryptSecret(v string) []byte {
	if v == "" || s.Box == nil {
		return nil
	}
	raw, _ := json.Marshal(v)
	blob, err := s.Box.Encrypt(raw)
	if err != nil {
		return nil
	}
	return blob
}

func (s *Server) dcJSON(c *store.DownloadClient) map[string]any {
	pw := ""
	if len(c.PasswordEnc) > 0 {
		pw = "••••"
	}
	ak := ""
	if len(c.APIKeyEnc) > 0 {
		ak = "••••"
	}
	return map[string]any{
		"id":                c.ID,
		"name":              c.Name,
		"kind":              c.Kind,
		"protocol":          c.Protocol,
		"host":              c.Host,
		"port":              c.Port,
		"use_ssl":           c.UseSSL,
		"url_base":          c.URLBase,
		"username":          c.Username,
		"password":          pw,
		"api_key":           ak,
		"category":          c.Category,
		"priority":          c.Priority,
		"enabled":           c.Enabled,
		"extra":             jsonValueOr(c.Extra, "{}"),
		"last_test_at":      c.LastTestAt,
		"last_test_ok":      c.LastTestOK,
		"last_test_message": c.LastTestMessage,
	}
}

func validDCKind(k string) bool {
	return k == "builtin" || k == "sabnzbd" || k == "qbittorrent"
}

type dcBody struct {
	Name     *string        `json:"name"`
	Kind     *string        `json:"kind"`
	Protocol *string        `json:"protocol"`
	Host     *string        `json:"host"`
	Port     *int64         `json:"port"`
	UseSSL   *bool          `json:"use_ssl"`
	URLBase  *string        `json:"url_base"`
	Username *string        `json:"username"`
	Password *string        `json:"password"`
	APIKey   *string        `json:"api_key"`
	Category *string        `json:"category"`
	Priority *int           `json:"priority"`
	Enabled  *bool          `json:"enabled"`
	Extra    map[string]any `json:"extra"`
}

func (s *Server) applyDCBody(b *dcBody, c *store.DownloadClient, isCreate bool) {
	if b.Name != nil {
		c.Name = strings.TrimSpace(*b.Name)
	}
	if b.Kind != nil {
		c.Kind = *b.Kind
	}
	if b.Protocol != nil {
		c.Protocol = *b.Protocol
	}
	if b.Host != nil {
		c.Host = *b.Host
	}
	if b.Port != nil {
		c.Port = b.Port
	}
	if b.UseSSL != nil {
		c.UseSSL = *b.UseSSL
	}
	if b.URLBase != nil {
		c.URLBase = *b.URLBase
	}
	if b.Username != nil {
		c.Username = *b.Username
	}
	if b.Password != nil && *b.Password != "" && !strings.HasPrefix(*b.Password, "••••") {
		c.PasswordEnc = s.encryptSecret(*b.Password)
	}
	if b.APIKey != nil && *b.APIKey != "" && !strings.HasPrefix(*b.APIKey, "••••") {
		c.APIKeyEnc = s.encryptSecret(*b.APIKey)
	}
	if b.Category != nil {
		c.Category = *b.Category
	}
	if b.Priority != nil {
		c.Priority = *b.Priority
	}
	if b.Enabled != nil {
		c.Enabled = *b.Enabled
	}
	if b.Extra != nil {
		raw, _ := json.Marshal(b.Extra)
		c.Extra = string(raw)
	}
	if isCreate {
		if c.Protocol == "" {
			c.Protocol = "http"
		}
		if c.Category == "" {
			c.Category = "books"
		}
		if c.Extra == "" {
			c.Extra = "{}"
		}
	}
}

func (s *Server) handleListDCl(w http.ResponseWriter, r *http.Request) {
	items, err := s.DB.ListDownloadClients(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		out = append(out, s.dcJSON(&items[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handleGetDC(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid download client id", nil)
		return
	}
	c, err := s.DB.GetDownloadClient(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "download client not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.dcJSON(c))
}

func (s *Server) handleCreateDC(w http.ResponseWriter, r *http.Request) {
	var body dcBody
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	if body.Name == nil || strings.TrimSpace(*body.Name) == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "name is required", map[string]any{"field": "name"})
		return
	}
	if body.Kind == nil || !validDCKind(*body.Kind) {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "unknown kind", map[string]any{"field": "kind"})
		return
	}
	c := &store.DownloadClient{Name: strings.TrimSpace(*body.Name), Kind: *body.Kind, Priority: 1, Enabled: true}
	s.applyDCBody(&body, c, true)
	if existing, err := s.DB.ListDownloadClients(r.Context()); err == nil {
		for _, x := range existing {
			if strings.EqualFold(x.Name, c.Name) {
				writeError(w, r, http.StatusConflict, "conflict", "download client name already exists", map[string]any{"code": "downloadclient_exists"})
				return
			}
		}
	}
	if err := s.DB.CreateDownloadClient(r.Context(), c); err != nil {
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/downloadclient/"+itoa(c.ID))
	writeJSON(w, http.StatusCreated, s.dcJSON(c))
}

func (s *Server) updateDC(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid download client id", nil)
		return
	}
	c, err := s.DB.GetDownloadClient(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "download client not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	var body dcBody
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	if body.Kind != nil && !validDCKind(*body.Kind) {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "unknown kind", map[string]any{"field": "kind"})
		return
	}
	newName := c.Name
	if body.Name != nil {
		newName = strings.TrimSpace(*body.Name)
		if newName == "" {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "name cannot be empty", map[string]any{"field": "name"})
			return
		}
	}
	if newName != c.Name {
		if list, err := s.DB.ListDownloadClients(r.Context()); err == nil {
			for _, x := range list {
				if strings.EqualFold(x.Name, newName) && x.ID != c.ID {
					writeError(w, r, http.StatusConflict, "conflict", "download client name already exists", map[string]any{"code": "downloadclient_exists"})
					return
				}
			}
		}
	}
	s.applyDCBody(&body, c, false)
	if err := s.DB.UpdateDownloadClient(r.Context(), c); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.dcJSON(c))
}

func (s *Server) handlePutDC(w http.ResponseWriter, r *http.Request)   { s.updateDC(w, r) }
func (s *Server) handlePatchDC(w http.ResponseWriter, r *http.Request) { s.updateDC(w, r) }

func (s *Server) handleDeleteDC(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid download client id", nil)
		return
	}
	if err := s.DB.DeleteDownloadClient(r.Context(), id); err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "download client not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeNoContent(w)
}

func (s *Server) handleTestDCUnsaved(w http.ResponseWriter, r *http.Request) {
	var body dcBody
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	if body.Kind == nil || !validDCKind(*body.Kind) {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "unknown kind", map[string]any{"field": "kind"})
		return
	}
	c := &store.DownloadClient{Kind: *body.Kind, Extra: "{}", Protocol: "http"}
	s.applyDCBody(&body, c, true)
	writeJSON(w, http.StatusOK, s.testDC(r.Context(), c))
}

func (s *Server) handleTestDCSaved(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid download client id", nil)
		return
	}
	c, err := s.DB.GetDownloadClient(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "download client not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	res := s.testDC(r.Context(), c)
	_ = s.DB.SetDownloadClientTest(r.Context(), c.ID, res["ok"].(bool), res["message"].(string))
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) testDC(ctx context.Context, c *store.DownloadClient) map[string]any {
	start := time.Now()
	ok := false
	message := ""
	details := map[string]any{}
	scheme := "http"
	if c.UseSSL {
		scheme = "https"
	}
	client := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}
	switch c.Kind {
	case "builtin":
		dir := ""
		if s.Cfg != nil {
			dir = s.Cfg.LibraryDir
		}
		if dir == "" {
			message = "library_dir not configured"
			break
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			message = err.Error()
			break
		}
		probe := filepath.Join(dir, ".dc-test")
		if err := os.WriteFile(probe, []byte("ok"), 0o644); err != nil {
			message = err.Error()
			break
		}
		_ = os.Remove(probe)
		ok = true
		message = dir + " writable"
	case "sabnzbd":
		port := int64(8080)
		if c.Port != nil {
			port = *c.Port
		}
		key := s.decryptSecret(c.APIKeyEnc)
		u := fmt.Sprintf("%s://%s:%d/api?mode=version&output=json&apikey=%s", scheme, c.Host, port, url.QueryEscape(key))
		req, _ := http.NewRequestWithContext(ctx, "GET", u, nil)
		resp, err := client.Do(req)
		if err != nil {
			message = err.Error()
			break
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
		resp.Body.Close()
		details["status"] = resp.StatusCode
		if resp.StatusCode == 200 {
			var m map[string]any
			if json.Unmarshal(body, &m) == nil {
				if v, exists := m["version"]; exists {
					ok = true
					message = fmt.Sprintf("sabnzbd %v", v)
					details["version"] = v
					break
				}
			}
			message = "unexpected response"
		} else {
			message = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
	case "qbittorrent":
		port := int64(8080)
		if c.Port != nil {
			port = *c.Port
		}
		base := fmt.Sprintf("%s://%s:%d", scheme, c.Host, port) + strings.TrimRight(c.URLBase, "/")
		form := url.Values{}
		form.Set("username", c.Username)
		form.Set("password", s.decryptSecret(c.PasswordEnc))
		req, _ := http.NewRequestWithContext(ctx, "POST", base+"/api/v2/auth/login", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := client.Do(req)
		if err != nil {
			message = err.Error()
			break
		}
		cookies := resp.Cookies()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		resp.Body.Close()
		details["login_status"] = resp.StatusCode
		if resp.StatusCode != 200 || !strings.Contains(strings.ToLower(string(body)), "ok") {
			message = "login failed"
			break
		}
		req2, _ := http.NewRequestWithContext(ctx, "GET", base+"/api/v2/app/version", nil)
		for _, ck := range cookies {
			req2.AddCookie(ck)
		}
		resp2, err := client.Do(req2)
		if err != nil {
			message = err.Error()
			break
		}
		vbody, _ := io.ReadAll(io.LimitReader(resp2.Body, 1024))
		resp2.Body.Close()
		details["status"] = resp2.StatusCode
		if resp2.StatusCode == 200 {
			ok = true
			message = "qbittorrent " + strings.TrimSpace(string(vbody))
		} else {
			message = fmt.Sprintf("HTTP %d", resp2.StatusCode)
		}
	default:
		message = "unknown kind"
	}
	return map[string]any{
		"ok":         ok,
		"message":    message,
		"elapsed_ms": time.Since(start).Milliseconds(),
		"details":    details,
	}
}

// ---- credentials ----

var credentialKinds = []string{
	"libby_card", "hoopla_card", "ia_account", "zlib_account", "zlib_phone",
	"libgen", "hardcover_token", "kavita_api", "owned",
}

func validCredentialKind(k string) bool {
	for _, x := range credentialKinds {
		if x == k {
			return true
		}
	}
	return false
}

func (s *Server) credentialJSON(c *store.Credential) map[string]any {
	fields := decodeStringList(c.SecretFields)
	return map[string]any{
		"id":             c.ID,
		"kind":           c.Kind,
		"label":          c.Label,
		"settings":       jsonValueOr(c.Settings, "{}"),
		"secret_fields":  fields,
		"secret_mask":    c.SecretMask,
		"secret_set":     len(c.SecretEnc) > 0,
		"status":         c.Status,
		"status_message": c.StatusMessage,
		"quota":          s.DB.QuotaForCredential(context.Background(), c.ID),
		"priority":       c.Priority,
		"enabled":        c.Enabled,
		"last_test_at":   c.LastTestAt,
		"last_test_ok":   c.LastTestOK,
	}
}

func decodeStringList(raw string) []string {
	out := []string{}
	if raw == "" {
		return out
	}
	if json.Unmarshal([]byte(raw), &out) != nil {
		return []string{}
	}
	if out == nil {
		out = []string{}
	}
	return out
}

type credentialBody struct {
	Kind     *string         `json:"kind"`
	Label    *string         `json:"label"`
	Settings map[string]any  `json:"settings"`
	Secret   json.RawMessage `json:"secret"`
	Priority *int            `json:"priority"`
	Enabled  *bool           `json:"enabled"`
}

func (s *Server) applyCredentialSecret(c *store.Credential, raw json.RawMessage) error {
	if raw == nil {
		return nil // omitted: keep stored secret
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "null" {
		c.SecretEnc = nil
		c.SecretFields = "[]"
		c.SecretMask = ""
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("secret must be an object or null")
	}
	if len(m) == 0 {
		return nil // empty object keeps stored secret
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	// stable order
	for i := 0; i < len(keys); i++ {
		for j := i + 1; j < len(keys); j++ {
			if keys[j] < keys[i] {
				keys[i], keys[j] = keys[j], keys[i]
			}
		}
	}
	if s.Box == nil {
		return fmt.Errorf("secret key unavailable")
	}
	blob, err := s.Box.EncryptJSON(m)
	if err != nil {
		return err
	}
	c.SecretEnc = blob
	fieldsJSON, _ := json.Marshal(keys)
	c.SecretFields = string(fieldsJSON)
	first := fmt.Sprintf("%v", m[keys[0]])
	c.SecretMask = maskSecret(first)
	return nil
}

func (s *Server) handleListCredentials(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	items, err := s.DB.ListCredentials(r.Context(), kind)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]map[string]any, 0, len(items))
	for i := range items {
		out = append(out, s.credentialJSON(&items[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handleGetCredential(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid credential id", nil)
		return
	}
	c, err := s.DB.GetCredential(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "credential not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.credentialJSON(c))
}

func (s *Server) handleCreateCredential(w http.ResponseWriter, r *http.Request) {
	var body credentialBody
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	if body.Kind == nil || !validCredentialKind(*body.Kind) {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "unknown kind", map[string]any{"field": "kind"})
		return
	}
	if body.Label == nil || strings.TrimSpace(*body.Label) == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "label is required", map[string]any{"field": "label"})
		return
	}
	c := &store.Credential{Kind: *body.Kind, Label: strings.TrimSpace(*body.Label), Priority: 100, Enabled: true}
	if body.Settings != nil {
		raw, _ := json.Marshal(body.Settings)
		c.Settings = string(raw)
	} else {
		c.Settings = "{}"
	}
	if body.Priority != nil {
		c.Priority = *body.Priority
	}
	if body.Enabled != nil {
		c.Enabled = *body.Enabled
	}
	if err := s.applyCredentialSecret(c, body.Secret); err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", err.Error(), map[string]any{"field": "secret"})
		return
	}
	// (kind,label) clash check.
	if list, err := s.DB.ListCredentials(r.Context(), c.Kind); err == nil {
		for _, x := range list {
			if x.Label == c.Label {
				writeError(w, r, http.StatusConflict, "conflict", "credential already exists",
					map[string]any{"code": "credential_exists", "existing_id": x.ID})
				return
			}
		}
	}
	if err := s.DB.CreateCredential(r.Context(), c); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeError(w, r, http.StatusConflict, "conflict", "credential already exists", map[string]any{"code": "credential_exists"})
			return
		}
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/credential/"+itoa(c.ID))
	writeJSON(w, http.StatusCreated, s.credentialJSON(c))
}

func (s *Server) updateCredential(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid credential id", nil)
		return
	}
	c, err := s.DB.GetCredential(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "credential not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	var body credentialBody
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	if body.Kind != nil && *body.Kind != c.Kind {
		if !validCredentialKind(*body.Kind) {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "unknown kind", map[string]any{"field": "kind"})
			return
		}
		c.Kind = *body.Kind
	}
	if body.Label != nil {
		if strings.TrimSpace(*body.Label) == "" {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "label cannot be empty", map[string]any{"field": "label"})
			return
		}
		c.Label = strings.TrimSpace(*body.Label)
	}
	if body.Settings != nil {
		raw, _ := json.Marshal(body.Settings)
		c.Settings = string(raw)
	}
	if body.Priority != nil {
		c.Priority = *body.Priority
	}
	if body.Enabled != nil {
		c.Enabled = *body.Enabled
	}
	if err := s.applyCredentialSecret(c, body.Secret); err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", err.Error(), map[string]any{"field": "secret"})
		return
	}
	if err := s.DB.UpdateCredential(r.Context(), c); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeError(w, r, http.StatusConflict, "conflict", "credential already exists", map[string]any{"code": "credential_exists"})
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, s.credentialJSON(c))
}

func (s *Server) handlePutCredential(w http.ResponseWriter, r *http.Request) {
	s.updateCredential(w, r)
}
func (s *Server) handlePatchCredential(w http.ResponseWriter, r *http.Request) {
	s.updateCredential(w, r)
}

func (s *Server) handleDeleteCredential(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid credential id", nil)
		return
	}
	if err := s.DB.DeleteCredential(r.Context(), id); err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "credential not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeNoContent(w)
}

func (s *Server) decryptSecretMap(c *store.Credential) map[string]any {
	out := map[string]any{}
	if len(c.SecretEnc) == 0 || s.Box == nil {
		return out
	}
	if err := s.Box.DecryptJSON(c.SecretEnc, &out); err != nil {
		return map[string]any{}
	}
	return out
}

func (s *Server) handleTestCredential(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid credential id", nil)
		return
	}
	c, err := s.DB.GetCredential(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "credential not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	start := time.Now()
	res := s.testCredential(r.Context(), c)
	status := "ok"
	if !res["ok"].(bool) {
		status = res["status"].(string)
	}
	msg := res["message"].(string)
	_ = s.DB.SetCredentialTest(r.Context(), c.ID, status, msg, res["ok"].(bool))
	res["elapsed_ms"] = time.Since(start).Milliseconds()
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) testCredential(ctx context.Context, c *store.Credential) map[string]any {
	client := &http.Client{Timeout: 8 * time.Second}
	secrets := s.decryptSecretMap(c)
	settings := map[string]any{}
	_ = json.Unmarshal([]byte(c.Settings), &settings)
	result := func(ok bool, status, msg string) map[string]any {
		return map[string]any{"ok": ok, "status": status, "message": msg,
			"quota": s.DB.QuotaForCredential(ctx, c.ID), "elapsed_ms": int64(0)}
	}
	switch c.Kind {
	case "owned":
		return result(true, "ok", "owned source is always available")
	case "libgen":
		base := ""
		if v, ok := settings["base_url"].(string); ok {
			base = v
		}
		if base == "" && s.Cfg != nil {
			base = s.Cfg.LibgenBase
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", base, nil)
		req.Header.Set("User-Agent", "book-acquire-credential-test")
		resp, err := client.Do(req)
		if err != nil {
			return result(false, "error", err.Error())
		}
		resp.Body.Close()
		if resp.StatusCode < 400 {
			return result(true, "ok", fmt.Sprintf("HTTP %d", resp.StatusCode))
		}
		return result(false, "error", fmt.Sprintf("HTTP %d", resp.StatusCode))
	case "hardcover_token":
		token, _ := secrets["token"].(string)
		if token == "" {
			return result(false, "login_failed", "hardcover token is empty")
		}
		body := strings.NewReader(`{"query":"{ me { id username } }"}`)
		req, _ := http.NewRequestWithContext(ctx, "POST", "https://api.hardcover.app/v1/graphql", body)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := client.Do(req)
		if err != nil {
			return result(false, "error", err.Error())
		}
		defer resp.Body.Close()
		if resp.StatusCode == 200 {
			return result(true, "ok", "hardcover token accepted")
		}
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return result(false, "login_failed", "hardcover rejected the token")
		}
		return result(false, "error", fmt.Sprintf("hardcover HTTP %d", resp.StatusCode))
	case "kavita_api":
		base := s.Cfg.KavitaURL
		key := s.Cfg.KavitaAPIKey
		if v, ok := settings["url"].(string); ok && v != "" {
			base = v
		}
		if v, ok := secrets["api_key"].(string); ok && v != "" {
			key = v
		}
		if base == "" {
			return result(false, "error", "kavita url not configured")
		}
		req, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(base, "/")+"/api/System/Info", nil)
		if key != "" {
			req.Header.Set("x-api-key", key)
		}
		resp, err := client.Do(req)
		if err != nil {
			return result(false, "error", err.Error())
		}
		resp.Body.Close()
		if resp.StatusCode == 200 {
			return result(true, "ok", "kavita api reachable")
		}
		if resp.StatusCode == 401 || resp.StatusCode == 403 {
			return result(false, "login_failed", fmt.Sprintf("kavita HTTP %d", resp.StatusCode))
		}
		return result(false, "error", fmt.Sprintf("kavita HTTP %d", resp.StatusCode))
	default:
		return result(false, "unsupported", "adapter available from phase 3b")
	}
}

// ---- sources registry ----

func (s *Server) handleSources(w http.ResponseWriter, r *http.Request) {
	creds, _ := s.DB.ListCredentials(r.Context(), "")
	firstEnabled := func(kind string) *int64 {
		for i := range creds {
			if creds[i].Kind == kind && creds[i].Enabled {
				id := creds[i].ID
				return &id
			}
		}
		return nil
	}
	implemented := map[string]bool{"libgen": true, "hardcover_token": true, "kavita_api": true, "owned": true}
	reasonFor := func(kind string) string {
		if implemented[kind] {
			return ""
		}
		return "adapter available from phase 3b"
	}
	usable := func(kind string) bool {
		if !implemented[kind] {
			return false
		}
		if kind == "libgen" || kind == "owned" {
			return true
		}
		return firstEnabled(kind) != nil
	}
	credID := func(kind string) any {
		if kind == "libgen" || kind == "owned" {
			return nil
		}
		if id := firstEnabled(kind); id != nil {
			return *id
		}
		return nil
	}
	items := []map[string]any{
		{
			"kind": "libby_card", "label": "Libby / OverDrive library card", "description": "Read public-library ebooks",
			"fields": []map[string]any{
				{"name": "library_key", "type": "text", "required": true, "secret": false, "help": "e.g. dod"},
				{"name": "username", "type": "text", "required": true, "secret": false},
				{"name": "pin", "type": "password", "required": true, "secret": true},
			},
			"capabilities": []string{"search", "borrow", "download"},
		},
		{
			"kind": "hoopla_card", "label": "Hoopla library card", "description": "Borrow Hoopla ebooks",
			"fields": []map[string]any{
				{"name": "library_key", "type": "text", "required": true, "secret": false},
				{"name": "username", "type": "text", "required": true, "secret": false},
				{"name": "password", "type": "password", "required": true, "secret": true},
			},
			"capabilities": []string{"search", "borrow", "download"},
		},
		{
			"kind": "ia_account", "label": "Internet Archive account", "description": "Borrow from archive.org",
			"fields": []map[string]any{
				{"name": "username", "type": "text", "required": true, "secret": false},
				{"name": "password", "type": "password", "required": true, "secret": true},
			},
			"capabilities": []string{"search", "borrow", "download"},
		},
		{
			"kind": "zlib_account", "label": "Z-Library account", "description": "Z-Library downloads",
			"fields": []map[string]any{
				{"name": "email", "type": "text", "required": true, "secret": false},
				{"name": "password", "type": "password", "required": true, "secret": true},
			},
			"capabilities": []string{"search", "download"},
		},
		{
			"kind": "zlib_phone", "label": "Z-Library via Android phone", "description": "Phone-driven Z-Library downloads",
			"fields": []map[string]any{
				{"name": "serial", "type": "text", "required": false, "secret": false},
			},
			"capabilities": []string{"search", "download"},
		},
		{
			"kind": "libgen", "label": "Libgen", "description": "Built-in Library Genesis source",
			"fields": []map[string]any{
				{"name": "base_url", "type": "text", "required": false, "secret": false},
			},
			"capabilities": []string{"search", "download"},
		},
		{
			"kind": "hardcover_token", "label": "Hardcover API token", "description": "Metadata enrichment via Hardcover",
			"fields": []map[string]any{
				{"name": "token", "type": "password", "required": true, "secret": true},
			},
			"capabilities": []string{"metadata"},
		},
		{
			"kind": "kavita_api", "label": "Kavita API key", "description": "Kavita library integration",
			"fields": []map[string]any{
				{"name": "url", "type": "text", "required": false, "secret": false},
				{"name": "api_key", "type": "password", "required": true, "secret": true},
			},
			"capabilities": []string{"verify"},
		},
		{
			"kind": "owned", "label": "Owned / manual", "description": "Files you already own",
			"fields":       []map[string]any{},
			"capabilities": []string{"import"},
		},
	}
	for _, it := range items {
		kind := it["kind"].(string)
		it["implemented"] = implemented[kind]
		it["usable"] = usable(kind)
		it["credential_id"] = credID(kind)
		it["reason"] = reasonFor(kind)
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

var _ = crypto.NewBox
var _ = store.ErrNotExist
