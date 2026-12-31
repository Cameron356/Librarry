package acsm

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Cameron356/librarry/internal/lending"
)

func TestDirModeCopiesArtifact(t *testing.T) {
	dir := t.TempDir()
	work := filepath.Join(dir, "work")
	_ = os.MkdirAll(work, 0o700)
	src := filepath.Join(work, "The Book - Chuck Dixon.acsm")
	if err := os.WriteFile(src, []byte("ACSM-BYTES"), 0o600); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(dir, "acsm-out")
	f := New(&lending.Env{}, ModeDir, outDir, "")
	res, err := f.Fulfill(context.Background(), &lending.ACSMRequest{
		Title: "The Book", Author: "Chuck Dixon", Path: src, Filename: "The Book - Chuck Dixon.acsm",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != "pending" {
		t.Fatalf("status=%s", res.Status)
	}
	want := filepath.Join(outDir, "The Book - Chuck Dixon.acsm")
	data, err := os.ReadFile(want)
	if err != nil || string(data) != "ACSM-BYTES" {
		t.Fatalf("copied acsm=%q err=%v", data, err)
	}
}

func TestDisabledModeKeepsPath(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.acsm")
	_ = os.WriteFile(src, []byte("x"), 0o600)
	f := New(&lending.Env{}, ModeDisabled, "", "")
	res, err := f.Fulfill(context.Background(), &lending.ACSMRequest{Path: src}, nil)
	if err != nil || res.Status != "disabled" || res.Path != src {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestInboxModeUsesIngest(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a.acsm")
	_ = os.WriteFile(src, []byte("x"), 0o600)
	env := &lending.Env{}
	called := false
	env.Ingest = func(item map[string]any, localFile string, state map[string]any, log func(string)) (map[string]any, error) {
		called = true
		if item["ext"] != "acsm" || item["title"] != "The Book" {
			t.Errorf("ingest item=%v", item)
		}
		return map[string]any{"library_path": "/library/The Book.epub"}, nil
	}
	f := New(env, ModeInbox, "", "")
	res, err := f.Fulfill(context.Background(), &lending.ACSMRequest{Title: "The Book", Author: "Chuck Dixon", Path: src}, nil)
	if err != nil || !called || res.Status != "imported" || res.Path != "/library/The Book.epub" {
		t.Fatalf("res=%+v err=%v called=%v", res, err, called)
	}
}
