package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runRoot(t *testing.T, stdin string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	exitCode = 0
	root := buildRoot()
	var out, errBuf bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errBuf)
	root.SetIn(strings.NewReader(stdin))
	root.SetArgs(args)
	err = root.Execute()
	t.Cleanup(func() { exitCode = 0 })
	return out.String(), errBuf.String(), err
}

func TestMCPHelp(t *testing.T) {
	out, _, err := runRoot(t, "", "mcp", "--help")
	if err != nil {
		t.Fatalf("mcp --help: %v", err)
	}
	for _, want := range []string{"mcp", "MCP", "--url", "--api-key", "LIBRARRY_URL", "LIBRARRY_API_KEY_FILE"} {
		if !strings.Contains(out, want) {
			t.Errorf("mcp --help output missing %q:\n%s", want, out)
		}
	}
}

func TestMCPStdioLoopEmitsOnlyJSONRPC(t *testing.T) {
	t.Setenv("LIBRARRY_URL", "")
	t.Setenv("LIBRARRY_API_KEY", "")
	t.Setenv("LIBRARRY_API_KEY_FILE", "")
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"cli-test","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	}, "\n") + "\n"
	out, stderrText, err := runRoot(t, input, "mcp")
	if err != nil {
		t.Fatalf("mcp: %v", err)
	}
	if exitCode != 0 {
		t.Fatalf("exitCode = %d, want 0 (stderr: %s)", exitCode, stderrText)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("stdout has %d lines, want 2:\n%s", len(lines), out)
	}
	for i, line := range lines {
		var resp map[string]any
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("stdout line %d is not pure JSON-RPC: %q (%v)", i, line, err)
		}
		if resp["jsonrpc"] != "2.0" {
			t.Errorf("line %d jsonrpc = %v", i, resp["jsonrpc"])
		}
		if id, _ := resp["id"].(float64); id != float64(i+1) {
			t.Errorf("line %d id = %v, want %d", i, resp["id"], i+1)
		}
		res, ok := resp["result"].(map[string]any)
		if !ok {
			t.Fatalf("line %d has no result: %v", i, resp)
		}
		if i == 0 {
			if res["protocolVersion"] != "2025-06-18" {
				t.Errorf("protocolVersion = %v", res["protocolVersion"])
			}
			info, _ := res["serverInfo"].(map[string]any)
			if info["name"] != "librarry" {
				t.Errorf("serverInfo.name = %v", info["name"])
			}
			if info["version"] != Version {
				t.Errorf("serverInfo.version = %v, want %v", info["version"], Version)
			}
		}
		if i == 1 {
			tools, ok := res["tools"].([]any)
			if !ok || len(tools) != 24 {
				t.Errorf("tools/list returned %v tools, want 24", len(tools))
			}
		}
	}
	// No API key was configured: the warning belongs on stderr, never stdout.
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "librarry mcp:") || strings.Contains(line, "warning: no API key") {
			t.Errorf("stdout polluted with diagnostics: %q", line)
		}
	}
	if !strings.Contains(stderrText, "no API key configured") {
		t.Errorf("expected a stderr warning about the missing API key; stderr=%q", stderrText)
	}
}

func TestMCPFlagsAndEnvReachTheAPI(t *testing.T) {
	var gotPath, gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":"0.2.0","counts":{"series":1}}`))
	}))
	defer srv.Close()

	t.Setenv("LIBRARRY_URL", srv.URL)
	t.Setenv("LIBRARRY_API_KEY", "env-key")
	t.Setenv("LIBRARRY_API_KEY_FILE", "")
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"system_status","arguments":{}}}`,
	}, "\n") + "\n"
	out, stderrText, err := runRoot(t, input, "mcp", "--api-key", "flag-key")
	if err != nil {
		t.Fatalf("mcp: %v", err)
	}
	if exitCode != 0 {
		t.Fatalf("exitCode = %d (stderr: %s)", exitCode, stderrText)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("stdout lines = %d, want 2:\n%s", len(lines), out)
	}
	var resp struct {
		ID     int `json:"id"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &resp); err != nil {
		t.Fatalf("tools/call line not JSON: %v", err)
	}
	if resp.Result.IsError {
		t.Fatalf("tool call failed: %+v", resp.Result)
	}
	if len(resp.Result.Content) != 1 || !strings.Contains(resp.Result.Content[0].Text, `"version":"0.2.0"`) {
		t.Errorf("tool text = %+v", resp.Result.Content)
	}
	if gotPath != "/api/v1/system/status" {
		t.Errorf("API path = %q, want /api/v1/system/status", gotPath)
	}
	if gotKey != "flag-key" {
		t.Errorf("x-api-key = %q, want flag-key (flag overrides env)", gotKey)
	}
}

func TestMCPMissingKeyFileFailsCleanly(t *testing.T) {
	t.Setenv("LIBRARRY_URL", "")
	t.Setenv("LIBRARRY_API_KEY", "")
	t.Setenv("LIBRARRY_API_KEY_FILE", filepath.Join(t.TempDir(), "nope"))
	out, stderrText, err := runRoot(t, "", "mcp")
	if err != nil {
		t.Fatalf("mcp: %v", err)
	}
	if exitCode != 1 {
		t.Errorf("exitCode = %d, want 1", exitCode)
	}
	if out != "" {
		t.Errorf("stdout should be empty on config failure, got %q", out)
	}
	if !strings.Contains(stderrText, "LIBRARRY_API_KEY_FILE") {
		t.Errorf("stderr = %q, want a LIBRARRY_API_KEY_FILE error", stderrText)
	}
}

func TestMCPKeyFileConfig(t *testing.T) {
	if os.Getenv("CI") == "1" {
		t.Skip("covered by internal/mcp key-file test")
	}
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "key")
	if err := os.WriteFile(keyPath, []byte("file-key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var gotKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotKey = r.Header.Get("x-api-key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok","version":"0.2.0"}`))
	}))
	defer srv.Close()
	t.Setenv("LIBRARRY_URL", srv.URL)
	t.Setenv("LIBRARRY_API_KEY", "")
	t.Setenv("LIBRARRY_API_KEY_FILE", keyPath)
	input := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"system_health","arguments":{}}}` + "\n"
	out, stderrText, err := runRoot(t, input, "mcp")
	if err != nil {
		t.Fatalf("mcp: %v", err)
	}
	if exitCode != 0 {
		t.Fatalf("exitCode = %d (stderr: %s)", exitCode, stderrText)
	}
	if gotKey != "file-key" {
		t.Errorf("x-api-key = %q, want file-key", gotKey)
	}
	if !strings.HasPrefix(out, `{"jsonrpc":"2.0"`) {
		t.Errorf("stdout = %q", out)
	}
}
