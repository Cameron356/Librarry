package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

var aad = []byte("librarry-v1")

// Box encrypts/decrypts small secrets with AES-256-GCM.
// Ciphertext layout: nonce(12) || ciphertext || tag(16).
type Box struct {
	key []byte
}

func NewBox(key []byte) (*Box, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("secret key must be %d bytes", KeySize)
	}
	k := make([]byte, KeySize)
	copy(k, key)
	return &Box{key: k}, nil
}

func (b *Box) Encrypt(plain []byte) ([]byte, error) {
	if b == nil {
		return nil, errors.New("crypto: nil box")
	}
	block, err := aes.NewCipher(b.key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	ct := gcm.Seal(nil, nonce, plain, aad)
	out := make([]byte, 0, len(nonce)+len(ct))
	out = append(out, nonce...)
	out = append(out, ct...)
	return out, nil
}

func (b *Box) Decrypt(blob []byte) ([]byte, error) {
	if b == nil {
		return nil, errors.New("crypto: nil box")
	}
	block, err := aes.NewCipher(b.key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	ns := gcm.NonceSize()
	if len(blob) < ns+gcm.Overhead() {
		return nil, ErrDecrypt
	}
	plain, err := gcm.Open(nil, blob[:ns], blob[ns:], aad)
	if err != nil {
		return nil, ErrDecrypt
	}
	return plain, nil
}

// EncryptJSON marshals v and encrypts it.
func (b *Box) EncryptJSON(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return b.Encrypt(raw)
}

// DecryptJSON decrypts blob and unmarshals it into dst.
func (b *Box) DecryptJSON(blob []byte, dst any) error {
	plain, err := b.Decrypt(blob)
	if err != nil {
		return err
	}
	return json.Unmarshal(plain, dst)
}
