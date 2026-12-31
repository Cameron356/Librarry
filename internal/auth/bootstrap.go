package auth

import (
	"context"
	"fmt"
	"os"
	"strings"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/store"
)

// BootstrapResult describes what EnsureAdmin did.
type BootstrapResult struct {
	Action    string // "created" | "existing"
	Username  string
	Generated string // non-empty when a random password was printed once
}

// ReadPasswordFile reads and trims a password file.
func ReadPasswordFile(path string) (string, error) {
	raw, err := os.ReadFile(config.ExpandUser(path))
	if err != nil {
		return "", err
	}
	pw := strings.TrimRight(string(raw), "\r\n")
	if pw == "" {
		return "", fmt.Errorf("password file %s is empty", path)
	}
	return pw, nil
}

// EnsureAdmin creates the first admin user when the users table is empty.
// Password precedence: overrideFile > cfg.Auth.AdminPasswordFile > LIBRARRY_ADMIN_PASSWORD > random.
func EnsureAdmin(ctx context.Context, d *store.DB, cfg *config.Settings, overrideFile string) (*BootstrapResult, error) {
	n, err := d.CountUsers(ctx)
	if err != nil {
		return nil, err
	}
	if n > 0 {
		return &BootstrapResult{Action: "existing", Username: cfg.Auth.AdminUsername}, nil
	}
	username := cfg.Auth.AdminUsername
	if username == "" {
		username = "admin"
	}
	var pw string
	generated := ""
	file := overrideFile
	if file == "" {
		file = cfg.Auth.AdminPasswordFile
	}
	if file != "" {
		p, err := ReadPasswordFile(file)
		if err != nil {
			return nil, fmt.Errorf("admin password file: %w", err)
		}
		pw = p
	} else if env := os.Getenv("LIBRARRY_ADMIN_PASSWORD"); env != "" {
		pw = env
	} else {
		p, err := RandomPassword()
		if err != nil {
			return nil, err
		}
		pw = p
		generated = p
	}
	hash, err := HashPassword(pw)
	if err != nil {
		return nil, err
	}
	u := &store.User{Username: username, Email: "", PasswordHash: hash, Role: "admin", AuthSource: "local"}
	if err := d.CreateUser(ctx, u); err != nil {
		return nil, err
	}
	return &BootstrapResult{Action: "created", Username: username, Generated: generated}, nil
}
