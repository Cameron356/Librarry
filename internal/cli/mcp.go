package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/Cameron356/librarry/internal/apiclient"
	"github.com/Cameron356/librarry/internal/health"
	"github.com/Cameron356/librarry/internal/mcp"
)

func addMCPCommands(root *cobra.Command) {
	var urlFlag, apiKeyFlag string
	var verbose bool
	cmd := &cobra.Command{
		Use:   "mcp",
		Short: "run the Model Context Protocol (MCP) server on stdio for AI agents",
		Long: "Run Librarry's MCP server over stdio so AI agents (Hermes, Claude, …) can drive\n" +
			"Librarry with native tools instead of shelling out to curl.\n\n" +
			"Protocol: JSON-RPC 2.0, one message per line on stdin/stdout (MCP stdio transport).\n" +
			"stdout carries JSON-RPC only; diagnostics go to stderr.\n\n" +
			"Configuration (environment or flags):\n" +
			"  LIBRARRY_URL           Librarry base URL (default http://127.0.0.1:8787)\n" +
			"  LIBRARRY_API_KEY       API key sent as x-api-key\n" +
			"  LIBRARRY_API_KEY_FILE  file containing the API key (used when LIBRARRY_API_KEY is unset)\n\n" +
			"Example MCP client entry:\n" +
			"  command: librarry\n" +
			"  args: [\"mcp\"]\n" +
			"  env: { LIBRARRY_URL: \"http://127.0.0.1:8787\", LIBRARRY_API_KEY_FILE: \"~/.librarry-api-key\" }\n\n" +
			"Inside Docker: docker exec -i -e LIBRARRY_API_KEY=... librarry librarry mcp\n" +
			"Full tool list and client setup: docs/MCP.md.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseURL, apiKey, err := apiclient.ConfigFromEnv(urlFlag, apiKeyFlag)
			if err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "ERROR: %v\n", err)
				exitCode = 1
				return nil
			}
			level := slog.LevelInfo
			if !verbose {
				level = slog.LevelWarn
			}
			log := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: level}))
			if apiKey == "" {
				fmt.Fprintln(cmd.ErrOrStderr(),
					"librarry mcp: warning: no API key configured (set LIBRARRY_API_KEY or LIBRARRY_API_KEY_FILE); "+
						"only public endpoints such as system_health will work")
			}
			srv := mcp.NewServer(mcp.Options{
				Client:  apiclient.New(baseURL, apiKey),
				Version: health.Version,
				Log:     log,
			})
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if err := srv.Serve(ctx, cmd.InOrStdin(), cmd.OutOrStdout()); err != nil && !errors.Is(err, io.EOF) {
				fmt.Fprintf(cmd.ErrOrStderr(), "ERROR: mcp server: %v\n", err)
				exitCode = 1
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&urlFlag, "url", "", "Librarry base URL (default $LIBRARRY_URL or http://127.0.0.1:8787)")
	cmd.Flags().StringVar(&apiKeyFlag, "api-key", "", "Librarry API key (default $LIBRARRY_API_KEY or $LIBRARRY_API_KEY_FILE)")
	cmd.Flags().BoolVar(&verbose, "verbose", false, "log per-request diagnostics to stderr")
	root.AddCommand(cmd)
}
