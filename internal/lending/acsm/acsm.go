// Package acsm implements the ACSM fulfilment contract selected by
// loans.acsm_mode: inbox (ssh ingest pipeline), dir (local copy), helper
// (HTTP helper) or disabled (keep artifact path only).
package acsm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/Cameron356/librarry/internal/lending"
)

// Mode values for loans.acsm_mode.
const (
	ModeInbox    = "inbox"
	ModeDir      = "dir"
	ModeHelper   = "helper"
	ModeDisabled = "disabled"
)

// Fulfiller implements lending.ACSMFulfiller.
type Fulfiller struct {
	Env       *lending.Env
	Mode      string
	LocalDir  string
	HelperURL string
}

// New builds a Fulfiller for the configured mode.
func New(env *lending.Env, mode, localDir, helperURL string) *Fulfiller {
	if mode == "" {
		mode = ModeInbox
	}
	return &Fulfiller{Env: env, Mode: strings.ToLower(strings.TrimSpace(mode)), LocalDir: localDir, HelperURL: helperURL}
}

// Fulfill dispatches to the configured mode.
func (f *Fulfiller) Fulfill(ctx context.Context, req *lending.ACSMRequest, log func(string)) (*lending.ACSMResult, error) {
	if log == nil {
		log = func(string) {}
	}
	raw, err := os.ReadFile(req.Path)
	if err != nil {
		return nil, fmt.Errorf("read acsm: %w", err)
	}
	switch f.Mode {
	case ModeDisabled:
		return &lending.ACSMResult{Status: "disabled", Path: req.Path}, nil
	case ModeDir:
		dir := f.LocalDir
		if dir == "" {
			return nil, errors.New("loans.acsm_local_dir is not configured")
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		name := req.Filename
		if name == "" {
			name = filepath.Base(req.Path)
		}
		dst := filepath.Join(dir, name)
		if err := os.WriteFile(dst, raw, 0o600); err != nil {
			return nil, err
		}
		return &lending.ACSMResult{Status: "pending", Path: dst}, nil
	case ModeHelper:
		if f.HelperURL == "" {
			return nil, errors.New("loans.acsm_helper_url is not configured")
		}
		name := req.Filename
		if name == "" {
			name = filepath.Base(req.Path)
		}
		url := strings.TrimRight(f.HelperURL, "/") + "/fulfill"
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		part, err := mw.CreateFormFile("acsm", name)
		if err != nil {
			return nil, err
		}
		if _, err := part.Write(raw); err != nil {
			return nil, err
		}
		if err := mw.Close(); err != nil {
			return nil, err
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, &body)
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", mw.FormDataContentType())
		client := f.client()
		resp, err := client.Do(httpReq)
		if err != nil {
			return nil, fmt.Errorf("acsm helper: %w", err)
		}
		defer resp.Body.Close()
		out, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("acsm helper HTTP %d", resp.StatusCode)
		}
		outPath := req.Path + ".epub"
		if err := os.WriteFile(outPath, out, 0o600); err != nil {
			return nil, err
		}
		return &lending.ACSMResult{Status: "imported", Path: outPath}, nil
	case ModeInbox:
		if f.Env == nil || f.Env.Ingest == nil {
			return nil, errors.New("ingest pipeline not configured for acsm inbox mode")
		}
		item := map[string]any{
			"title":  req.Title,
			"author": req.Author,
			"series": req.Series,
			"num":    req.Num,
			"ext":    "acsm",
		}
		name := req.Filename
		if name == "" {
			name = lending.ACSMFileName(req.Title, req.Author)
		}
		log(fmt.Sprintf("acsm inbox ingest %s", name))
		res, err := f.Env.Ingest(item, req.Path, map[string]any{"ext": "acsm"}, log)
		if err != nil {
			return nil, err
		}
		path := ""
		if res != nil {
			if s, ok := res["library_path"].(string); ok {
				path = s
			}
		}
		if path == "" {
			// The watcher fulfils asynchronously; treat as pending.
			return &lending.ACSMResult{Status: "pending", Path: req.Path}, nil
		}
		return &lending.ACSMResult{Status: "imported", Path: path}, nil
	default:
		return nil, fmt.Errorf("unknown loans.acsm_mode %q", f.Mode)
	}
}

func (f *Fulfiller) client() *http.Client {
	if f.Env != nil {
		return f.Env.Client()
	}
	return &http.Client{}
}
