package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/spf13/cobra"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/store"
	"github.com/Cameron356/librarry/internal/store/dbimport"
)

func addDBCommands(root *cobra.Command) {
	// db-migrate
	var toVersion int
	migrateCmd := &cobra.Command{
		Use:   "db-migrate",
		Short: "apply database schema migrations",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				return err
			}
			ctx := context.Background()
			d, err := store.OpenRaw(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer d.Close()
			cur, err := d.UserVersion(ctx)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			target := 0
			if cmd.Flags().Changed("to") {
				target = toVersion
				if target < cur {
					fmt.Fprintln(os.Stderr, "downgrade not supported; restore a backup")
					exitCode = 2
					return nil
				}
			}
			if err := store.MigrateTo(ctx, d, target); err != nil {
				if errors.Is(err, store.ErrDowngrade) {
					fmt.Fprintln(os.Stderr, "downgrade not supported; restore a backup")
					exitCode = 2
					return nil
				}
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			if err := store.Seed(ctx, d, s); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			nv, _ := d.UserVersion(ctx)
			fmt.Printf("migrated %s to version %d\n", d.Path, nv)
			return nil
		},
	}
	migrateCmd.Flags().IntVar(&toVersion, "to", 0, "migrate up to version N (default: all)")
	root.AddCommand(migrateCmd)

	// db-info
	var infoJSON bool
	infoCmd := &cobra.Command{
		Use:   "db-info",
		Short: "show database path, schema version and table row counts",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				return err
			}
			ctx := context.Background()
			d, err := store.Open(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer d.Close()
			version, err := d.UserVersion(ctx)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			counts, err := d.TableCounts(ctx)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			if infoJSON {
				payload := map[string]any{
					"path":           d.Path,
					"user_version":   version,
					"schema_version": version,
					"tables":         counts,
				}
				fmt.Println(config.PrettyJSON(payload, 2))
				return nil
			}
			fmt.Printf("path: %s\n", d.Path)
			fmt.Printf("user_version: %d\n", version)
			names := make([]string, 0, len(counts))
			for n := range counts {
				names = append(names, n)
			}
			sort.Strings(names)
			for _, n := range names {
				fmt.Printf("%-20s %d\n", n, counts[n])
			}
			return nil
		},
	}
	infoCmd.Flags().BoolVar(&infoJSON, "json", false, "emit JSON")
	root.AddCommand(infoCmd)

	// db-import
	var queuePath, statePath, watchlistPath, seriesMapPath string
	var fromSSH, kavitaDB, kavitaSSH, libraryRoot string
	var skipKavita, dryRun, importJSON bool
	importCmd := &cobra.Command{
		Use:   "db-import",
		Short: "import queue/state/watchlist/series-map/Kavita data into the database",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				return err
			}
			ctx := context.Background()
			d, err := store.Open(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer d.Close()
			opts := dbimport.Options{
				Home:          s.Home,
				Config:        s,
				QueuePath:     queuePath,
				StatePath:     statePath,
				WatchlistPath: watchlistPath,
				SeriesMapPath: seriesMapPath,
				FromSSH:       fromSSH,
				KavitaDB:      kavitaDB,
				KavitaSSH:     kavitaSSH,
				SkipKavita:    skipKavita,
				DryRun:        dryRun,
				LibraryRoot:   libraryRoot,
			}
			rep, err := dbimport.Run(ctx, d, opts)
			if err != nil {
				var fnf *dbimport.FileNotFoundError
				if errors.As(err, &fnf) {
					fmt.Fprintln(os.Stderr, fnf.Error())
					exitCode = 2
					return nil
				}
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			if importJSON {
				fmt.Println(rep.JSON())
			} else {
				fmt.Print(rep.Text())
			}
			return nil
		},
	}
	importCmd.Flags().StringVar(&queuePath, "queue", "", "queue.json path")
	importCmd.Flags().StringVar(&statePath, "state", "", "state.json path")
	importCmd.Flags().StringVar(&watchlistPath, "watchlist", "", "watchlist.json path")
	importCmd.Flags().StringVar(&seriesMapPath, "series-map", "", "series-map.json path (or ssh:<host>:<path>)")
	importCmd.Flags().StringVar(&fromSSH, "from-ssh", "", "ssh host override for series-map reads")
	importCmd.Flags().StringVar(&kavitaDB, "kavita-db", "", "local Kavita sqlite db path (read-only)")
	importCmd.Flags().StringVar(&kavitaSSH, "kavita-ssh", "", "HOST:PATH to read Kavita sqlite db over ssh (read-only)")
	importCmd.Flags().StringVar(&libraryRoot, "library-root", "", "library root for synthetic series-map file paths")
	importCmd.Flags().BoolVar(&skipKavita, "skip-kavita", false, "skip Kavita import")
	importCmd.Flags().BoolVar(&dryRun, "dry-run", false, "run the import then roll back")
	importCmd.Flags().BoolVar(&importJSON, "json", false, "emit JSON")
	root.AddCommand(importCmd)

	// db-repair
	var repairDryRun, repairJSON bool
	repairCmd := &cobra.Command{
		Use:   "db-repair",
		Short: "reconcile legacy DB verified flags and imported book statuses",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				return err
			}
			ctx := context.Background()
			d, err := store.OpenRaw(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer d.Close()
			rep, err := store.Repair(ctx, d, store.RepairOptions{DryRun: repairDryRun})
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			if repairJSON {
				fmt.Println(rep.JSON())
			} else {
				fmt.Print(rep.Text())
			}
			return nil
		},
	}
	repairCmd.Flags().BoolVar(&repairDryRun, "dry-run", false, "report changes without applying them")
	repairCmd.Flags().BoolVar(&repairJSON, "json", false, "emit JSON")
	root.AddCommand(repairCmd)
}

func loadNoQueueConfig(cmd *cobra.Command) (*config.Settings, error) {
	cfg := configFlag
	home := homeFlag
	s, err := config.Load(&cfg, &home, nil)
	if err != nil {
		return nil, err
	}
	return config.SetActive(s), nil
}

func resolveReportSource(s *config.Settings, source string) (bool, error) {
	switch source {
	case "", "auto":
		if _, err := os.Stat(s.DatabasePath); err == nil {
			return true, nil
		}
		return false, nil
	case "db":
		return true, nil
	case "json":
		return false, nil
	default:
		return false, fmt.Errorf("invalid --source %q (want auto, db or json)", source)
	}
}
