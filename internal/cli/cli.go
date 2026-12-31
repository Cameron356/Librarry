// Package cli implements the book-acquire-compatible CLI.
package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/doctor"
	"github.com/Cameron356/librarry/internal/hermes"
	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/report"
	"github.com/Cameron356/librarry/internal/runner"
	"github.com/Cameron356/librarry/internal/store"
	"github.com/Cameron356/librarry/internal/watch"
)

const Version = "0.1.0"

var (
	configFlag string
	homeFlag   string
	exitCode   int
)

func loadSettings(cmd *cobra.Command) (*config.Settings, error) {
	q := ""
	if f := cmd.Flags().Lookup("queue"); f != nil {
		q, _ = cmd.Flags().GetString("queue")
	}
	cfg := configFlag
	home := homeFlag
	s, err := config.Load(&cfg, &home, &q)
	if err != nil {
		return nil, err
	}
	return config.SetActive(s), nil
}

func pv(v any) string {
	if v == nil {
		return "None"
	}
	if s, ok := v.(string); ok {
		return s
	}
	if f, ok := v.(float64); ok {
		if f == float64(int64(f)) {
			return fmt.Sprintf("%d", int64(f))
		}
		return fmt.Sprintf("%v", f)
	}
	return fmt.Sprintf("%v", v)
}

func buildRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "book-acquire",
		Short:         "End-to-end ebook acquisition for Kavita",
		Long:          "End-to-end ebook acquisition for Kavita.\n\nTypical flow: init -> add/import -> doctor -> run [--dry-run] [--no-zlib] -> status | report --missing | verify --series",
		Version:       Version,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmd.Help()
		},
	}
	root.SetVersionTemplate("{{.Version}}\n")
	root.CompletionOptions.DisableDefaultCmd = true
	root.PersistentFlags().StringVar(&configFlag, "config", "", "book-acquire.toml path (or $BOOK_ACQUIRE_CONFIG)")
	root.PersistentFlags().StringVar(&homeFlag, "home", "", "state/work/log directory (default from config / $BOOK_ACQUIRE_HOME)")

	// init
	var initPath string
	var initForce bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "write a starter book-acquire.toml",
		RunE: func(cmd *cobra.Command, args []string) error {
			path := initPath
			if path == "" {
				path = os.Getenv("BOOK_ACQUIRE_CONFIG")
			}
			if path == "" {
				cwd, _ := os.Getwd()
				path = filepath.Join(cwd, "book-acquire.toml")
			}
			path = config.ExpandUser(path)
			if _, err := os.Stat(path); err == nil && !initForce {
				fmt.Fprintf(os.Stderr, "refusing to overwrite existing %s (use --force)\n", path)
				exitCode = 1
				return nil
			}
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte(config.StarterConfig), 0o644); err != nil {
				return err
			}
			os.Chmod(path, 0o600)
			fmt.Printf("wrote starter config: %s\n", path)
			fmt.Println("Next: edit paths/backend, then run: book-acquire doctor")
			return nil
		},
	}
	initCmd.Flags().StringVar(&initPath, "path", "", "destination (default ./book-acquire.toml)")
	initCmd.Flags().BoolVar(&initForce, "force", false, "overwrite an existing config")
	root.AddCommand(initCmd)

	// doctor
	var doctorNetwork bool
	doctorCmd := &cobra.Command{
		Use:   "doctor",
		Short: "check config, directories, and configured backend",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := config.Load(&configFlag, &homeFlag, nil)
			if err != nil {
				fmt.Printf("FAIL config: %v\n", err)
				exitCode = 1
				return nil
			}
			config.SetActive(s)
			checks := doctor.RunDoctor(s, doctorNetwork)
			failed := false
			for _, c := range checks {
				fmt.Printf("[%s] %s: %s\n", c.Level, c.Name, c.Detail)
				if c.Level == "FAIL" {
					failed = true
				}
			}
			if failed {
				exitCode = 1
			}
			return nil
		},
	}
	doctorCmd.Flags().BoolVar(&doctorNetwork, "network", false, "also probe libgen/Open Library network reachability")
	root.AddCommand(doctorCmd)

	// add
	var addQueue, addSeries, addNum, addTitle, addAuthor, addQueryCustom string
	addCmd := &cobra.Command{
		Use:   "add",
		Short: "add a wanted book to the queue",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadSettings(cmd)
			if err != nil {
				return err
			}
			if err := s.Ensure(); err != nil {
				return err
			}
			item, err := queue.AddItem(s.Queue, addSeries, addNum, addTitle, addAuthor, addQueryCustom)
			if err != nil {
				return err
			}
			fmt.Printf("added: %s #%s — %s (%s)\n",
				item["series"], item["num"], item["title"], item["author"])
			return nil
		},
	}
	addCmd.Flags().StringVar(&addQueue, "queue", "", "queue JSON path (default <home>/queue.json)")
	addCmd.Flags().StringVar(&addSeries, "series", "", "series (required)")
	addCmd.Flags().StringVar(&addNum, "num", "", "volume number (required)")
	addCmd.Flags().StringVar(&addTitle, "title", "", "title (required)")
	addCmd.Flags().StringVar(&addAuthor, "author", "", "author (required)")
	addCmd.Flags().StringVar(&addQueryCustom, "query-custom", "", "")
	addCmd.MarkFlagRequired("series")
	addCmd.MarkFlagRequired("num")
	addCmd.MarkFlagRequired("title")
	addCmd.MarkFlagRequired("author")
	root.AddCommand(addCmd)

	// import
	var importQueue string
	importCmd := &cobra.Command{
		Use:   "import <file>",
		Short: "import items from a JSON list (e.g. missing-books.json)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadSettings(cmd)
			if err != nil {
				return err
			}
			if err := s.Ensure(); err != nil {
				return err
			}
			raw, err := os.ReadFile(args[0])
			if err != nil {
				return err
			}
			var srcAny any
			if err := json.Unmarshal(raw, &srcAny); err != nil {
				return err
			}
			src, ok := srcAny.([]any)
			if !ok {
				fmt.Fprintln(os.Stderr, "ERROR: import file must be a JSON list")
				exitCode = 2
				return nil
			}
			q, err := queue.LoadQueue(s.Queue)
			if err != nil {
				return err
			}
			existing := map[string]bool{}
			for _, x := range q {
				existing[queue.ItemKey(x)] = true
			}
			added := 0
			for _, rawItem := range src {
				m, _ := rawItem.(map[string]any)
				if m == nil {
					m = map[string]any{}
				}
				numv, _ := m["num"]
				numStr := ""
				if numv != nil {
					numStr = strings.TrimSpace(fmt.Sprintf("%v", numv))
				}
				authorRaw := ""
				if av, ok := m["author"]; ok && av != nil {
					authorRaw = fmt.Sprintf("%v", av)
				}
				if authorRaw == "" {
					authorRaw = "Unknown Author"
				}
				queryRaw := ""
				if qv, ok := m["query"]; ok && qv != nil {
					queryRaw = fmt.Sprintf("%v", qv)
				}
				it := queue.Item{
					"series": strings.TrimSpace(fmt.Sprintf("%v", m["series"])),
					"num":    numStr,
					"title":  strings.TrimSpace(fmt.Sprintf("%v", m["title"])),
					"author": config.NormalizeAuthor(authorRaw),
					"query":  strings.TrimSpace(queryRaw),
				}
				if m["series"] == nil {
					it["series"] = ""
				}
				if m["title"] == nil {
					it["title"] = ""
				}
				if it["title"].(string) == "" {
					continue
				}
				key := queue.ItemKey(it)
				if existing[key] {
					continue
				}
				existing[key] = true
				q = append(q, it)
				added++
			}
			if err := queue.SaveQueue(s.Queue, q); err != nil {
				return err
			}
			fmt.Printf("imported %d item(s) into %s\n", added, s.Queue)
			return nil
		},
	}
	importCmd.Flags().StringVar(&importQueue, "queue", "", "queue JSON path")
	root.AddCommand(importCmd)

	// run
	var runQueue string
	var runLimit int
	var runDryRun, runNoZlib, runUseZlib, runFailOnMissing bool
	var runWorkers, runMaxCandidates int
	var runScanWait, runRefreshWait float64
	runCmd := &cobra.Command{
		Use:   "run",
		Short: "fetch/ingest/verify queue items",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadSettings(cmd)
			if err != nil {
				return err
			}
			useZlib := runUseZlib && !runNoZlib
			if useZlib && !s.ZlibEnabled {
				fmt.Fprintln(os.Stderr, "WARNING: --use-zlib requested while [zlib_phone] enabled=false; enable it in config to allow live phone access")
				useZlib = false
			}
			var limit *int
			if cmd.Flags().Changed("limit") {
				l := runLimit
				limit = &l
			}
			rc, err := runner.Run(s.Queue, s, runner.RunOptions{
				Limit:         limit,
				DryRun:        runDryRun,
				UseZlib:       useZlib,
				Workers:       runWorkers,
				FailOnMissing: runFailOnMissing,
				MaxCandidates: runMaxCandidates,
				ScanWait:      runScanWait,
				RefreshWait:   runRefreshWait,
			})
			if err != nil {
				return err
			}
			exitCode = rc
			return nil
		},
	}
	runCmd.Flags().StringVar(&runQueue, "queue", "", "queue JSON path")
	runCmd.Flags().IntVar(&runLimit, "limit", 0, "limit number of pending items")
	runCmd.Flags().BoolVar(&runDryRun, "dry-run", false, "search and pick only; no download/writes")
	runCmd.Flags().BoolVar(&runNoZlib, "no-zlib", false, "disable z-lib phone source (default is off)")
	runCmd.Flags().BoolVar(&runUseZlib, "use-zlib", false, "allow the z-lib phone fallback (live adb/CDP; requires config enabled)")
	runCmd.MarkFlagsMutuallyExclusive("no-zlib", "use-zlib")
	runCmd.Flags().IntVar(&runWorkers, "workers", 3, "concurrent fetch workers")
	runCmd.Flags().BoolVar(&runFailOnMissing, "fail-on-missing", false, "exit 1 when any item is missing/failed")
	runCmd.Flags().IntVar(&runMaxCandidates, "max-candidates", 4, "max download candidates to try per item")
	runCmd.Flags().Float64Var(&runScanWait, "scan-wait", 15.0, "seconds to wait after Kavita scan")
	runCmd.Flags().Float64Var(&runRefreshWait, "refresh-wait", 10.0, "seconds to wait after Kavita refresh-metadata")
	root.AddCommand(runCmd)

	// status
	var statusQueue string
	var statusJSON bool
	var statusSource string
	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "show queue/state status",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadSettings(cmd)
			if err != nil {
				return err
			}
			useDB, serr := resolveReportSource(s, statusSource)
			if serr != nil {
				fmt.Fprintln(os.Stderr, serr.Error())
				exitCode = 2
				return nil
			}
			format := "table"
			if statusJSON {
				format = "json"
			}
			if useDB {
				ctx := context.Background()
				d, derr := store.Open(ctx, s.DatabasePath)
				if derr != nil {
					fmt.Fprintf(os.Stderr, "ERROR: %v\n", derr)
					exitCode = 1
					return nil
				}
				defer d.Close()
				text, _, rerr := report.ReportStatusDB(ctx, d, format)
				if rerr != nil {
					fmt.Fprintf(os.Stderr, "ERROR: %v\n", rerr)
					exitCode = 1
					return nil
				}
				fmt.Println(text)
				return nil
			}
			q, err := queue.LoadQueue(s.Queue)
			if err != nil {
				return err
			}
			state := queue.LoadState(s.State)
			text, _ := report.ReportStatus(q, state, format)
			fmt.Println(text)
			return nil
		},
	}
	statusCmd.Flags().StringVar(&statusQueue, "queue", "", "queue JSON path")
	statusCmd.Flags().BoolVar(&statusJSON, "json", false, "emit JSON")
	statusCmd.Flags().StringVar(&statusSource, "source", "auto", "data source: auto, db or json")
	root.AddCommand(statusCmd)

	// report
	var reportQueue string
	var reportMissing bool
	var reportFormat string
	var reportSource string
	reportCmd := &cobra.Command{
		Use:   "report",
		Short: "report missing titles or full status",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadSettings(cmd)
			if err != nil {
				return err
			}
			useDB, serr := resolveReportSource(s, reportSource)
			if serr != nil {
				fmt.Fprintln(os.Stderr, serr.Error())
				exitCode = 2
				return nil
			}
			format := "table"
			if reportFormat == "json" {
				format = "json"
			}
			if useDB {
				ctx := context.Background()
				d, derr := store.Open(ctx, s.DatabasePath)
				if derr != nil {
					fmt.Fprintf(os.Stderr, "ERROR: %v\n", derr)
					exitCode = 1
					return nil
				}
				defer d.Close()
				if reportMissing {
					text, _, rerr := report.ReportMissingDB(ctx, d, reportFormat)
					if rerr != nil {
						fmt.Fprintf(os.Stderr, "ERROR: %v\n", rerr)
						exitCode = 1
						return nil
					}
					fmt.Println(text)
					return nil
				}
				text, _, rerr := report.ReportStatusDB(ctx, d, format)
				if rerr != nil {
					fmt.Fprintf(os.Stderr, "ERROR: %v\n", rerr)
					exitCode = 1
					return nil
				}
				fmt.Println(text)
				return nil
			}
			q, err := queue.LoadQueue(s.Queue)
			if err != nil {
				return err
			}
			state := queue.LoadState(s.State)
			if reportMissing {
				text, _ := report.ReportMissing(q, state, reportFormat)
				fmt.Println(text)
				return nil
			}
			text, _ := report.ReportStatus(q, state, format)
			fmt.Println(text)
			return nil
		},
	}
	reportCmd.Flags().BoolVar(&reportMissing, "missing", false, "report missing/failed/pending titles")
	reportCmd.Flags().StringVar(&reportQueue, "queue", "", "queue JSON path")
	reportCmd.Flags().StringVar(&reportFormat, "format", "both", "output format: table, json or both")
	reportCmd.Flags().StringVar(&reportSource, "source", "auto", "data source: auto, db or json")
	root.AddCommand(reportCmd)

	// verify
	var verifySeries, verifyQueue, verifyFormat string
	var verifyExpectCount int
	verifyCmd := &cobra.Command{
		Use:   "verify",
		Short: "verify a series vs queue expectations (Kavita DB or local directory)",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadSettings(cmd)
			if err != nil {
				return err
			}
			var ec *int
			if cmd.Flags().Changed("expect-count") {
				v := verifyExpectCount
				ec = &v
			}
			rc, err := runner.VerifySeriesCommand(verifySeries, s.Queue, s, ec, verifyFormat)
			if err != nil {
				return err
			}
			exitCode = rc
			return nil
		},
	}
	verifyCmd.Flags().StringVar(&verifySeries, "series", "", "series name (required)")
	verifyCmd.Flags().StringVar(&verifyQueue, "queue", "", "queue JSON path")
	verifyCmd.Flags().IntVar(&verifyExpectCount, "expect-count", 0, "expected volume count")
	verifyCmd.Flags().StringVar(&verifyFormat, "format", "both", "output format: table, json or both")
	verifyCmd.MarkFlagRequired("series")
	root.AddCommand(verifyCmd)

	// initiate
	var initHermes, initProvider, initModel, initSchedule, initDeliver string
	var initForceFlag, initNetworkFlag bool
	initiateCmd := &cobra.Command{
		Use:   "initiate",
		Short: "one-shot setup: config + doctor + Hermes biweekly watch cron",
		RunE: func(cmd *cobra.Command, args []string) error {
			cfgPath := configFlag
			if cfgPath == "" {
				cfgPath = os.Getenv("BOOK_ACQUIRE_CONFIG")
			}
			if cfgPath == "" {
				cwd, _ := os.Getwd()
				cfgPath = filepath.Join(cwd, "book-acquire.toml")
			}
			cfgPath = config.ExpandUser(cfgPath)
			if _, err := os.Stat(cfgPath); err != nil {
				if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
					return err
				}
				if err := os.WriteFile(cfgPath, []byte(config.StarterConfig), 0o644); err != nil {
					return err
				}
				os.Chmod(cfgPath, 0o600)
				fmt.Printf("wrote starter config: %s\n", cfgPath)
			}
			os.Setenv("BOOK_ACQUIRE_CONFIG", cfgPath)
			s, err := config.Load(&cfgPath, nil, nil)
			if err != nil {
				fmt.Printf("FAIL config: %v\n", err)
				exitCode = 1
				return nil
			}
			config.SetActive(s)
			failed := false
			for _, c := range doctor.RunDoctor(s, initNetworkFlag) {
				fmt.Printf("[%s] %s: %s\n", c.Level, c.Name, c.Detail)
				if c.Level == "FAIL" {
					failed = true
				}
			}
			if failed {
				fmt.Println("initiate: fix the FAIL checks above, then re-run book-acquire initiate")
				exitCode = 1
				return nil
			}
			hermesPath := hermes.FindHermes(initHermes)
			if hermesPath == "" {
				fmt.Println("hermes CLI not found on PATH — skipping the Hermes watch job (install Hermes or pass --hermes /path/to/hermes and re-run initiate)")
				return nil
			}
			repoDir := ""
			if exe, err := os.Executable(); err == nil {
				repoDir = filepath.Dir(exe)
			}
			var provPtr, modelPtr *string
			if initProvider != "" {
				p := initProvider
				provPtr = &p
			}
			if initModel != "" {
				m := initModel
				modelPtr = &m
			}
			rc := hermes.Initiate(hermesPath, cfgPath, repoDir, provPtr, modelPtr,
				initSchedule, initDeliver, initForceFlag, func(s string) { fmt.Println(s) })
			if rc != 0 {
				exitCode = rc
				return nil
			}
			fmt.Println("")
			fmt.Println("Next:")
			fmt.Printf("  book-acquire --config %s watch add --series \"<series>\" --author \"<author>\" --last-num <N>\n", cfgPath)
			fmt.Printf("  book-acquire --config %s add --series \"<series>\" --num <N> --title \"<title>\" --author \"<author>\"\n", cfgPath)
			fmt.Printf("  book-acquire --config %s run --no-zlib\n", cfgPath)
			fmt.Printf("  book-acquire --config %s watch scan --json   (manual dry check)\n", cfgPath)
			return nil
		},
	}
	initiateCmd.Flags().StringVar(&initHermes, "hermes", "", "path to the hermes CLI (default: from PATH)")
	initiateCmd.Flags().StringVar(&initProvider, "provider", "", "Hermes provider for the watch job")
	initiateCmd.Flags().StringVar(&initModel, "model", "", "Hermes model for the watch job")
	initiateCmd.Flags().StringVar(&initSchedule, "schedule", "", "cron expression (default '0 9 1,15 * *')")
	initiateCmd.Flags().StringVar(&initDeliver, "deliver", "local", "Hermes delivery target (default local)")
	initiateCmd.Flags().BoolVar(&initForceFlag, "force", false, "recreate the job if one with the same name exists")
	initiateCmd.Flags().BoolVar(&initNetworkFlag, "network", false, "also probe libgen/Open Library reachability")
	root.AddCommand(initiateCmd)

	// watch
	watchCmd := &cobra.Command{
		Use:   "watch",
		Short: "followed series: list/add/remove/scan for new volumes",
	}
	// watch list
	var wlJSON bool
	wlCmd := &cobra.Command{
		Use:   "list",
		Short: "show the watched series",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadSettings(cmd)
			if err != nil {
				return err
			}
			if err := s.Ensure(); err != nil {
				return err
			}
			wl := watch.LoadWatchlist(s)
			if wlJSON {
				fmt.Println(config.PrettyJSON(wl, 2))
			} else if len(wl) == 0 {
				fmt.Println("watchlist is empty")
			} else {
				for _, e := range wl {
					author := "?"
					if a, ok := e["author"].(string); ok && a != "" {
						author = a
					}
					match := []string{}
					switch mv := e["match"].(type) {
					case []any:
						for _, x := range mv {
							match = append(match, pv(x))
						}
					case []string:
						match = mv
					}
					fmt.Printf("%-34s %-28s last=%-5s match=%s\n",
						pv(e["series"]), author, pv(e["last_num"]), strings.Join(match, ","))
				}
			}
			return nil
		},
	}
	wlCmd.Flags().BoolVar(&wlJSON, "json", false, "emit JSON")
	watchCmd.AddCommand(wlCmd)

	// watch add
	var waSeries, waAuthor, waMatch, waQuery string
	var waLastNum int
	waCmd := &cobra.Command{
		Use:   "add",
		Short: "watch a series",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadSettings(cmd)
			if err != nil {
				return err
			}
			if err := s.Ensure(); err != nil {
				return err
			}
			var lastAny any
			if cmd.Flags().Changed("last-num") {
				lastAny = waLastNum
			}
			e, err := watch.AddWatch(s, waSeries, waAuthor, waMatch, lastAny, waQuery)
			if err != nil {
				return err
			}
			author := "?"
			if a, ok := e["author"].(string); ok && a != "" {
				author = a
			}
			fmt.Printf("watching: %s (%s) last=%s\n", pv(e["series"]), author, pv(e["last_num"]))
			return nil
		},
	}
	waCmd.Flags().StringVar(&waSeries, "series", "", "series name (required)")
	waCmd.Flags().StringVar(&waAuthor, "author", "", "author")
	waCmd.Flags().StringVar(&waMatch, "match", "", "title tokens that identify a book in this series")
	waCmd.Flags().IntVar(&waLastNum, "last-num", 0, "highest volume number already known")
	waCmd.Flags().StringVar(&waQuery, "query", "", "override source search query")
	waCmd.MarkFlagRequired("series")
	watchCmd.AddCommand(waCmd)

	// watch remove
	var wrSeries string
	wrCmd := &cobra.Command{
		Use:   "remove",
		Short: "stop watching a series",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadSettings(cmd)
			if err != nil {
				return err
			}
			if err := s.Ensure(); err != nil {
				return err
			}
			n := watch.RemoveWatch(s, wrSeries)
			fmt.Printf("removed %d: %s\n", n, wrSeries)
			return nil
		},
	}
	wrCmd.Flags().StringVar(&wrSeries, "series", "", "series name (required)")
	wrCmd.MarkFlagRequired("series")
	watchCmd.AddCommand(wrCmd)

	// watch scan
	var wsGrab, wsJSON bool
	wsCmd := &cobra.Command{
		Use:   "scan",
		Short: "look for new volumes in watched series",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadSettings(cmd)
			if err != nil {
				return err
			}
			if err := s.Ensure(); err != nil {
				return err
			}
			res, err := watch.Scan(s, s.Queue, wsGrab, func(m string) { fmt.Println(m) }, 3)
			if err != nil {
				return err
			}
			if wsJSON {
				fmt.Println(config.PrettyJSON(res, 2))
				return nil
			}
			if newList, ok := res["new"].([]any); ok {
				for _, rv := range newList {
					r, _ := rv.(map[string]any)
					title := r["title"]
					if title == nil || title == "" {
						title = r["row_title"]
					}
					ext := r["ext"]
					fmt.Printf("[NEW] %s — %s (%s) %s\n", pv(r["series"]), pv(title), pv(ext), pv(r["status"]))
				}
			}
			return nil
		},
	}
	wsCmd.Flags().BoolVar(&wsGrab, "grab", false, "enqueue new volumes and run the pipeline")
	wsCmd.Flags().BoolVar(&wsJSON, "json", false, "emit JSON")
	watchCmd.AddCommand(wsCmd)
	root.AddCommand(watchCmd)

	addDBCommands(root)
	addPhase2Commands(root)
	addPhase7Commands(root)
	addBrowserCommands(root)
	addMCPCommands(root)

	return root
}

// Execute runs the CLI and returns the process exit code.
func Execute() int {
	root := buildRoot()
	if err := root.Execute(); err != nil {
		msg := err.Error()
		if len(msg) > 500 {
			msg = msg[:500]
		}
		fmt.Fprintln(os.Stderr, "ERROR: "+msg)
		return 2
	}
	return exitCode
}
