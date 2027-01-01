package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/doctor"
)

func TestStarterConfigHasNoHouseSpecifics(t *testing.T) {
	banned := []string{"/home/user", "/mnt/data", "arrhost", "SECRETTOKEN", "hermes"}
	for _, bad := range banned {
		if strings.Contains(config.StarterConfig, bad) {
			t.Fatalf("%s found in starter config", bad)
		}
	}
	td := t.TempDir()
	p := filepath.Join(td, "book-acquire.toml")
	if err := os.WriteFile(p, []byte(config.StarterConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := config.Load(&p, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Backend != "local" {
		t.Fatalf("backend=%q", s.Backend)
	}
	if s.ZlibEnabled {
		t.Fatal("zlib should be disabled")
	}
	if !strings.HasSuffix(s.LibraryDir, "Books") {
		t.Fatalf("library_dir=%q", s.LibraryDir)
	}
}

func TestEnvOverrides(t *testing.T) {
	td := t.TempDir()
	cfg := filepath.Join(td, "c.toml")
	os.WriteFile(cfg, []byte("[general]\nbackend=\"local\"\n"), 0o644)
	t.Setenv("BOOK_ACQUIRE_HOME", filepath.Join(td, "state"))
	t.Setenv("BOOK_ACQUIRE_BACKEND", "ssh")
	t.Setenv("BOOK_ACQUIRE_SSH_HOST", "myhost")
	t.Setenv("BOOK_ACQUIRE_LIBGEN_BASE", "https://example.invalid")
	s, err := config.Load(&cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if s.Backend != "ssh" || s.SSHHost != "myhost" || s.LibgenBase != "https://example.invalid" {
		t.Fatalf("unexpected settings: %+v", s)
	}
	if s.Home != filepath.Join(td, "state") {
		t.Fatalf("home=%q", s.Home)
	}
}

func TestDoctorLocalPasses(t *testing.T) {
	td := t.TempDir()
	cfg := filepath.Join(td, "book-acquire.toml")
	content := "[general]\nbackend=\"local\"\nhome=\"" + filepath.Join(td, "state") +
		"\"\nlibrary_dir=\"" + filepath.Join(td, "lib") + "\"\n"
	os.WriteFile(cfg, []byte(content), 0o644)
	s, err := config.Load(&cfg, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	checks := doctor.RunDoctor(s, false)
	for _, c := range checks {
		if c.Level == "FAIL" {
			t.Fatalf("FAIL check: %v", c)
		}
	}
}

func TestRepoHasNoHousePathsInGo(t *testing.T) {
	root := filepath.Join("..", "..")
	banned := []string{"/home/user", "alice", "/mnt/data", "arrhost", "SECRETTOKEN"}
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			if info.Name() == ".git" || info.Name() == "librarry" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, rerr := os.ReadFile(p)
		if rerr != nil {
			return nil
		}
		txt := string(b)
		for _, bad := range banned {
			if strings.Contains(txt, bad) {
				t.Errorf("%s found in %s", bad, p)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
