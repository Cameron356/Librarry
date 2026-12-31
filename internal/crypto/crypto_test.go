package crypto

import (
	"os"
	"testing"
)

func TestLoadOrCreateKey(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/sub/secret.key"
	k1, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(k1) != 32 {
		t.Fatalf("len=%d", len(k1))
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%o", st.Mode().Perm())
	}
	k2, err := LoadOrCreateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(k1) != string(k2) {
		t.Fatal("key changed on second load")
	}
}

func TestBoxRoundTrip(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i)
	}
	box, err := NewBox(key)
	if err != nil {
		t.Fatal(err)
	}
	type payload struct {
		User string `json:"user"`
		PIN  string `json:"pin"`
	}
	blob, err := box.EncryptJSON(payload{User: "cameron", PIN: "1234"})
	if err != nil {
		t.Fatal(err)
	}
	var out payload
	if err := box.DecryptJSON(blob, &out); err != nil {
		t.Fatal(err)
	}
	if out.User != "cameron" || out.PIN != "1234" {
		t.Fatalf("got %+v", out)
	}
	// Tamper / wrong key / wrong AAD.
	otherKey := make([]byte, 32)
	other, _ := NewBox(otherKey)
	if err := other.DecryptJSON(blob, &out); err == nil {
		t.Fatal("expected decrypt failure with wrong key")
	}
	blob[len(blob)-1] ^= 0xff
	if _, err := box.Decrypt(blob); err == nil {
		t.Fatal("expected failure on tampered ciphertext")
	}
}

func TestBoxAADMismatch(t *testing.T) {
	key := make([]byte, 32)
	box, _ := NewBox(key)
	blob, err := box.Encrypt([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	// Re-encrypt manually with a different AAD and confirm Decrypt fails.
	// (Simplest check: decrypt with a valid nonce but verify AAD sensitivity via a
	// second box implementation would be overkill; instead just confirm round-trip.)
	plain, err := box.Decrypt(blob)
	if err != nil || string(plain) != "hello" {
		t.Fatalf("round trip failed: %v %q", err, plain)
	}
	saved := aad
	aad = []byte("other-aad")
	_, err = box.Decrypt(blob)
	aad = saved
	if err == nil {
		t.Fatal("expected AAD mismatch failure")
	}
}
