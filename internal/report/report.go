// Package report implements status / missing report helpers.
package report

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Cameron356/librarry/internal/config"
	"github.com/Cameron356/librarry/internal/queue"
)

type Row struct {
	Key         string `json:"key"`
	Series      string `json:"series"`
	Num         string `json:"num"`
	Title       string `json:"title"`
	Author      string `json:"author"`
	Status      string `json:"status"`
	Stage       any    `json:"stage"`
	Verified    bool   `json:"verified"`
	Reason      string `json:"reason"`
	Source      any    `json:"source"`
	File        any    `json:"file"`
	LibraryPath any    `json:"library_path"`
	Pages       any    `json:"pages"`
	MediaErrors any    `json:"mediaerrors"`
	Candidate   any    `json:"candidate"`
	Queries     any    `json:"queries"`
}

func strOf(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

func BuildRows(q []queue.Item, state map[string]map[string]any) []Row {
	rows := make([]Row, 0, len(q))
	for _, it := range q {
		key := queue.ItemKey(it)
		var st map[string]any
		if state != nil {
			st = state[key]
		}
		if st == nil {
			st = map[string]any{}
		}
		status := strOf(st["status"])
		if _, ok := st["status"]; !ok || status == "" {
			status = "pending"
		}
		var stage any
		if v, ok := st["stage"]; ok {
			stage = v
		}
		stageStr := strOf(stage)
		verified := status == "downloaded" && stageStr == "verified"
		reason := strOf(st["reason"])
		if status == "downloaded" && !verified {
			if reason == "" {
				if stageStr == "" {
					stageStr = "downloaded"
				}
				reason = "pending stage: " + stageStr
			}
		}
		if status == "pending" && reason == "" {
			reason = "not attempted yet"
		}
		rows = append(rows, Row{
			Key:         key,
			Series:      queue.Str(it, "series"),
			Num:         queue.Str(it, "num"),
			Title:       queue.Str(it, "title"),
			Author:      queue.Str(it, "author"),
			Status:      status,
			Stage:       stage,
			Verified:    verified,
			Reason:      reason,
			Source:      st["source"],
			File:        st["file"],
			LibraryPath: st["library_path"],
			Pages:       st["pages"],
			MediaErrors: st["mediaerrors"],
			Candidate:   st["pick"],
			Queries:     st["queries"],
		})
	}
	return rows
}

func MissingRows(q []queue.Item, state map[string]map[string]any) []Row {
	all := BuildRows(q, state)
	out := []Row{}
	for _, r := range all {
		if !r.Verified {
			out = append(out, r)
		}
	}
	return out
}

type Summary struct {
	Total           int            `json:"total"`
	Verified        int            `json:"verified"`
	MissingOrFailed int            `json:"missing_or_failed"`
	ByStatus        map[string]int `json:"by_status"`
}

func SummaryOf(rows []Row) Summary {
	by := map[string]int{}
	verified := 0
	for _, r := range rows {
		status := r.Status
		if r.Verified {
			status = "downloaded"
			verified++
		}
		by[status]++
	}
	// keys sorted for output stability; json map is sorted by Go anyway
	keys := make([]string, 0, len(by))
	for k := range by {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return Summary{
		Total:           len(rows),
		Verified:        verified,
		MissingOrFailed: len(rows) - verified,
		ByStatus:        by,
	}
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func FormatTable(rows []Row) string {
	if len(rows) == 0 {
		return "(no matching items)"
	}
	lines := []string{"STATUS    SERIES | NUM | TITLE | REASON"}
	for _, r := range rows {
		status := "OK"
		if !r.Verified {
			switch r.Status {
			case "nopick", "missing":
				status = "MISSING"
			case "failed":
				status = "FAILED"
			default:
				status = strings.ToUpper(r.Status)
			}
		}
		reason := truncateRunes(strings.ReplaceAll(r.Reason, "\n", " "), 110)
		lines = append(lines, fmt.Sprintf("%-9s %s | %s | %s | %s", status, r.Series, r.Num, r.Title, reason))
	}
	return strings.Join(lines, "\n")
}

type MissingEntry struct {
	Series string `json:"series"`
	Num    string `json:"num"`
	Title  string `json:"title"`
	Author string `json:"author"`
	Status string `json:"status"`
	Reason string `json:"reason"`
	Key    string `json:"key"`
}

func ReportMissing(q []queue.Item, state map[string]map[string]any, format string) (string, []MissingEntry) {
	rows := MissingRows(q, state)
	payload := make([]MissingEntry, 0, len(rows))
	for _, r := range rows {
		payload = append(payload, MissingEntry{
			Series: r.Series, Num: r.Num, Title: r.Title, Author: r.Author,
			Status: r.Status, Reason: r.Reason, Key: r.Key,
		})
	}
	chunks := []string{}
	if format == "table" || format == "both" {
		chunks = append(chunks, fmt.Sprintf("Missing titles (%d):", len(rows)))
		chunks = append(chunks, FormatTable(rows))
	}
	if format == "json" || format == "both" {
		chunks = append(chunks, config.PrettyJSON(payload, 2))
	}
	return strings.Join(chunks, "\n"), payload
}

type StatusPayload struct {
	Summary Summary `json:"summary"`
	Items   []Row   `json:"items"`
}

func ReportStatus(q []queue.Item, state map[string]map[string]any, format string) (string, Summary) {
	rows := BuildRows(q, state)
	s := SummaryOf(rows)
	if format == "json" {
		return config.PrettyJSON(StatusPayload{Summary: s, Items: rows}, 2), s
	}
	byStatus := pyDictRepr(s.ByStatus)
	line1 := fmt.Sprintf("Total: %d  verified(downloaded): %d  missing/failed: %d  by_status=%s",
		s.Total, s.Verified, s.MissingOrFailed, byStatus)
	line2 := FormatTable(rows)
	return line1 + "\n" + line2, s
}

func pyDictRepr(m map[string]int) string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("'%s': %d", k, m[k]))
	}
	return "{" + strings.Join(parts, ", ") + "}"
}
