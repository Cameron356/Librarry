// Package remote is the thin SSH/SCP transport to the configured remote host.
package remote

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
)

type Result struct {
	Returncode int
	Stdout     string
	Stderr     string
}

func runExec(args []string, input *string, timeout int) (Result, error) {
	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	if input != nil {
		cmd.Stdin = strings.NewReader(*input)
	}
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	err := cmd.Run()
	res := Result{Stdout: out.String(), Stderr: errb.String()}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.Returncode = ee.ExitCode()
			return res, nil
		}
		return res, err
	}
	return res, nil
}

func requireSSH() (*config.Settings, error) {
	s := config.GetSettings()
	if s.Backend != "ssh" || s.SSHHost == "" {
		return nil, errors.New("ssh backend is not configured (set backend='ssh' and ssh.host)")
	}
	return s, nil
}

// SSHShell runs a shell command string on the remote host.
func SSHShell(command string, timeout int, check bool) (Result, error) {
	s, err := requireSSH()
	if err != nil {
		return Result{}, err
	}
	cmd := []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", s.SSHHost, command}
	res, err := runExec(cmd, nil, timeout)
	if err != nil {
		return res, err
	}
	if check && res.Returncode != 0 {
		return res, fmt.Errorf("ssh failed (%d): %s", res.Returncode, truncate(res.Stderr, 300))
	}
	return res, nil
}

var safeQuoteRe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func ShellQuote(a string) string {
	if a != "" && safeQuoteRe.MatchString(a) {
		return a
	}
	return "'" + strings.ReplaceAll(a, "'", `'"'"'`) + "'"
}

// SSHCmd runs argv on the remote host (quoted/joined like Python's ssh_cmd).
func SSHCmd(args []string, input *string, timeout int, check bool) (Result, error) {
	s, err := requireSSH()
	if err != nil {
		return Result{}, err
	}
	quoted := make([]string, len(args))
	for i, a := range args {
		quoted[i] = ShellQuote(a)
	}
	cmd := []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", s.SSHHost, strings.Join(quoted, " ")}
	res, err := runExec(cmd, input, timeout)
	if err != nil {
		return res, err
	}
	if check && res.Returncode != 0 {
		return res, fmt.Errorf("ssh failed (%d): %s", res.Returncode, truncate(res.Stderr, 300))
	}
	return res, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// RemotePython runs a Python snippet on the remote host with JSON args.
func RemotePython(code string, args map[string]any, timeout int) (map[string]any, error) {
	if args == nil {
		args = map[string]any{}
	}
	argJSON, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	payload := base64.StdEncoding.EncodeToString(argJSON)
	var w strings.Builder
	w.WriteString("import json, base64, traceback\n")
	w.WriteString("ARGS = json.loads(base64.b64decode('" + payload + "').decode('utf-8'))\n")
	w.WriteString("args = ARGS\n")
	w.WriteString("def _run():\n")
	lines := strings.Split(code, "\n")
	// Python's code.splitlines() drops a trailing newline and does not produce a
	// final empty line; mimic that to keep indentation identical.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	for _, line := range lines {
		w.WriteString("    " + line + "\n")
	}
	w.WriteString("try:\n")
	w.WriteString("    _result = _run()\n")
	w.WriteString("    print(json.dumps(_result if _result is not None else {'ok': True}, ensure_ascii=False))\n")
	w.WriteString("except Exception as exc:\n")
	w.WriteString("    print(json.dumps({'ok': False, 'error': str(exc)[:500],\n")
	w.WriteString("                      'trace': traceback.format_exc()[-800:]}, ensure_ascii=False))\n")
	wrapper := w.String()
	res, err := SSHCmd([]string{"python3", "-"}, &wrapper, timeout, false)
	if err != nil {
		return nil, err
	}
	out := strings.TrimSpace(res.Stdout)
	var outLines []string
	for _, ln := range strings.Split(out, "\n") {
		if strings.TrimSpace(ln) != "" {
			outLines = append(outLines, ln)
		}
	}
	if len(outLines) == 0 {
		return nil, fmt.Errorf("remote command failed (%d): %s", res.Returncode, truncate(res.Stderr, 300))
	}
	last := outLines[len(outLines)-1]
	var data any
	if err := json.Unmarshal([]byte(last), &data); err != nil {
		return nil, fmt.Errorf("remote returned non-JSON: %s", truncate(last, 200))
	}
	if m, ok := data.(map[string]any); ok {
		if okv, has := m["ok"]; has {
			if b, isb := okv.(bool); isb && !b {
				if errv, haserr := m["error"]; haserr && errv != nil {
					if es, isS := errv.(string); isS && es != "" {
						return nil, errors.New(es)
					}
				}
			}
		}
		return m, nil
	}
	return map[string]any{"value": data}, nil
}

// ScpTo copies a local file into remote_dir.
func ScpTo(localPath, remoteDir string, timeout int) error {
	s, err := requireSSH()
	if err != nil {
		return err
	}
	dest := fmt.Sprintf("%s:%s/", s.SSHHost, strings.TrimRight(remoteDir, "/"))
	res, err := runExec([]string{"scp", "-q", "-o", "BatchMode=yes", localPath, dest}, nil, timeout)
	if err != nil {
		return err
	}
	if res.Returncode != 0 {
		return fmt.Errorf("scp failed (%d): %s", res.Returncode, truncate(res.Stderr, 300))
	}
	return nil
}

// ScpFrom copies a remote file to local_path.
func ScpFrom(remotePath, localPath string, timeout int) error {
	s, err := requireSSH()
	if err != nil {
		return err
	}
	src := fmt.Sprintf("%s:%s", s.SSHHost, remotePath)
	res, err := runExec([]string{"scp", "-q", "-o", "BatchMode=yes", src, localPath}, nil, timeout)
	if err != nil {
		return err
	}
	if res.Returncode != 0 {
		return fmt.Errorf("scp failed (%d): %s", res.Returncode, truncate(res.Stderr, 300))
	}
	return nil
}
