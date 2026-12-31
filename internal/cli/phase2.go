package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/spf13/cobra"

	"github.com/Cameron356/librarry/internal/api"
	"github.com/Cameron356/librarry/internal/auth"
	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/health"
	"github.com/Cameron356/librarry/internal/jobs"
	"github.com/Cameron356/librarry/internal/store"
)

func addPhase2Commands(root *cobra.Command) {
	addServeCommand(root)
	addUserCommand(root)
	addAPIKeyCommand(root)
	addConfigCommand(root)
}

// ---- serve ----

func addServeCommand(root *cobra.Command) {
	var listenFlag, adminPasswordFile string
	var noScheduler bool
	serveCmd := &cobra.Command{
		Use:   "serve",
		Short: "run the Librarry daemon (HTTP API + job worker + scheduler)",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := loadNoQueueConfig(cmd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			if err := cfg.Ensure(); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			// Single instance flock.
			lockPath := filepath.Join(cfg.Home, "serve.lock")
			lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				raw, _ := os.ReadFile(lockPath)
				pid := strings.TrimSpace(string(raw))
				if pid == "" {
					pid = "unknown"
				}
				fmt.Fprintf(os.Stderr, "librarry is already running (pid %s)\n", pid)
				lockFile.Close()
				exitCode = 1
				return nil
			}
			_ = lockFile.Truncate(0)
			_, _ = lockFile.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0)
			defer func() {
				syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
				lockFile.Close()
			}()

			ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
			defer stop()

			db, err := store.Open(ctx, cfg.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer db.Close()

			keyPath := filepath.Join(cfg.Home, "secret.key")
			key, err := crypto.LoadOrCreateKey(keyPath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			box, err := crypto.NewBox(key)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}

			// Structured JSON logs to stdout with ts/level/msg keys.
			handler := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
				ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
					if a.Key == slog.TimeKey && len(groups) == 0 {
						return slog.String("ts", a.Value.Time().UTC().Format(time.RFC3339))
					}
					return a
				},
			})
			logger := slog.New(handler)

			boot, err := auth.EnsureAdmin(ctx, db, cfg, adminPasswordFile)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			if boot.Generated != "" {
				fmt.Printf("admin password: %s (shown once)\n", boot.Generated)
			}

			var mgr *jobs.Manager
			mgr = jobs.NewManager(jobs.Deps{
				DB: db, Cfg: cfg, Box: box, Log: logger, Version: health.Version,
				EnqueueQueueSync: func(cctx context.Context) {
					if mgr != nil {
						_, _, _ = mgr.Enqueue(cctx, store.JobInput{Name: "QueueSync", TriggerSrc: "scheduler"})
					}
				},
			})
			mgr.Start(ctx)

			schDisabled := noScheduler || !cfg.Scheduler.Enabled
			sched := jobs.NewScheduler(mgr)
			schedCtx, cancelSched := context.WithCancel(context.Background())
			defer cancelSched()
			if !schDisabled {
				go sched.Run(schedCtx)
			}

			server := api.NewServer(api.Deps{
				DB: db, Cfg: cfg, Box: box, Jobs: mgr, Log: logger,
				StartedAt: time.Now().UTC(),
			})

			listen := cfg.API.Listen
			if listenFlag != "" {
				listen = listenFlag
			}
			ln, err := net.Listen("tcp", listen)
			if err != nil {
				if strings.Contains(strings.ToLower(err.Error()), "address already in use") {
					fmt.Fprintf(os.Stderr, "port already in use: %s\n", listen)
				} else {
					fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				}
				exitCode = 1
				mgr.Stop()
				return nil
			}
			schemaV, _ := db.UserVersion(ctx)
			httpSrv := &http.Server{
				Handler:           server.Handler(),
				ReadHeaderTimeout: 10 * time.Second,
				ReadTimeout:       cfg.API.ReadTimeout,
				WriteTimeout:      cfg.API.WriteTimeout,
			}
			go func() {
				if serr := httpSrv.Serve(ln); serr != nil && serr != http.ErrServerClosed {
					logger.Error("http server stopped", "err", serr)
				}
			}()
			logger.Info("librarry started",
				"version", health.Version,
				"listen", ln.Addr().String(),
				"db", db.Path,
				"schema_version", schemaV,
				"scheduler", !schDisabled,
				"admin_bootstrap", boot.Action,
				"admin_username", boot.Username,
			)

			<-ctx.Done()
			logger.Info("shutting down")
			cancelSched()
			grace := cfg.API.ShutdownGrace
			if grace <= 0 {
				grace = 20 * time.Second
			}
			shutdownCtx, cancel := context.WithTimeout(context.Background(), grace)
			_ = httpSrv.Shutdown(shutdownCtx)
			cancel()
			mgr.Stop()
			_ = db.Close()
			return nil
		},
	}
	serveCmd.Flags().StringVar(&listenFlag, "listen", "", "listen address (default from [api] listen)")
	serveCmd.Flags().BoolVar(&noScheduler, "no-scheduler", false, "disable the scheduler goroutine")
	serveCmd.Flags().StringVar(&adminPasswordFile, "admin-password-file", "", "file with the first-run admin password")
	root.AddCommand(serveCmd)
}

// ---- user ----

func addUserCommand(root *cobra.Command) {
	userCmd := &cobra.Command{Use: "user", Short: "manage local users"}

	var addUsername, addPasswordFile string
	var addAdmin bool
	addCmd := &cobra.Command{
		Use:   "add",
		Short: "add a local user",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			ctx := context.Background()
			d, err := store.Open(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer d.Close()
			pw, generated, err := passwordFromFileOrRandom(addPasswordFile)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			if err := auth.CheckPasswordPolicy(pw); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			hash, err := auth.HashPassword(pw)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			role := "user"
			if addAdmin {
				role = "admin"
			}
			u := &store.User{Username: strings.TrimSpace(addUsername), PasswordHash: hash, Role: role, AuthSource: "local"}
			if err := d.CreateUser(ctx, u); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			fmt.Printf("created user %s (id=%d role=%s)\n", u.Username, u.ID, u.Role)
			if generated != "" {
				fmt.Printf("password: %s (shown once)\n", generated)
			}
			return nil
		},
	}
	addCmd.Flags().StringVar(&addUsername, "username", "", "username (required)")
	addCmd.Flags().StringVar(&addPasswordFile, "password-file", "", "file containing the password")
	addCmd.Flags().BoolVar(&addAdmin, "admin", false, "grant the admin role")
	addCmd.MarkFlagRequired("username")
	userCmd.AddCommand(addCmd)

	var listJSON bool
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "list users",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			ctx := context.Background()
			d, err := store.Open(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer d.Close()
			users, err := d.ListUsers(ctx)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			if listJSON {
				type row struct {
					ID          int64   `json:"id"`
					Username    string  `json:"username"`
					Email       string  `json:"email"`
					Role        string  `json:"role"`
					AuthSource  string  `json:"auth_source"`
					Disabled    bool    `json:"disabled"`
					LastLoginAt *string `json:"last_login_at"`
					CreatedAt   string  `json:"created_at"`
				}
				out := []row{}
				for _, u := range users {
					out = append(out, row{u.ID, u.Username, u.Email, u.Role, u.AuthSource, u.Disabled, u.LastLoginAt, u.CreatedAt})
				}
				fmt.Println(config.PrettyJSON(out, 2))
				return nil
			}
			for _, u := range users {
				last := "-"
				if u.LastLoginAt != nil {
					last = *u.LastLoginAt
				}
				fmt.Printf("%d\t%s\t%s\t%s\tdisabled=%v\tlast_login=%s\n", u.ID, u.Username, u.Role, u.AuthSource, u.Disabled, last)
			}
			return nil
		},
	}
	listCmd.Flags().BoolVar(&listJSON, "json", false, "emit JSON")
	userCmd.AddCommand(listCmd)

	var pwUsername, pwFile string
	passwdCmd := &cobra.Command{
		Use:   "passwd",
		Short: "change a user's password",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			ctx := context.Background()
			d, err := store.Open(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer d.Close()
			u, err := d.GetUserByName(ctx, pwUsername)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: user %s not found\n", pwUsername)
				exitCode = 1
				return nil
			}
			pw, generated, err := passwordFromFileOrRandom(pwFile)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			if err := auth.CheckPasswordPolicy(pw); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			hash, err := auth.HashPassword(pw)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			u.PasswordHash = hash
			u.FailedLogins = 0
			u.LockedUntil = nil
			if err := d.UpdateUser(ctx, u); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			_ = d.RevokeOtherSessions(ctx, u.ID, "")
			fmt.Printf("password updated for %s\n", u.Username)
			if generated != "" {
				fmt.Printf("password: %s (shown once)\n", generated)
			}
			return nil
		},
	}
	passwdCmd.Flags().StringVar(&pwUsername, "username", "", "username (required)")
	passwdCmd.Flags().StringVar(&pwFile, "password-file", "", "file containing the new password")
	passwdCmd.MarkFlagRequired("username")
	userCmd.AddCommand(passwdCmd)

	var disUsername string
	disableCmd := &cobra.Command{
		Use:   "disable",
		Short: "disable a user",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			ctx := context.Background()
			d, err := store.Open(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer d.Close()
			u, err := d.GetUserByName(ctx, disUsername)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: user %s not found\n", disUsername)
				exitCode = 1
				return nil
			}
			if u.Role == "admin" && !u.Disabled {
				if n, _ := d.CountEnabledAdmins(ctx); n <= 1 {
					fmt.Fprintln(os.Stderr, "ERROR: cannot disable the last enabled admin")
					exitCode = 1
					return nil
				}
			}
			u.Disabled = true
			if err := d.UpdateUser(ctx, u); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			fmt.Printf("disabled %s\n", u.Username)
			return nil
		},
	}
	disableCmd.Flags().StringVar(&disUsername, "username", "", "username (required)")
	disableCmd.MarkFlagRequired("username")
	userCmd.AddCommand(disableCmd)

	var delUsername string
	deleteCmd := &cobra.Command{
		Use:   "delete",
		Short: "delete a user",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			ctx := context.Background()
			d, err := store.Open(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer d.Close()
			u, err := d.GetUserByName(ctx, delUsername)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: user %s not found\n", delUsername)
				exitCode = 1
				return nil
			}
			if u.Role == "admin" && !u.Disabled {
				if n, _ := d.CountEnabledAdmins(ctx); n <= 1 {
					fmt.Fprintln(os.Stderr, "ERROR: cannot delete the last enabled admin")
					exitCode = 1
					return nil
				}
			}
			if err := d.DeleteUser(ctx, u.ID); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			fmt.Printf("deleted %s\n", u.Username)
			return nil
		},
	}
	deleteCmd.Flags().StringVar(&delUsername, "username", "", "username (required)")
	deleteCmd.MarkFlagRequired("username")
	userCmd.AddCommand(deleteCmd)

	root.AddCommand(userCmd)
}

func passwordFromFileOrRandom(file string) (pw, generated string, err error) {
	if file != "" {
		p, err := auth.ReadPasswordFile(file)
		return p, "", err
	}
	if env := os.Getenv("LIBRARRY_ADMIN_PASSWORD"); env != "" {
		return env, "", nil
	}
	p, err := auth.RandomPassword()
	if err != nil {
		return "", "", err
	}
	return p, p, nil
}

// ---- apikey ----

func addAPIKeyCommand(root *cobra.Command) {
	apiCmd := &cobra.Command{Use: "apikey", Short: "manage API keys"}

	var createName, createRole, createExpires string
	createCmd := &cobra.Command{
		Use:   "create",
		Short: "create an API key (the key is printed once)",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			ctx := context.Background()
			d, err := store.Open(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer d.Close()
			if _, err := crypto.LoadOrCreateKey(filepath.Join(s.Home, "secret.key")); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			role := createRole
			if role == "" {
				role = "admin"
			}
			if role != "admin" && role != "user" {
				fmt.Fprintln(os.Stderr, "ERROR: --role must be admin or user")
				exitCode = 2
				return nil
			}
			var expires *string
			if createExpires != "" {
				dur, derr := time.ParseDuration(createExpires)
				if derr != nil {
					if secs, serr := strconv.Atoi(createExpires); serr == nil {
						dur = time.Duration(secs) * time.Second
					} else {
						fmt.Fprintf(os.Stderr, "ERROR: invalid --expires %q\n", createExpires)
						exitCode = 2
						return nil
					}
				}
				v := time.Now().UTC().Add(dur).Format(store.TimeFormat)
				expires = &v
			}
			key, prefix, hash, err := auth.NewAPIKey()
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			k := &store.APIKey{Name: strings.TrimSpace(createName), KeyHash: hash, Prefix: prefix,
				Role: role, Enabled: true, ExpiresAt: expires}
			if k.Name == "" {
				fmt.Fprintln(os.Stderr, "ERROR: --name is required")
				exitCode = 2
				return nil
			}
			if err := d.CreateAPIKey(ctx, k); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			fmt.Println(config.PrettyJSON(map[string]any{
				"id":         k.ID,
				"name":       k.Name,
				"key":        key,
				"prefix":     k.Prefix,
				"role":       k.Role,
				"enabled":    k.Enabled,
				"expires_at": k.ExpiresAt,
				"created_at": k.CreatedAt,
			}, 2))
			return nil
		},
	}
	createCmd.Flags().StringVar(&createName, "name", "", "key name (required)")
	createCmd.Flags().StringVar(&createRole, "role", "admin", "role: admin|user")
	createCmd.Flags().StringVar(&createExpires, "expires", "", "expiry duration, e.g. 720h")
	createCmd.MarkFlagRequired("name")
	apiCmd.AddCommand(createCmd)

	var listJSON bool
	listCmd := &cobra.Command{
		Use:   "list",
		Short: "list API keys",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			ctx := context.Background()
			d, err := store.Open(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer d.Close()
			keys, err := d.ListAPIKeys(ctx)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			if listJSON {
				fmt.Println(config.PrettyJSON(keys, 2))
				return nil
			}
			for _, k := range keys {
				exp := "-"
				if k.ExpiresAt != nil {
					exp = *k.ExpiresAt
				}
				fmt.Printf("%d\t%s\t%s\t%s\tenabled=%v\texpires=%s\n", k.ID, k.Name, k.Prefix, k.Role, k.Enabled, exp)
			}
			return nil
		},
	}
	listCmd.Flags().BoolVar(&listJSON, "json", false, "emit JSON")
	apiCmd.AddCommand(listCmd)

	var revokeID int64
	var revokeName string
	revokeCmd := &cobra.Command{
		Use:   "revoke",
		Short: "revoke (delete) an API key by id or name",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			ctx := context.Background()
			d, err := store.Open(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer d.Close()
			var target *store.APIKey
			if revokeID > 0 {
				k, err := d.GetAPIKey(ctx, revokeID)
				if err != nil {
					fmt.Fprintf(os.Stderr, "ERROR: apikey %d not found\n", revokeID)
					exitCode = 1
					return nil
				}
				target = k
			} else if revokeName != "" {
				k, err := d.APIKeyByName(ctx, revokeName)
				if err != nil {
					fmt.Fprintf(os.Stderr, "ERROR: apikey %q not found\n", revokeName)
					exitCode = 1
					return nil
				}
				target = k
			} else {
				fmt.Fprintln(os.Stderr, "ERROR: --id or --name is required")
				exitCode = 2
				return nil
			}
			if err := d.DeleteAPIKey(ctx, target.ID); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			fmt.Printf("revoked apikey %d (%s)\n", target.ID, target.Name)
			return nil
		},
	}
	revokeCmd.Flags().Int64Var(&revokeID, "id", 0, "apikey id")
	revokeCmd.Flags().StringVar(&revokeName, "name", "", "apikey name")
	apiCmd.AddCommand(revokeCmd)

	root.AddCommand(apiCmd)
}

// ---- config ----

func addConfigCommand(root *cobra.Command) {
	cfgCmd := &cobra.Command{Use: "config", Short: "show or set configuration values"}

	var showJSON bool
	showCmd := &cobra.Command{
		Use:   "show",
		Short: "show the effective configuration (secrets masked)",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := config.Load(&configFlag, &homeFlag, nil)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			config.SetActive(s)
			effective := effectiveConfigMap(s)
			if showJSON {
				fmt.Println(config.PrettyJSON(effective, 2))
				return nil
			}
			cfgPath := "(defaults)"
			if s.ConfigPath != nil {
				cfgPath = *s.ConfigPath
			}
			fmt.Printf("config_file = %s\n", cfgPath)
			printFlattened("", effective)
			return nil
		},
	}
	showCmd.Flags().BoolVar(&showJSON, "json", false, "emit JSON")
	cfgCmd.AddCommand(showCmd)

	setCmd := &cobra.Command{
		Use:   "set key=value",
		Short: "set one config value in the config file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			kv := strings.SplitN(args[0], "=", 2)
			if len(kv) != 2 || strings.TrimSpace(kv[0]) == "" {
				fmt.Fprintln(os.Stderr, "ERROR: usage: librarry config set key=value")
				exitCode = 2
				return nil
			}
			key := strings.TrimSpace(kv[0])
			val := strings.TrimSpace(kv[1])
			path := configFlag
			if path == "" {
				path = os.Getenv("BOOK_ACQUIRE_CONFIG")
			}
			if path == "" {
				cwd, _ := os.Getwd()
				path = filepath.Join(cwd, "book-acquire.toml")
			}
			path = config.ExpandUser(path)
			doc := map[string]any{}
			if raw, err := os.ReadFile(path); err == nil {
				if err := toml.Unmarshal(raw, &doc); err != nil {
					fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
					exitCode = 1
					return nil
				}
			}
			parts := strings.SplitN(key, ".", 2)
			if len(parts) != 2 {
				fmt.Fprintln(os.Stderr, "ERROR: key must be section.name (e.g. general.library_dir or api.listen)")
				exitCode = 2
				return nil
			}
			secName, leaf := parts[0], parts[1]
			sec, ok := doc[secName].(map[string]any)
			if !ok {
				sec = map[string]any{}
				doc[secName] = sec
			}
			sec[leaf] = parseConfigValue(val)
			if err := writeTOMLFile(path, doc); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			fmt.Printf("updated %s: %s=%s\n", path, key, val)
			return nil
		},
	}
	cfgCmd.AddCommand(setCmd)
	root.AddCommand(cfgCmd)
}

func parseConfigValue(v string) any {
	switch strings.ToLower(v) {
	case "true":
		return true
	case "false":
		return false
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(v, 64); err == nil {
		return f
	}
	return v
}

func writeTOMLFile(path string, doc map[string]any) error {
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	tmp, err := os.CreateTemp(dir, ".librarry-toml-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		tmp.Close()
		if !ok {
			os.Remove(tmpName)
		}
	}()
	if err := toml.NewEncoder(tmp).Encode(doc); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}

func maskIfSet(s string) string {
	if s == "" {
		return ""
	}
	return "••••"
}

func effectiveConfigMap(s *config.Settings) map[string]any {
	cfgFile := ""
	if s.ConfigPath != nil {
		cfgFile = *s.ConfigPath
	}
	return map[string]any{
		"config_file": cfgFile,
		"general": map[string]any{
			"home": s.Home, "backend": s.Backend, "library_dir": s.LibraryDir,
		},
		"libgen": map[string]any{"base_url": s.LibgenBase, "fallback_url": s.LibgenFallback},
		"ssh": map[string]any{
			"host": s.SSHHost, "inbox": s.Inbox, "ingest": s.Ingest, "library": s.Library,
			"series_map": s.SeriesMap, "watcher_cmd": s.WatcherCmd, "sweep_cmd": s.SweepCmd,
			"kavita_db": s.KavitaDB, "kavita_url": s.KavitaURL, "library_id": s.LibraryID,
			"kavita_api_key": maskIfSet(s.KavitaAPIKey),
		},
		"zlib_phone": map[string]any{"enabled": s.ZlibEnabled, "serial": s.ZlibSerial},
		"database":   map[string]any{"path": s.DatabasePath},
		"api": map[string]any{
			"listen": s.API.Listen, "base_path": s.API.BasePath, "public_url": s.API.PublicURL,
			"api_key": maskIfSet(s.API.APIKey), "read_timeout": s.API.ReadTimeout.String(),
			"write_timeout": s.API.WriteTimeout.String(), "shutdown_grace": s.API.ShutdownGrace.String(),
			"request_log": s.API.RequestLog,
		},
		"auth": map[string]any{
			"mode": s.Auth.Mode, "cookie_name": s.Auth.CookieName, "cookie_secure": s.Auth.CookieSecure,
			"session_ttl": s.Auth.SessionTTL.String(), "admin_username": s.Auth.AdminUsername,
			"admin_password_file": s.Auth.AdminPasswordFile,
			"oidc": map[string]any{
				"enabled": s.Auth.OIDC.Enabled, "issuer_url": s.Auth.OIDC.IssuerURL,
				"client_id": s.Auth.OIDC.ClientID, "client_secret": maskIfSet(s.Auth.OIDC.ClientSecret),
				"scopes": s.Auth.OIDC.Scopes, "allowed_emails": s.Auth.OIDC.AllowedEmails,
				"allowed_groups": s.Auth.OIDC.AllowedGroups, "admin_groups": s.Auth.OIDC.AdminGroups,
				"username_claim": s.Auth.OIDC.UsernameClaim,
			},
		},
		"scheduler": map[string]any{"enabled": s.Scheduler.Enabled, "tick": s.Scheduler.Tick.String()},
	}
}

func printFlattened(prefix string, m map[string]any) {
	for k, v := range m {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		switch t := v.(type) {
		case map[string]any:
			printFlattened(key, t)
		case string:
			fmt.Printf("%s = %q\n", key, t)
		case []string:
			b, _ := json.Marshal(t)
			fmt.Printf("%s = %s\n", key, string(b))
		default:
			fmt.Printf("%s = %v\n", key, t)
		}
	}
}
