package auth

import (
	"testing"
	"time"
)

func TestScryptRoundTrip(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if len(h) < 20 || h[:7] != "scrypt$" {
		t.Fatalf("bad format: %s", h)
	}
	ok, err := VerifyPassword(h, "correct horse battery")
	if err != nil || !ok {
		t.Fatalf("verify failed: %v %v", ok, err)
	}
	ok, err = VerifyPassword(h, "wrong password")
	if err != nil || ok {
		t.Fatalf("expected mismatch: %v %v", ok, err)
	}
	if _, err := VerifyPassword("garbage", "x"); err == nil {
		t.Fatal("expected bad hash error")
	}
	if err := CheckPasswordPolicy("short"); err == nil {
		t.Fatal("expected policy error")
	}
}

func TestAPIKeyFormatAndHash(t *testing.T) {
	key, prefix, hash, err := NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	if len(key) != 35 || key[:3] != "lr_" {
		t.Fatalf("key=%q len=%d", key, len(key))
	}
	if prefix != key[:8] {
		t.Fatalf("prefix=%q want %q", prefix, key[:8])
	}
	if hash != SHA256Hex(key) {
		t.Fatal("hash mismatch")
	}
}

func TestSessionToken(t *testing.T) {
	tok, hash, id, err := NewSessionToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(id) != 32 {
		t.Fatalf("id=%q", id)
	}
	if hash != SHA256Hex(tok) {
		t.Fatal("hash mismatch")
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(1000, 0)
	l := NewLimiter(5, 5*time.Minute)
	l.SetClock(func() time.Time { return now })
	for i := 0; i < 5; i++ {
		if ok, _ := l.Allow("u"); !ok {
			t.Fatalf("attempt %d unexpectedly blocked", i)
		}
		l.Record("u")
	}
	ok, retry := l.Allow("u")
	if ok || retry <= 0 {
		t.Fatalf("expected blocked with retry, got ok=%v retry=%d", ok, retry)
	}
	now = now.Add(6 * time.Minute)
	if ok, _ := l.Allow("u"); !ok {
		t.Fatal("expected allowed after window")
	}
}
