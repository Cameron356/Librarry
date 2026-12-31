package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/lending/browser"
)

func addBrowserCommands(root *cobra.Command) {
	addBrowserCheckCommand(root)
	addBrowserInstallCommand(root)
}

// ---- browser-check ----

func addBrowserCheckCommand(root *cobra.Command) {
	var binary, driverDir string
	var timeout int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "browser-check",
		Short: "smoke-test the headless chromium driver (launch + data: URL)",
		Long: "Launches headless Chromium through the Playwright driver, opens a data: URL and\n" +
			"prints OK plus the browser version. Exits nonzero on failure. Useful for\n" +
			"verifying the Docker image or a host install:\n\n" +
			"  librarry browser-check\n" +
			"  librarry browser-check --binary /usr/bin/chromium --timeout 30",
		RunE: func(cmd *cobra.Command, args []string) error {
			// Load config only to settle HOME; browser-check must work with no
			// config file and no database.
			if s, err := loadNoQueueConfig(cmd); err == nil {
				config.SetActive(s)
			}
			ctx := context.Background()
			ver, err := browser.Check(ctx, browser.CheckOptions{
				Binary:          binary,
				TimeoutSeconds:  timeout,
				DriverDirectory: driverDir,
			})
			if err != nil {
				if asJSON {
					fmt.Println(config.PrettyJSON(map[string]any{"ok": false, "error": err.Error()}, 2))
				} else {
					fmt.Fprintf(os.Stderr, "FAIL browser: %v\n", err)
				}
				exitCode = 1
				return nil
			}
			if asJSON {
				fmt.Println(config.PrettyJSON(map[string]any{"ok": true, "browser": "chromium", "version": ver}, 2))
			} else {
				fmt.Printf("OK chromium %s\n", ver)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&binary, "binary", "", "chromium executable path override (default: bundled chromium)")
	cmd.Flags().StringVar(&driverDir, "driver-dir", "", "Playwright driver directory (default: $PLAYWRIGHT_DRIVER_PATH or ~/.cache/ms-playwright-go)")
	cmd.Flags().IntVar(&timeout, "timeout", 30, "launch/navigation timeout in seconds")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	root.AddCommand(cmd)
}

// ---- browser-install ----

func addBrowserInstallCommand(root *cobra.Command) {
	var driverDir, browsers string
	var onlyShell, withDeps bool
	cmd := &cobra.Command{
		Use:   "browser-install",
		Short: "download the Playwright driver and chromium browser",
		Long: "Downloads the Playwright driver (bundled node + CLI) and the chromium browser\n" +
			"for the headless Libby fallback. Destinations follow the playwright-go env\n" +
			"vars:\n\n" +
			"  PLAYWRIGHT_DRIVER_PATH     driver directory (node + package)\n" +
			"  PLAYWRIGHT_BROWSERS_PATH   browser cache directory (chromium-*)\n\n" +
			"With no env vars playwright-go uses ~/.cache/ms-playwright-go/<version> and\n" +
			"~/.cache/ms-playwright. The Docker image installs into /ms-playwright.",
		RunE: func(cmd *cobra.Command, args []string) error {
			list := []string{}
			for _, b := range strings.Split(browsers, ",") {
				if b = strings.TrimSpace(b); b != "" {
					list = append(list, b)
				}
			}
			if len(list) == 0 {
				list = []string{"chromium"}
			}
			fmt.Printf("installing Playwright driver + %s", strings.Join(list, ","))
			if d := os.Getenv("PLAYWRIGHT_DRIVER_PATH"); d != "" {
				fmt.Printf(" (driver %s)", d)
			}
			if d := os.Getenv("PLAYWRIGHT_BROWSERS_PATH"); d != "" {
				fmt.Printf(" (browsers %s)", d)
			}
			fmt.Println(" ...")
			start := time.Now()
			if err := browser.Install(browser.InstallOptions{
				DriverDirectory: driverDir,
				Browsers:        list,
				OnlyShell:       onlyShell,
				WithDeps:        withDeps,
			}); err != nil {
				fmt.Fprintf(os.Stderr, "FAIL browser-install: %v\n", err)
				exitCode = 1
				return nil
			}
			fmt.Printf("installed in %s\n", time.Since(start).Round(time.Second))
			fmt.Println("next: librarry browser-check")
			return nil
		},
	}
	cmd.Flags().StringVar(&driverDir, "driver-dir", "", "Playwright driver directory (default: $PLAYWRIGHT_DRIVER_PATH)")
	cmd.Flags().StringVar(&browsers, "browsers", "chromium", "comma-separated Playwright browsers to install")
	cmd.Flags().BoolVar(&onlyShell, "only-shell", false, "install only chromium-headless-shell (smaller; headed mode unavailable)")
	cmd.Flags().BoolVar(&withDeps, "with-deps", false, "also install OS packages with apt-get (needs root)")
	root.AddCommand(cmd)
}
