package hermes_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/hermes"
)

func TestParseJobsAndFind(t *testing.T) {
	listing := "\n╭──╮\n" +
		"  0abcdef12345 [active]\n" +
		"    Name:      Daily homelab health check\n" +
		"    Schedule:  0 8 * * *\n" +
		"  1234567890ab [paused]\n" +
		"    Name:      Book-acquire series watch\n"
	jobs := hermes.ParseJobs(listing)
	if len(jobs) != 2 {
		t.Fatalf("jobs=%v", jobs)
	}
	if jobs[0].ID != "0abcdef12345" {
		t.Fatalf("id=%q", jobs[0].ID)
	}
	j := hermes.FindJob(jobs, hermes.JobName)
	if j == nil || j.ID != "1234567890ab" {
		t.Fatalf("find_job=%v", j)
	}
}

func TestBuildPromptContainsCommands(t *testing.T) {
	p := hermes.BuildWatchPrompt("/tmp/x/book-acquire.toml", "/tmp/repo")
	for _, s := range []string{"watch list", "watch scan --json", "run --no-zlib", "/tmp/x/book-acquire.toml", "/tmp/repo"} {
		if !strings.Contains(p, s) {
			t.Fatalf("prompt missing %q", s)
		}
	}
}

func TestDefaultModelReadsConfig(t *testing.T) {
	td := t.TempDir()
	os.WriteFile(filepath.Join(td, "config.yaml"), []byte("model:\n  default: deepseek-flash\n  provider: deepseek\n"), 0o644)
	prov, model := hermes.DefaultModel(td)
	if prov == nil || *prov != "deepseek" {
		t.Fatalf("provider=%v", prov)
	}
	if model == nil || *model != "deepseek-flash" {
		t.Fatalf("model=%v", model)
	}
}

func TestDefaultModelMissingConfig(t *testing.T) {
	td := t.TempDir()
	prov, model := hermes.DefaultModel(td)
	if prov != nil || model != nil {
		t.Fatalf("expected nil,nil got %v,%v", prov, model)
	}
}

func TestPeakNoteOnlyForDeepSeek(t *testing.T) {
	if note := hermes.PeakNote("0 9 1,15 * *", "openai"); note != nil {
		t.Fatalf("expected nil, got %q", *note)
	}
	note := hermes.PeakNote("0 9 1,15 * *", "deepseek")
	if note == nil {
		t.Fatal("expected note")
	}
	if !strings.Contains(*note, "UTC") || !(strings.HasPrefix(*note, "OK") || strings.HasPrefix(*note, "WARN")) {
		t.Fatalf("bad note: %q", *note)
	}
}
