// Package api implements the Librarry HTTP API (phase 2).
package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Cameron356/librarry/internal/auth"
	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/health"
	"github.com/Cameron356/librarry/internal/jobs"
	"github.com/Cameron356/librarry/internal/lending"
	_ "github.com/Cameron356/librarry/internal/lending/install"
	"github.com/Cameron356/librarry/internal/store"
	webui "github.com/Cameron356/librarry/web"
)

type ctxKey int

const ctxRequestID ctxKey = 1

// Server wires the API handlers.
type Server struct {
	DB        *store.DB
	Cfg       *config.Settings
	Box       *crypto.Box
	Jobs      *jobs.Manager
	Auth      *auth.Authenticator
	Limiter   *auth.Limiter
	Log       *slog.Logger
	StartedAt time.Time
	Version   string
	Commit    string
	BuildDate string
	// Now overrides time.Now for tests.
	Now func() time.Time
	// ConfigPath is where PUT /config writes (default cfg.ConfigPath or ./librarry.toml).
	ConfigPath string
	// HTTPClient overrides external lookups/tests.
	HTTPClient *http.Client
	// Lending overrides POST /credential/{id}/test behaviour (tests).
	Lending lending.Tester
	// WebFS overrides the embedded web/dist filesystem (tests). Defaults to
	// the embedded build; an empty FS degrades to API-only mode.
	WebFS fs.FS
}

// Deps are the constructor arguments.
type Deps struct {
	DB        *store.DB
	Cfg       *config.Settings
	Box       *crypto.Box
	Jobs      *jobs.Manager
	Log       *slog.Logger
	Commit    string
	BuildDate string
	StartedAt time.Time
}

// NewServer builds the API server.
func NewServer(d Deps) *Server {
	log := d.Log
	if log == nil {
		log = slog.Default()
	}
	started := d.StartedAt
	if started.IsZero() {
		started = time.Now().UTC()
	}
	s := &Server{
		DB:        d.DB,
		Cfg:       d.Cfg,
		Box:       d.Box,
		Jobs:      d.Jobs,
		Log:       log,
		StartedAt: started,
		Version:   health.Version,
		Commit:    d.Commit,
		BuildDate: d.BuildDate,
		Limiter:   auth.NewLimiter(5, 5*time.Minute),
		WebFS:     webui.FS(),
	}
	s.Auth = &auth.Authenticator{DB: d.DB, Cfg: d.Cfg}
	if d.Cfg != nil && d.Cfg.ConfigPath != nil {
		s.ConfigPath = *d.Cfg.ConfigPath
	}
	auth.RegisterUnauthorizedWriter(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required", nil)
	})
	return s
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) logError(msg string, args ...any) {
	if s.Log != nil {
		s.Log.Error(msg, args...)
	}
}

// Handler returns the root HTTP handler.
func (s *Server) Handler() http.Handler {
	root := chi.NewRouter()
	root.Use(s.recoverMiddleware)
	root.Use(s.requestIDMiddleware)
	root.Use(s.logMiddleware)
	root.NotFound(func(w http.ResponseWriter, r *http.Request) {
		// Unknown paths outside the API also get the JSON envelope.
		writeError(w, r, http.StatusNotFound, "not_found", "route not found", nil)
	})
	root.MethodNotAllowed(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil)
	})

	api := chi.NewRouter()
	api.NotFound(s.notFound)
	api.MethodNotAllowed(s.methodNotAllowed)
	s.mountAPI(api)

	base := ""
	if s.Cfg != nil {
		base = strings.TrimRight(s.Cfg.API.BasePath, "/")
	}
	// Phase 7: Readarr API shim (Prowlarr app sync) and Torznab provider.
	readarr := s.readarrHandler()
	torznab := http.HandlerFunc(s.handleTorznab)
	root.Get("/torznab/api", torznab)
	root.Get("/torznab/api/", torznab)
	root.Mount("/readarr/api/v1", readarr)
	if base != "" {
		root.Get(base+"/torznab/api", torznab)
		root.Get(base+"/torznab/api/", torznab)
		root.Mount(base+"/readarr/api/v1", readarr)
	}
	web := s.webHandler(base)
	if base != "" {
		root.Mount(base+"/api/v1", api)
		redirectToBase := func(w http.ResponseWriter, r *http.Request) {
			target := base + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, target, http.StatusMovedPermanently)
		}
		root.Get(base, redirectToBase)
		root.Get("/", redirectToBase)
		root.Handle(base+"/*", web)
	} else {
		root.Mount("/api/v1", api)
		root.Handle("/*", web)
	}
	return root
}

func (s *Server) mountAPI(r chi.Router) {
	// Public endpoints: only health (unauthenticated form).
	r.Get("/system/health", s.handleHealth)

	r.Group(func(r chi.Router) {
		r.Use(s.Auth.Middleware)

		// System
		r.Get("/system/status", s.handleStatus)
		r.Get("/system/settings", s.handleGetSettings)
		r.With(s.adminOnly).Put("/system/settings", s.handlePutSettings)
		r.Get("/config", s.handleGetConfig)
		r.With(s.adminOnly).Put("/config", s.handlePutConfig)
		r.With(s.adminOnly).Post("/system/backup", s.handlePostBackup)
		r.With(s.adminOnly).Get("/system/backup", s.handleListBackups)

		// Series
		r.Get("/series", s.handleListSeries)
		r.Post("/series", s.adminWrapped(s.handleCreateSeries))
		r.Get("/series/{id}", s.handleGetSeries)
		r.Get("/series/{id}/releases", s.handleSeriesReleases)
		r.Patch("/series/{id}", s.adminWrapped(s.handlePatchSeries))
		r.Put("/series/{id}", s.adminWrapped(s.handlePutSeries))
		r.Delete("/series/{id}", s.adminWrapped(s.handleDeleteSeries))
		r.Get("/calendar", s.handleCalendar)

		// Books
		r.Get("/book", s.handleListBooks)
		r.Get("/book/lookup", s.handleBookLookup)
		r.Post("/book", s.adminWrapped(s.handleCreateBook))
		r.Get("/book/{id}", s.handleGetBook)
		r.Patch("/book/{id}", s.adminWrapped(s.handlePatchBook))
		r.Delete("/book/{id}", s.adminWrapped(s.handleDeleteBook))

		// Request portal (family ebook requests)
		r.Post("/request", s.handleCreateRequest)
		r.Get("/request", s.handleListRequests)
		r.Get("/request/{id}", s.handleGetRequest)
		r.Patch("/request/{id}", s.adminWrapped(s.handlePatchRequest))
		r.Delete("/request/{id}", s.handleDeleteRequest)
		r.Post("/request/{id}/approve", s.adminWrapped(s.handleApproveRequest))
		r.Post("/request/{id}/deny", s.adminWrapped(s.handleDenyRequest))

		// Queue / history / wanted
		r.Get("/queue", s.handleListQueue)
		r.Post("/queue/sync", s.handlePostQueueSync)
		r.Get("/queue/{id}", s.handleGetQueue)
		r.Delete("/queue/{id}", s.adminWrapped(s.handleDeleteQueue))
		r.Post("/queue/{id}/retry", s.adminWrapped(s.handleRetryQueue))
		r.Get("/history", s.handleListHistory)
		r.Get("/history/{id}", s.handleGetHistory)
		r.Delete("/history/{id}", s.adminWrapped(s.handleDeleteHistory))
		r.Get("/wanted/missing", s.handleWantedMissing)
		r.Get("/wanted/cutoff", s.handleWantedCutoff)

		// Search
		r.Get("/search", s.handleSearch)
		r.Post("/search/interactive", s.handleInteractiveSearch)
		r.Post("/search/grab", s.adminWrapped(s.handleSearchGrab))

		// Readarr shim collections (Prowlarr app-sync fields; arrays).
		r.Get("/rootfolder", s.readarrRootFolders)
		r.Get("/qualityprofile", s.readarrQualityProfiles)
		r.Get("/languageprofile", s.readarrLanguageProfiles)
		r.Get("/metadataprofile", s.readarrMetadataProfiles)

		// Indexers (dual-shaped for Prowlarr/Readarr requests; see readarr.go)
		r.Get("/indexer", s.adminWrapped(s.handleListIndexersDual))
		r.Post("/indexer", s.adminWrapped(s.handleCreateIndexerDual))
		r.Post("/indexer/test", s.adminWrapped(s.handleTestIndexerDual))
		r.Post("/indexer/import/prowlarr", s.adminWrapped(s.handleImportProwlarr))
		r.Get("/indexer/schema", s.adminWrapped(s.handleReadarrIndexerSchema))
		r.Get("/indexer/{id}", s.adminWrapped(s.handleGetIndexerDual))
		r.Put("/indexer/{id}", s.adminWrapped(s.handlePutIndexerDual))
		r.Patch("/indexer/{id}", s.adminWrapped(s.handlePatchIndexer))
		r.Delete("/indexer/{id}", s.adminWrapped(s.handleDeleteIndexer))
		r.Post("/indexer/{id}/test", s.adminWrapped(s.handleTestIndexerSaved))
		r.Get("/indexer/{id}/caps", s.adminWrapped(s.handleIndexerCaps))

		// Blocklist
		r.Get("/blocklist", s.adminWrapped(s.handleListBlocklist))
		r.Post("/blocklist", s.adminWrapped(s.handleCreateBlocklist))
		r.Delete("/blocklist/{id}", s.adminWrapped(s.handleDeleteBlocklist))

		// Download clients
		r.Get("/downloadclient", s.adminWrapped(s.handleListDCl))
		r.Post("/downloadclient", s.adminWrapped(s.handleCreateDC))
		r.Post("/downloadclient/test", s.adminWrapped(s.handleTestDCUnsaved))
		r.Get("/downloadclient/{id}", s.adminWrapped(s.handleGetDC))
		r.Put("/downloadclient/{id}", s.adminWrapped(s.handlePutDC))
		r.Patch("/downloadclient/{id}", s.adminWrapped(s.handlePatchDC))
		r.Delete("/downloadclient/{id}", s.adminWrapped(s.handleDeleteDC))
		r.Post("/downloadclient/{id}/test", s.adminWrapped(s.handleTestDCSaved))

		// Credentials
		r.Get("/credential", s.adminWrapped(s.handleListCredentials))
		r.Post("/credential", s.adminWrapped(s.handleCreateCredential))
		r.Get("/credential/{id}", s.adminWrapped(s.handleGetCredential))
		r.Put("/credential/{id}", s.adminWrapped(s.handlePutCredential))
		r.Patch("/credential/{id}", s.adminWrapped(s.handlePatchCredential))
		r.Delete("/credential/{id}", s.adminWrapped(s.handleDeleteCredential))
		r.Post("/credential/{id}/test", s.adminWrapped(s.handleTestCredential))

		// Source
		r.Get("/sources", s.handleSources)

		// Loans / holds / lending
		r.Get("/loans", s.handleListLoans)
		r.Get("/loans/quota", s.handleLoansQuota)
		r.Get("/loans/{id}", s.handleGetLoan)
		r.Delete("/loans/{id}", s.adminWrapped(s.handleDeleteLoan))
		r.Post("/loans/{id}/return", s.adminWrapped(s.handleReturnLoan))
		r.Post("/loans/{id}/renew", s.adminWrapped(s.handleRenewLoan))
		r.Post("/loans/{id}/download", s.adminWrapped(s.handleDownloadLoan))
		r.Get("/holds", s.handleListHolds)
		r.Post("/holds", s.adminWrapped(s.handleCreateHold))
		r.Delete("/holds/{id}", s.adminWrapped(s.handleDeleteHold))
		r.Post("/holds/{id}/borrow", s.adminWrapped(s.handleBorrowHold))
		r.Get("/lending/libraries", s.adminWrapped(s.handleLendingLibraries))

		// Notifications (event log + channel settings)
		r.Get("/notifications", s.handleListNotifications)
		r.Get("/notifications/settings", s.handleGetNotificationSettings)
		r.With(s.adminOnly).Put("/notifications/settings", s.handlePutNotificationSettings)

		// Commands (jobs)
		r.Get("/command", s.handleListCommands)
		r.Post("/command", s.handlePostCommand)
		r.Get("/command/{id}", s.handleGetCommand)
		r.Delete("/command/{id}", s.adminWrapped(s.handleDeleteCommand))

		// Auth
		r.Get("/auth/me", s.handleMe)
		r.Post("/auth/logout", s.handleLogout)
		r.Post("/auth/password", s.handlePassword)
		r.Get("/auth/oidc/start", s.handleOIDCStub)
		r.Get("/auth/oidc/callback", s.handleOIDCStub)

		// Users
		r.Get("/user", s.adminWrapped(s.handleListUsers))
		r.Post("/user", s.adminWrapped(s.handleCreateUser))
		r.Patch("/user/{id}", s.adminWrapped(s.handlePatchUser))
		r.Delete("/user/{id}", s.adminWrapped(s.handleDeleteUser))

		// API keys
		r.Get("/apikey", s.adminWrapped(s.handleListAPIKeys))
		r.Post("/apikey", s.adminWrapped(s.handleCreateAPIKey))
		r.Delete("/apikey/{id}", s.adminWrapped(s.handleDeleteAPIKey))
	})

	// Login is public (rate-limited inside the handler).
	r.Post("/auth/login", s.handleLogin)
}

// adminOnly is middleware requiring the admin role.
func (s *Server) adminOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := auth.FromContext(r.Context())
		if id == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required", nil)
			return
		}
		if id.Role != "admin" {
			writeError(w, r, http.StatusForbidden, "forbidden", "admin role required", nil)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// adminWrapped guards a handler with adminOnly.
func (s *Server) adminWrapped(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := auth.FromContext(r.Context())
		if id == nil {
			writeError(w, r, http.StatusUnauthorized, "unauthorized", "authentication required", nil)
			return
		}
		if id.Role != "admin" {
			writeError(w, r, http.StatusForbidden, "forbidden", "admin role required", nil)
			return
		}
		h(w, r)
	}
}

func (s *Server) recoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				if s.Log != nil {
					s.Log.Error("panic in handler", "panic", rec, "path", r.URL.Path)
				}
				writeError(w, r, http.StatusInternalServerError, "internal", "internal server error", nil)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requestIDMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.Header.Get("X-Request-Id"))
		if id == "" {
			b := make([]byte, 8)
			_, _ = rand.Read(b)
			id = hex.EncodeToString(b)
		}
		if len(id) > 128 {
			id = id[:128]
		}
		w.Header().Set("X-Request-Id", id)
		ctx := context.WithValue(r.Context(), ctxRequestID, id)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (sw *statusWriter) WriteHeader(code int) {
	sw.status = code
	sw.ResponseWriter.WriteHeader(code)
}

func (sw *statusWriter) Write(b []byte) (int, error) {
	if sw.status == 0 {
		sw.status = http.StatusOK
	}
	return sw.ResponseWriter.Write(b)
}

func (s *Server) logMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w}
		slot := &auth.IdentitySlot{}
		r = r.WithContext(auth.WithIdentitySlot(r.Context(), slot))
		next.ServeHTTP(sw, r)
		status := sw.status
		if status == 0 {
			status = http.StatusOK
		}
		if s.Cfg == nil || s.Cfg.API.RequestLog {
			user := ""
			// The identity is resolved in handlers; derive from context if present.
			if slot.Identity != nil {
				user = slot.Identity.Username
			}
			if s.Log != nil {
				s.Log.Info("http",
					"method", r.Method,
					"path", r.URL.Path,
					"status", status,
					"dur_ms", time.Since(start).Milliseconds(),
					"request_id", requestIDFrom(r),
					"user", user,
					"ip", auth.ClientIP(r),
				)
			}
		}
	})
}
