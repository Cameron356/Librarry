// Package auth implements local accounts, sessions, API keys and middleware.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/scrypt"
)

const (
	scryptN        = 32768
	scryptR        = 8
	scryptP        = 1
	scryptLen      = 32
	MinPasswordLen = 10
)

var ErrBadHash = errors.New("invalid password hash format")

// HashPassword produces "scrypt$32768$8$1$<salt-b64>$<hash-b64>".
func HashPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	dk, err := scrypt.Key([]byte(password), salt, scryptN, scryptR, scryptP, scryptLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("scrypt$%d$%d$%d$%s$%s",
		scryptN, scryptR, scryptP,
		base64.StdEncoding.EncodeToString(salt),
		base64.StdEncoding.EncodeToString(dk)), nil
}

// VerifyPassword checks a password against a stored hash in constant time.
func VerifyPassword(hash, password string) (bool, error) {
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[0] != "scrypt" {
		return false, ErrBadHash
	}
	n, err1 := strconv.Atoi(parts[1])
	r, err2 := strconv.Atoi(parts[2])
	p, err3 := strconv.Atoi(parts[3])
	if err1 != nil || err2 != nil || err3 != nil {
		return false, ErrBadHash
	}
	salt, err := base64.StdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, ErrBadHash
	}
	want, err := base64.StdEncoding.DecodeString(parts[5])
	if err != nil {
		return false, ErrBadHash
	}
	got, err := scrypt.Key([]byte(password), salt, n, r, p, len(want))
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// CheckPasswordPolicy enforces the minimum password length.
func CheckPasswordPolicy(pw string) error {
	if len(pw) < MinPasswordLen {
		return fmt.Errorf("password must be at least %d characters", MinPasswordLen)
	}
	return nil
}

// SHA256Hex returns the lowercase hex sha256 of s.
func SHA256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// RandomToken returns base64url(n random bytes) with no padding.
func RandomToken(nbytes int) (string, error) {
	b := make([]byte, nbytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// RandomHex returns hex(n random bytes).
func RandomHex(nbytes int) (string, error) {
	b := make([]byte, nbytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// RandomPassword returns a 24-char URL-safe password.
func RandomPassword() (string, error) { return RandomToken(24) }

// NewAPIKey generates a key "lr_"+base64url(24 bytes) = 35 chars, its prefix and hash.
func NewAPIKey() (key, prefix, hash string, err error) {
	tok, err := RandomToken(24)
	if err != nil {
		return "", "", "", err
	}
	key = "lr_" + tok
	prefix = key[:8]
	hash = SHA256Hex(key)
	return key, prefix, hash, nil
}

// NewSessionToken returns (token, sha256 hex hash, 16-byte hex id).
func NewSessionToken() (token, hash, id string, err error) {
	tok, err := RandomToken(32)
	if err != nil {
		return "", "", "", err
	}
	sid, err := RandomHex(16)
	if err != nil {
		return "", "", "", err
	}
	return tok, SHA256Hex(tok), sid, nil
}

// ConstantTimeEqual compares two strings in constant time.
func ConstantTimeEqual(a, b string) bool {
	ha := sha256.Sum256([]byte(a))
	hb := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}
