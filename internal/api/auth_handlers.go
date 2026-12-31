package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/auth"
	"github.com/Cameron356/librarry/internal/store"
)

func userJSON(u *store.User) map[string]any {
	return map[string]any{
		"id":            u.ID,
		"username":      u.Username,
		"email":         u.Email,
		"role":          u.Role,
		"auth_source":   u.AuthSource,
		"disabled":      u.Disabled,
		"last_login_at": u.LastLoginAt,
		"created_at":    u.CreatedAt,
	}
}

func authUserJSON(u *store.User) map[string]any {
	return map[string]any{
		"id":          u.ID,
		"username":    u.Username,
		"email":       u.Email,
		"role":        u.Role,
		"auth_source": u.AuthSource,
	}
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	username := strings.TrimSpace(body.Username)
	if username == "" || body.Password == "" {
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "invalid username or password", nil)
		return
	}
	userKey := "user:" + store.NormName(username)
	ipKey := "ip:" + auth.ClientIP(r)
	for _, k := range []string{userKey, ipKey} {
		if ok, retry := s.Limiter.Allow(k); !ok {
			w.Header().Set("Retry-After", auth.RetryAfterHeader(retry))
			writeError(w, r, http.StatusTooManyRequests, "rate_limited",
				"too many login attempts; try again later", map[string]any{"retry_after": retry})
			return
		}
	}
	now := s.now().UTC()
	nowStr := now.Format(store.TimeFormat)
	fail := func(u *store.User) {
		s.Limiter.Record(userKey)
		s.Limiter.Record(ipKey)
		if u != nil {
			u.FailedLogins++
			if u.FailedLogins >= 10 {
				until := now.Add(15 * time.Minute).Format(store.TimeFormat)
				u.LockedUntil = &until
			}
			_ = s.DB.UpdateUser(r.Context(), u)
		}
	}
	u, err := s.DB.GetUserByName(r.Context(), username)
	if err != nil {
		fail(nil)
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "invalid username or password", nil)
		return
	}
	if u.LockedUntil != nil && *u.LockedUntil > nowStr {
		t, perr := time.Parse(store.TimeFormat, *u.LockedUntil)
		retry := int(time.Until(t).Seconds())
		if perr != nil || retry < 1 {
			retry = 60
		}
		w.Header().Set("Retry-After", auth.RetryAfterHeader(retry))
		writeError(w, r, http.StatusTooManyRequests, "rate_limited", "account temporarily locked", map[string]any{"retry_after": retry})
		return
	}
	if u.Disabled || u.AuthSource != "local" || u.PasswordHash == "" {
		fail(nil)
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "invalid username or password", nil)
		return
	}
	ok, verr := auth.VerifyPassword(u.PasswordHash, body.Password)
	if verr != nil || !ok {
		fail(u)
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "invalid username or password", nil)
		return
	}
	// Success: reset counters and limiter.
	u.FailedLogins = 0
	u.LockedUntil = nil
	u.LastLoginAt = &nowStr
	if err := s.DB.UpdateUser(r.Context(), u); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.Limiter.Reset(userKey)
	s.Limiter.Reset(ipKey)

	token, hash, sid, err := auth.NewSessionToken()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	ttl := s.Auth.SessionTTL()
	sess := &store.Session{
		ID: sid, UserID: u.ID, TokenHash: hash,
		UserAgent: r.UserAgent(), IP: auth.ClientIP(r),
		ExpiresAt: now.Add(ttl).Format(store.TimeFormat),
	}
	if err := s.DB.CreateSession(r.Context(), sess); err != nil {
		s.internalError(w, r, err)
		return
	}
	_ = s.DB.RevokeOldestSessions(r.Context(), u.ID, 10)
	http.SetCookie(w, &http.Cookie{
		Name:     s.Auth.CookieName(),
		Value:    token,
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Auth.CookieSecure(),
		MaxAge:   int(ttl.Seconds()),
	})
	writeJSON(w, http.StatusOK, map[string]any{"user": authUserJSON(u)})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if id != nil && id.Kind == "session" && id.SessionID != "" {
		_ = s.DB.RevokeSession(r.Context(), id.SessionID)
	}
	http.SetCookie(w, &http.Cookie{
		Name:     s.Auth.CookieName(),
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   s.Auth.CookieSecure(),
		MaxAge:   -1,
	})
	writeNoContent(w)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if id == nil {
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required", nil)
		return
	}
	var user map[string]any
	if id.Kind == "session" {
		if u, err := s.DB.GetUser(r.Context(), id.UserID); err == nil {
			user = authUserJSON(u)
		}
	}
	if user == nil {
		user = map[string]any{
			"id":          id.UserID,
			"username":    id.Username,
			"email":       id.Email,
			"role":        id.Role,
			"auth_source": firstNonEmpty(id.AuthSource, "apikey"),
		}
	}
	oidc := map[string]any{"enabled": false, "issuer_url": ""}
	if s.Cfg != nil {
		oidc = map[string]any{"enabled": s.Cfg.Auth.OIDC.Enabled, "issuer_url": s.Cfg.Auth.OIDC.IssuerURL}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"auth_kind": id.Kind,
		"user":      user,
		"oidc":      oidc,
	})
}

func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) {
	id := auth.FromContext(r.Context())
	if id == nil {
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required", nil)
		return
	}
	if id.Kind != "session" {
		writeError(w, r, http.StatusForbidden, "forbidden", "password change requires a session login", nil)
		return
	}
	var body struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	u, err := s.DB.GetUser(r.Context(), id.UserID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	ok, verr := auth.VerifyPassword(u.PasswordHash, body.Current)
	if verr != nil || !ok {
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "current password is incorrect", nil)
		return
	}
	if err := auth.CheckPasswordPolicy(body.New); err != nil {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", err.Error(), map[string]any{"field": "new"})
		return
	}
	hash, err := auth.HashPassword(body.New)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	u.PasswordHash = hash
	if err := s.DB.UpdateUser(r.Context(), u); err != nil {
		s.internalError(w, r, err)
		return
	}
	_ = s.DB.RevokeOtherSessions(r.Context(), u.ID, id.SessionID)
	writeJSON(w, http.StatusOK, map[string]any{"updated": true})
}

func (s *Server) handleOIDCStub(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, http.StatusNotImplemented, "unsupported", "oidc is not configured",
		map[string]any{"code": "oidc_not_configured"})
}

// ---- users ----

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.DB.ListUsers(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	items := make([]map[string]any, 0, len(users))
	for i := range users {
		items = append(items, userJSON(&users[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Email    string `json:"email"`
		Role     string `json:"role"`
		Disabled bool   `json:"disabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	name := strings.TrimSpace(body.Username)
	if name == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "username is required", map[string]any{"field": "username"})
		return
	}
	role := body.Role
	if role == "" {
		role = "user"
	}
	if role != "admin" && role != "user" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "role must be admin or user", map[string]any{"field": "role"})
		return
	}
	hash := ""
	if body.Password != "" {
		if err := auth.CheckPasswordPolicy(body.Password); err != nil {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", err.Error(), map[string]any{"field": "password"})
			return
		}
		h, err := auth.HashPassword(body.Password)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		hash = h
	}
	u := &store.User{Username: name, Email: strings.TrimSpace(body.Email), Role: role,
		PasswordHash: hash, AuthSource: "local", Disabled: body.Disabled}
	if err := s.DB.CreateUser(r.Context(), u); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeError(w, r, http.StatusConflict, "conflict", "username already exists", map[string]any{"code": "user_exists"})
			return
		}
		s.internalError(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/user/"+itoa(u.ID))
	writeJSON(w, http.StatusCreated, userJSON(u))
}

func (s *Server) handlePatchUser(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid user id", nil)
		return
	}
	u, err := s.DB.GetUser(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "user not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	var body struct {
		Password *string `json:"password"`
		Email    *string `json:"email"`
		Role     *string `json:"role"`
		Disabled *bool   `json:"disabled"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	newRole := u.Role
	if body.Role != nil {
		if *body.Role != "admin" && *body.Role != "user" {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "role must be admin or user", map[string]any{"field": "role"})
			return
		}
		newRole = *body.Role
	}
	newDisabled := u.Disabled
	if body.Disabled != nil {
		newDisabled = *body.Disabled
	}
	// Last enabled admin guard.
	if u.Role == "admin" && !u.Disabled && (newRole != "admin" || newDisabled) {
		n, cerr := s.DB.CountEnabledAdmins(r.Context())
		if cerr == nil && n <= 1 {
			writeError(w, r, http.StatusConflict, "conflict", "cannot demote or disable the last enabled admin", map[string]any{"code": "last_admin"})
			return
		}
	}
	if body.Password != nil && *body.Password != "" {
		if err := auth.CheckPasswordPolicy(*body.Password); err != nil {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", err.Error(), map[string]any{"field": "password"})
			return
		}
		h, herr := auth.HashPassword(*body.Password)
		if herr != nil {
			s.internalError(w, r, herr)
			return
		}
		u.PasswordHash = h
	}
	if body.Email != nil {
		u.Email = strings.TrimSpace(*body.Email)
	}
	u.Role = newRole
	u.Disabled = newDisabled
	if err := s.DB.UpdateUser(r.Context(), u); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, userJSON(u))
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid user id", nil)
		return
	}
	u, err := s.DB.GetUser(r.Context(), id)
	if err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "user not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	if u.Role == "admin" && !u.Disabled {
		n, cerr := s.DB.CountEnabledAdmins(r.Context())
		if cerr == nil && n <= 1 {
			writeError(w, r, http.StatusConflict, "conflict", "cannot delete the last enabled admin", map[string]any{"code": "last_admin"})
			return
		}
	}
	if err := s.DB.DeleteUser(r.Context(), id); err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "user not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeNoContent(w)
}

// ---- API keys ----

func apiKeyJSON(k *store.APIKey) map[string]any {
	return map[string]any{
		"id":           k.ID,
		"name":         k.Name,
		"prefix":       k.Prefix,
		"role":         k.Role,
		"enabled":      k.Enabled,
		"last_used_at": k.LastUsedAt,
		"expires_at":   k.ExpiresAt,
		"created_at":   k.CreatedAt,
	}
}

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	keys, err := s.DB.ListAPIKeys(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	items := make([]map[string]any, 0, len(keys))
	for i := range keys {
		items = append(items, apiKeyJSON(&keys[i]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name      string `json:"name"`
		Role      string `json:"role"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := decodeJSON(r, &body); err != nil {
		s.badBody(w, r, err)
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "name is required", map[string]any{"field": "name"})
		return
	}
	role := body.Role
	if role == "" {
		role = "admin"
	}
	if role != "admin" && role != "user" {
		writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "role must be admin or user", map[string]any{"field": "role"})
		return
	}
	var expires *string
	if body.ExpiresAt != "" {
		t, perr := time.Parse(time.RFC3339, body.ExpiresAt)
		if perr != nil {
			writeError(w, r, http.StatusUnprocessableEntity, "validation_failed", "expires_at must be RFC3339", map[string]any{"field": "expires_at"})
			return
		}
		v := t.UTC().Format(store.TimeFormat)
		expires = &v
	}
	key, prefix, hash, err := auth.NewAPIKey()
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	k := &store.APIKey{Name: name, KeyHash: hash, Prefix: prefix, Role: role, Enabled: true, ExpiresAt: expires}
	if err := s.DB.CreateAPIKey(r.Context(), k); err != nil {
		s.internalError(w, r, err)
		return
	}
	resp := apiKeyJSON(k)
	resp["key"] = key
	w.Header().Set("Location", "/api/v1/apikey/"+itoa(k.ID))
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleDeleteAPIKey(w http.ResponseWriter, r *http.Request) {
	id, ok := parsePathID(r, "id")
	if !ok {
		writeError(w, r, http.StatusBadRequest, "bad_request", "invalid apikey id", nil)
		return
	}
	if err := s.DB.DeleteAPIKey(r.Context(), id); err != nil {
		if isNotExist(err) {
			writeError(w, r, http.StatusNotFound, "not_found", "apikey not found", nil)
			return
		}
		if errors.Is(err, store.ErrNotExist) {
			writeError(w, r, http.StatusNotFound, "not_found", "apikey not found", nil)
			return
		}
		s.internalError(w, r, err)
		return
	}
	writeNoContent(w)
}
