package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Cameron356/librarry/internal/crypto"
)

// LendingSession mirrors lending_sessions: the cached provider session for a
// credential (e.g. the Libby chip identity JWT). Identity is only ever stored
// encrypted; IdentityRaw is never serialised.
type LendingSession struct {
	CredentialID int64   `json:"credential_id"`
	Source       string  `json:"source"`
	Identity     string  `json:"-"`
	IdentityEnc  []byte  `json:"-"`
	Chip         string  `json:"chip"`
	CardID       string  `json:"card_id"`
	WebsiteID    *int64  `json:"website_id"`
	ILS          string  `json:"ils"`
	Extra        string  `json:"extra"`
	ExpiresAt    *string `json:"expires_at"`
	CreatedAt    string  `json:"-"`
	UpdatedAt    string  `json:"-"`
}

// GetSession returns the session row for a credential (ErrNotExist if absent).
func (d *DB) GetSession(ctx context.Context, credID int64) (*LendingSession, error) {
	var s LendingSession
	var wid sql.NullInt64
	var exp sql.NullString
	err := d.QueryRowContext(ctx,
		`SELECT credential_id, source, identity_enc, chip, card_id, website_id, ils, extra, expires_at,
		 created_at, updated_at FROM lending_sessions WHERE credential_id = ?`, credID).Scan(
		&s.CredentialID, &s.Source, &s.IdentityEnc, &s.Chip, &s.CardID, &wid, &s.ILS, &s.Extra,
		&exp, &s.CreatedAt, &s.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	s.WebsiteID = nip(wid)
	s.ExpiresAt = nsp(exp)
	if s.Extra == "" {
		s.Extra = "{}"
	}
	return &s, nil
}

// PutSession upserts the session row, encrypting Identity with box.
func (d *DB) PutSession(ctx context.Context, s *LendingSession, box *crypto.Box) error {
	if s.Extra == "" {
		s.Extra = "{}"
	}
	enc := s.IdentityEnc
	if s.Identity != "" && box != nil {
		plain, _ := json.Marshal(s.Identity)
		blob, err := box.Encrypt(plain)
		if err != nil {
			return err
		}
		enc = blob
	}
	now := Now()
	_, err := d.ExecContext(ctx,
		`INSERT INTO lending_sessions(credential_id, source, identity_enc, chip, card_id, website_id,
		 ils, extra, expires_at, created_at, updated_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(credential_id) DO UPDATE SET
		   source=excluded.source, identity_enc=excluded.identity_enc, chip=excluded.chip,
		   card_id=excluded.card_id, website_id=excluded.website_id, ils=excluded.ils,
		   extra=excluded.extra, expires_at=excluded.expires_at, updated_at=excluded.updated_at`,
		s.CredentialID, s.Source, enc, s.Chip, s.CardID, npAny(s.WebsiteID), s.ILS, s.Extra,
		spAny(s.ExpiresAt), now, now)
	if err != nil {
		return err
	}
	s.IdentityEnc = enc
	s.UpdatedAt = now
	if s.CreatedAt == "" {
		s.CreatedAt = now
	}
	return nil
}

// DeleteSession removes a credential's session.
func (d *DB) DeleteSession(ctx context.Context, credID int64) error {
	_, err := d.ExecContext(ctx, `DELETE FROM lending_sessions WHERE credential_id = ?`, credID)
	return err
}

// SessionIdentity decrypts the identity blob.
func SessionIdentity(s *LendingSession, box *crypto.Box) string {
	if s == nil || len(s.IdentityEnc) == 0 || box == nil {
		return ""
	}
	plain, err := box.Decrypt(s.IdentityEnc)
	if err != nil {
		return ""
	}
	var str string
	if json.Unmarshal(plain, &str) == nil {
		return str
	}
	return string(plain)
}

var _ = time.Now
