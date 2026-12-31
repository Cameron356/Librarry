package report_test

import (
	"strings"
	"testing"

	"github.com/Cameron356/librarry/internal/queue"
	"github.com/Cameron356/librarry/internal/report"
)

func TestMissingReportReasons(t *testing.T) {
	q := []queue.Item{
		{"series": "S", "num": "1", "title": "Found", "author": "A B"},
		{"series": "S", "num": "2", "title": "Lost", "author": "A B"},
	}
	state := map[string]map[string]any{
		"S|Found": {"status": "downloaded", "stage": "verified"},
		"S|Lost":  {"status": "nopick", "reason": "no English candidate"},
	}
	rows := report.MissingRows(q, state)
	if len(rows) != 1 || rows[0].Title != "Lost" {
		t.Fatalf("rows=%v", rows)
	}
	text, payload := report.ReportMissing(q, state, "both")
	if !strings.Contains(text, "no English candidate") {
		t.Fatalf("text=%q", text)
	}
	if len(payload) != 1 || payload[0].Reason != "no English candidate" {
		t.Fatalf("payload=%v", payload)
	}
}
