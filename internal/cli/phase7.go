package cli

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/jobs"
	"github.com/Cameron356/librarry/internal/store"
)

func readLine() (string, error) {
	return bufio.NewReader(os.Stdin).ReadString('\n')
}

func addPhase7Commands(root *cobra.Command) {
	addBackupCommand(root)
	addRestoreCommand(root)
}

// ---- backup ----

func addBackupCommand(root *cobra.Command) {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "backup",
		Short: "write a consistent database + secret-key backup into <home>/backups",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			if err := s.Ensure(); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			ctx := context.Background()
			db, err := store.Open(ctx, s.DatabasePath)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			defer db.Close()
			res, err := jobs.RunBackup(ctx, db, s, time.Now(), func(format string, args ...any) {
				fmt.Printf(format+"\n", args...)
			})
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			if asJSON {
				fmt.Println(config.PrettyJSON(res, 2))
				return nil
			}
			fmt.Printf("backup: %s (%v bytes, kept=%v)\n", res["path"], res["size_bytes"], res["kept"])
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	root.AddCommand(cmd)
}

// ---- restore ----

func addRestoreCommand(root *cobra.Command) {
	var fromPath, keyPath string
	var noKey, yes, dryRun, list, asJSON bool
	cmd := &cobra.Command{
		Use:   "restore",
		Short: "restore a backup database (and secret key) into the configured home",
		Long: "Restore a backup produced by `librarry backup` or the daily Backup job.\n\n" +
			"Stop `librarry serve` first (the command refuses while the serve lock is held).\n" +
			"The current database and secret.key are preserved as *.pre-restore-<timestamp>.\n\n" +
			"Restore procedure:\n" +
			"  docker compose stop librarry   (or stop the serve process)\n" +
			"  librarry restore --from /config/backups/librarry-YYYYMMDD-HHMMSS.db --yes\n" +
			"  docker compose start librarry  (migrations apply automatically on start)\n",
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := loadNoQueueConfig(cmd)
			if err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 2
				return nil
			}
			home := s.Home
			if list {
				items := listBackupFiles(home)
				if asJSON {
					fmt.Println(config.PrettyJSON(items, 2))
				} else if len(items) == 0 {
					fmt.Printf("no backups in %s\n", filepath.Join(home, "backups"))
				} else {
					for _, it := range items {
						fmt.Printf("%s  %d bytes  %s\n", it.Name, it.SizeBytes, it.ModTime)
					}
				}
				return nil
			}
			if strings.TrimSpace(fromPath) == "" {
				fmt.Fprintln(os.Stderr, "ERROR: --from PATH is required (or use --list)")
				exitCode = 2
				return nil
			}
			from := config.ExpandUser(fromPath)
			st, serr := os.Stat(from)
			if serr != nil || !st.Mode().IsRegular() {
				fmt.Fprintf(os.Stderr, "ERROR: backup not found: %s\n", from)
				exitCode = 2
				return nil
			}
			keySrc := ""
			if !noKey {
				if strings.TrimSpace(keyPath) != "" {
					keySrc = config.ExpandUser(keyPath)
				} else {
					keySrc = strings.TrimSuffix(from, filepath.Ext(from)) + "-secret.key"
				}
				if _, kerr := os.Stat(keySrc); kerr != nil {
					fmt.Fprintf(os.Stderr, "ERROR: secret key not found: %s (pass --key FILE or --no-key)\n", keySrc)
					exitCode = 2
					return nil
				}
				raw, rerr := os.ReadFile(keySrc)
				if rerr != nil {
					fmt.Fprintf(os.Stderr, "ERROR: reading secret key: %v\n", rerr)
					exitCode = 1
					return nil
				}
				if len(raw) != 32 {
					fmt.Fprintf(os.Stderr, "ERROR: invalid secret key file (want 32 bytes): %s\n", keySrc)
					exitCode = 1
					return nil
				}
			}
			ctx := context.Background()
			ver, seriesCount, verr := validateBackupDB(ctx, from)
			if verr != nil {
				fmt.Fprintf(os.Stderr, "ERROR: invalid backup database: %v\n", verr)
				exitCode = 1
				return nil
			}
			targetDB := filepath.Join(home, "librarry.db")
			targetKey := filepath.Join(home, "secret.key")
			if af, aerr := filepath.Abs(from); aerr == nil {
				if at, terr := filepath.Abs(targetDB); terr == nil && af == at {
					fmt.Fprintf(os.Stderr, "ERROR: backup source is the active database (%s); choose a file in backups/\n", targetDB)
					exitCode = 2
					return nil
				}
			}
			if err := os.MkdirAll(home, 0o700); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			// Refuse while librarry serve holds the single-instance lock.
			lockPath := filepath.Join(home, "serve.lock")
			lockFile, lerr := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
			if lerr != nil {
				fmt.Fprintf(os.Stderr, "ERROR: %v\n", lerr)
				exitCode = 1
				return nil
			}
			if ferr := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); ferr != nil {
				raw, _ := os.ReadFile(lockPath)
				pid := strings.TrimSpace(string(raw))
				if pid == "" {
					pid = "unknown"
				}
				lockFile.Close()
				fmt.Fprintf(os.Stderr, "ERROR: librarry serve is running (pid %s); stop it before restoring\n", pid)
				exitCode = 1
				return nil
			}
			defer func() {
				syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
				lockFile.Close()
			}()

			if dryRun {
				keyPart := "no secret key"
				if !noKey {
					keyPart = keySrc
				}
				if asJSON {
					fmt.Println(config.PrettyJSON(map[string]any{
						"dry_run": true, "from": from, "database": targetDB,
						"key": keySrc, "schema_version": ver, "series": seriesCount,
					}, 2))
				} else {
					fmt.Printf("dry-run: would restore %s -> %s (schema v%d, %d series) key=%s\n",
						from, targetDB, ver, seriesCount, keyPart)
				}
				return nil
			}
			if !yes {
				keyDesc := "(no key)"
				if !noKey {
					keyDesc = "(key " + keySrc + ")"
				}
				fmt.Printf("Restore %s -> %s (schema v%d, %d series) %s? [y/N] ", from, targetDB, ver, seriesCount, keyDesc)
				line, _ := readLine()
				ans := strings.ToLower(strings.TrimSpace(line))
				if ans != "y" && ans != "yes" {
					fmt.Println("aborted")
					exitCode = 1
					return nil
				}
			}
			stamp := time.Now().UTC().Format("20060102-150405")
			preserved := []string{}
			if _, err := os.Stat(targetDB); err == nil {
				dst := targetDB + ".pre-restore-" + stamp
				if err := atomicCopy0600(targetDB, dst); err != nil {
					fmt.Fprintf(os.Stderr, "ERROR: preserving current database: %v\n", err)
					exitCode = 1
					return nil
				}
				preserved = append(preserved, dst)
			}
			if _, err := os.Stat(targetKey); err == nil {
				dst := targetKey + ".pre-restore-" + stamp
				if err := atomicCopy0600(targetKey, dst); err != nil {
					fmt.Fprintf(os.Stderr, "ERROR: preserving current secret key: %v\n", err)
					exitCode = 1
					return nil
				}
				preserved = append(preserved, dst)
			}
			_ = os.Remove(targetDB + "-wal")
			_ = os.Remove(targetDB + "-shm")
			if err := atomicCopy0600(from, targetDB); err != nil {
				fmt.Fprintf(os.Stderr, "ERROR: restoring database: %v\n", err)
				exitCode = 1
				return nil
			}
			if !noKey {
				if err := atomicCopy0600(keySrc, targetKey); err != nil {
					fmt.Fprintf(os.Stderr, "ERROR: restoring secret key: %v\n", err)
					exitCode = 1
					return nil
				}
			}
			if asJSON {
				fmt.Println(config.PrettyJSON(map[string]any{
					"restored": true, "from": from, "database": targetDB,
					"key": keySrc, "schema_version": ver, "series": seriesCount,
					"preserved": preserved,
				}, 2))
			} else {
				fmt.Printf("restored %s from %s (schema v%d, %d series)\n", targetDB, from, ver, seriesCount)
				if !noKey {
					fmt.Printf("restored secret key: %s\n", targetKey)
				}
				for _, p := range preserved {
					fmt.Printf("preserved previous file: %s\n", p)
				}
				fmt.Println("start librarry serve again; pending migrations run automatically")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&fromPath, "from", "", "backup .db file to restore")
	cmd.Flags().StringVar(&keyPath, "key", "", "secret key file from the backup (default: <backup>-secret.key)")
	cmd.Flags().BoolVar(&noKey, "no-key", false, "restore the database only (leave secret.key untouched)")
	cmd.Flags().BoolVar(&yes, "yes", false, "do not prompt for confirmation")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "validate the backup and print the action without writing")
	cmd.Flags().BoolVar(&list, "list", false, "list available backups in <home>/backups")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	root.AddCommand(cmd)
}

type backupFileItem struct {
	Name      string `json:"name"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	ModTime   string `json:"mod_time"`
}

func listBackupFiles(home string) []backupFileItem {
	dir := filepath.Join(home, "backups")
	entries, err := os.ReadDir(dir)
	items := []backupFileItem{}
	if err != nil {
		return items
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, "librarry-") || !strings.HasSuffix(name, ".db") || strings.HasSuffix(name, "-secret.key") {
			continue
		}
		st, serr := e.Info()
		if serr != nil {
			continue
		}
		items = append(items, backupFileItem{
			Name: name, Path: filepath.Join(dir, name), SizeBytes: st.Size(),
			ModTime: st.ModTime().UTC().Format(store.TimeFormat),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].Name > items[j].Name })
	return items
}

func validateBackupDB(ctx context.Context, path string) (int, int64, error) {
	db, err := store.OpenReadOnly(path)
	if err != nil {
		return 0, 0, err
	}
	defer db.CloseReadOnly()
	var ic string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&ic); err != nil {
		return 0, 0, fmt.Errorf("integrity_check: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(ic), "ok") {
		return 0, 0, fmt.Errorf("integrity_check: %s", ic)
	}
	ver, err := db.UserVersion(ctx)
	if err != nil {
		return 0, 0, err
	}
	if ver <= 0 {
		return 0, 0, fmt.Errorf("database has no applied Librarry migrations (user_version=%d)", ver)
	}
	var series int64
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM series").Scan(&series); err != nil {
		return 0, 0, fmt.Errorf("not a librarry database: %w", err)
	}
	return ver, series, nil
}

func atomicCopy0600(src, dst string) error {
	raw, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	dir := filepath.Dir(dst)
	tmp, err := os.CreateTemp(dir, ".librarry-restore-*")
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
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	ok = true
	return nil
}
