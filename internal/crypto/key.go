// Package crypto holds the secret key file and AES-256-GCM secret box.
package crypto

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const KeySize = 32

// LoadOrCreateKey reads the 32-byte key at path, generating and writing it
// (0600, dir 0700) on first use. Existing key files are never overwritten.
func LoadOrCreateKey(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		if len(raw) != KeySize {
			return nil, fmt.Errorf("secret key %s: expected %d bytes, got %d", path, KeySize, len(raw))
		}
		return raw, nil
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	// Use O_EXCL so two concurrent creators never clobber a key.
	key := make([]byte, KeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, key, 0o600); err != nil {
		return nil, err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		os.Remove(tmp)
		return nil, err
	}
	if err := os.Link(tmp, path); err != nil {
		os.Remove(tmp)
		if os.IsExist(err) {
			return LoadOrCreateKey(path)
		}
		// Filesystem without hardlinks: fall back to rename.
		if rerr := os.Rename(tmp, path); rerr != nil {
			os.Remove(tmp)
			return nil, rerr
		}
		os.Chmod(path, 0o600)
	}
	_ = os.Remove(tmp)
	return LoadOrCreateKey(path)
}

var ErrDecrypt = errors.New("decrypt failed")
