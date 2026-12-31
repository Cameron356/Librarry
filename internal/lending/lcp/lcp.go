// Package lcp decrypts LCP-encrypted epubs (Internet Archive loans) by
// running the unlock command template (lending.lcp_cmd). The passphrase is
// passed only as the LCP_PASSPHRASE environment variable, never in argv, logs
// or the DB.
package lcp

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/remote"
)

// DefaultCommand is the default lending.lcp_cmd template.
const DefaultCommand = `python3 /opt/docker/books-dedrm/lcp/unlock_epub.py {epub} -p "$LCP_PASSPHRASE" -l {license} -o {out}`

// Unlocker implements lending.LCPUnlocker.
type Unlocker struct {
	Command string
	Timeout time.Duration
	// SSH forces the remote path (defaults to config backend == ssh).
	SSH   *bool
	Cfg   *config.Settings
	Local bool
}

// New builds an Unlocker from config.
func New(cfg *config.Settings, command string) *Unlocker {
	if strings.TrimSpace(command) == "" {
		command = DefaultCommand
	}
	return &Unlocker{Command: command, Timeout: 120 * time.Second, Cfg: cfg}
}

func (u *Unlocker) useSSH() bool {
	if u.SSH != nil {
		return *u.SSH
	}
	cfg := u.Cfg
	if cfg == nil {
		cfg = config.GetSettings()
	}
	return cfg != nil && strings.EqualFold(cfg.Backend, "ssh")
}

// Unlock decrypts epubPath into outPath using the LCPL licence bytes.
func (u *Unlocker) Unlock(ctx context.Context, epubPath string, license []byte, passphrase string, outPath string) error {
	if passphrase == "" {
		return fmt.Errorf("lcp: empty passphrase")
	}
	licPath := filepath.Join(filepath.Dir(epubPath), "license.lcpl")
	if err := os.WriteFile(licPath, license, 0o600); err != nil {
		return fmt.Errorf("lcp: write license: %w", err)
	}
	if u.useSSH() {
		return u.unlockRemote(epubPath, licPath, passphrase, outPath)
	}
	return u.unlockLocal(ctx, epubPath, licPath, passphrase, outPath)
}

func (u *Unlocker) shellQuote(s string) string { return remote.ShellQuote(s) }

func (u *Unlocker) unlockLocal(ctx context.Context, epub, lic, passphrase, out string) error {
	cmdStr := u.Command
	cmdStr = strings.ReplaceAll(cmdStr, "{epub}", remote.ShellQuote(epub))
	cmdStr = strings.ReplaceAll(cmdStr, "{license}", remote.ShellQuote(lic))
	cmdStr = strings.ReplaceAll(cmdStr, "{out}", remote.ShellQuote(out))
	timeout := u.Timeout
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, "sh", "-c", cmdStr)
	cmd.Env = append(os.Environ(), "LCP_PASSPHRASE="+passphrase)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("lcp unlock failed: %v: %s", err, scrubPass(string(output), passphrase))
	}
	if st, serr := os.Stat(out); serr != nil || st.Size() == 0 {
		return fmt.Errorf("lcp unlock produced no output")
	}
	return nil
}

func (u *Unlocker) unlockRemote(epub, lic, passphrase, out string) error {
	dir := fmt.Sprintf("/tmp/librarry-lcp-%d", time.Now().UnixNano())
	if _, err := remote.SSHShell("mkdir -p "+remote.ShellQuote(dir)+" && chmod 700 "+remote.ShellQuote(dir), 30, true); err != nil {
		return fmt.Errorf("lcp: remote mkdir: %w", err)
	}
	defer func() { _, _ = remote.SSHShell("rm -rf "+remote.ShellQuote(dir), 20, false) }()
	base := filepath.Base(epub)
	licBase := filepath.Base(lic)
	outBase := filepath.Base(out)
	if err := remote.ScpTo(epub, dir, 120); err != nil {
		return fmt.Errorf("lcp: upload epub: %w", err)
	}
	if err := remote.ScpTo(lic, dir, 60); err != nil {
		return fmt.Errorf("lcp: upload license: %w", err)
	}
	re := dir + "/" + base
	rl := dir + "/" + licBase
	ro := dir + "/" + outBase
	cmdStr := u.Command
	cmdStr = strings.ReplaceAll(cmdStr, "{epub}", remote.ShellQuote(re))
	cmdStr = strings.ReplaceAll(cmdStr, "{license}", remote.ShellQuote(rl))
	cmdStr = strings.ReplaceAll(cmdStr, "{out}", remote.ShellQuote(ro))
	full := "cd " + remote.ShellQuote(dir) + " && env LCP_PASSPHRASE=" + remote.ShellQuote(passphrase) + " " + cmdStr
	res, err := remote.SSHShell(full, 120, false)
	if err != nil {
		return fmt.Errorf("lcp: remote unlock: %w", err)
	}
	if res.Returncode != 0 {
		return fmt.Errorf("lcp: remote unlock rc=%d: %s", res.Returncode, scrubPass(res.Stderr, passphrase))
	}
	if err := remote.ScpFrom(ro, out, 120); err != nil {
		return fmt.Errorf("lcp: download output: %w", err)
	}
	if st, serr := os.Stat(out); serr != nil || st.Size() == 0 {
		return fmt.Errorf("lcp: remote unlock produced no output")
	}
	return nil
}

func scrubPass(s, pass string) string {
	if pass == "" {
		return s
	}
	return strings.ReplaceAll(s, pass, "••••")
}
