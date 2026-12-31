// Package downloadclients implements the SABnzbd and qBittorrent clients used
// by the phase-4 grab/queue pipeline.
package downloadclients

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Cameron356/librarry/internal/crypto"
	"github.com/Cameron356/librarry/internal/store"
)

// AddRequest is the normalized request passed to a download client.
type AddRequest struct {
	Name     string
	URL      string
	Category string
	SavePath string
	Title    string
	Protocol string
	// InfoHash is optional: when known (torrent grabs) clients can use it to
	// return the download id without diffing their torrent list.
	InfoHash string
}

// Status is the normalized client state for one download.
type Status struct {
	ID            string
	State         string // queued|downloading|completed|failed|paused|unknown
	Name          string
	SavePath      string
	Message       string
	Category      string
	Progress      float64 // 0..100
	SizeBytes     float64
	SizeLeftBytes float64
}

// TestResult is the outcome of a download client connectivity test.
type TestResult struct {
	OK        bool           `json:"ok"`
	Message   string         `json:"message"`
	ElapsedMS int64          `json:"elapsed_ms"`
	Details   map[string]any `json:"details"`
}

// Client is the common download client interface.
type Client interface {
	Kind() string // sabnzbd | qbittorrent | builtin
	Name() string
	Protocol() string // nzb | torrent | http
	Test(ctx context.Context) TestResult
	Add(ctx context.Context, req AddRequest) (downloadID string, err error)
	Status(ctx context.Context, ids []string) (map[string]Status, error)
	Remove(ctx context.Context, id string, deleteFiles bool) error
}

// ErrNoClient is returned by For when no enabled client handles a protocol.
type ErrNoClient struct{ Protocol string }

func (e ErrNoClient) Error() string {
	return "no download client for " + e.Protocol
}

// PermanentError marks a failure that should not be retried (client rejected
// the request: 4xx, "Fails.", invalid payload, login rejection).
type PermanentError struct{ Err error }

func (e *PermanentError) Error() string { return e.Err.Error() }
func (e *PermanentError) Unwrap() error { return e.Err }

// Permanent wraps err as a permanent failure.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return &PermanentError{Err: err}
}

// IsPermanent reports whether err (or anything it wraps) is permanent.
func IsPermanent(err error) bool {
	var pe *PermanentError
	return errors.As(err, &pe)
}

func secretFrom(blob []byte, box *crypto.Box) string {
	if len(blob) == 0 || box == nil {
		return ""
	}
	plain, err := box.Decrypt(blob)
	if err != nil {
		return ""
	}
	var s string
	if json.Unmarshal(plain, &s) == nil {
		return s
	}
	return string(plain)
}

func extraMap(raw string) map[string]any {
	out := map[string]any{}
	if strings.TrimSpace(raw) != "" {
		_ = json.Unmarshal([]byte(raw), &out)
	}
	return out
}

func extraString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func extraInt(m map[string]any, key string) int {
	switch t := m[key].(type) {
	case float64:
		return int(t)
	case int:
		return t
	case string:
		var n int
		if _, err := fmt.Sscanf(strings.TrimSpace(t), "%d", &n); err == nil {
			return n
		}
	}
	return 0
}

// Build creates the client for a stored download client row. Secrets are
// decrypted here and never logged.
func Build(ctx context.Context, dc *store.DownloadClient, box *crypto.Box) (Client, error) {
	if dc == nil {
		return nil, errors.New("nil download client")
	}
	switch dc.Kind {
	case "sabnzbd":
		return newSABnzbd(dc, box), nil
	case "qbittorrent":
		return newQBittorrent(dc, box), nil
	case "builtin":
		return newBuiltin(dc), nil
	default:
		return nil, fmt.Errorf("unknown download client kind %q", dc.Kind)
	}
}

// For picks the enabled client whose protocol column matches, ordered by
// priority ASC, id ASC. No match returns ErrNoClient.
func For(ctx context.Context, db *store.DB, box *crypto.Box, protocol string) (Client, *store.DownloadClient, error) {
	rows, err := db.ListDownloadClients(ctx)
	if err != nil {
		return nil, nil, err
	}
	for i := range rows {
		row := rows[i]
		if !row.Enabled || !strings.EqualFold(row.Protocol, protocol) {
			continue
		}
		c, berr := Build(ctx, &row, box)
		if berr != nil {
			continue
		}
		return c, &row, nil
	}
	return nil, nil, &ErrNoClient{Protocol: protocol}
}

// ---- builtin (local library directory) ----

type builtinClient struct {
	dc  *store.DownloadClient
	dir string
}

func newBuiltin(dc *store.DownloadClient) *builtinClient {
	return &builtinClient{dc: dc, dir: extraString(extraMap(dc.Extra), "library_dir")}
}

func (b *builtinClient) Kind() string     { return "builtin" }
func (b *builtinClient) Name() string     { return b.dc.Name }
func (b *builtinClient) Protocol() string { return b.dc.Protocol }

func (b *builtinClient) Test(ctx context.Context) TestResult {
	start := time.Now()
	// The builtin client has no remote; report ok when a library dir is set or
	// let the API test its own configured library_dir.
	res := TestResult{OK: true, Message: "builtin ready", Details: map[string]any{}}
	res.ElapsedMS = time.Since(start).Milliseconds()
	return res
}

func (b *builtinClient) Add(ctx context.Context, req AddRequest) (string, error) {
	return "", Permanent(errors.New("builtin client does not accept remote adds"))
}

func (b *builtinClient) Status(ctx context.Context, ids []string) (map[string]Status, error) {
	out := map[string]Status{}
	for _, id := range ids {
		out[id] = Status{ID: id, State: "unknown"}
	}
	return out, nil
}

func (b *builtinClient) Remove(ctx context.Context, id string, deleteFiles bool) error {
	return nil
}
