package api

import (
	"encoding/json"
	"strconv"
	"strings"
)

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// splitCSV splits a comma-separated query/filter value.
func splitCSV(s string) []string {
	out := []string{}
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

// jsonOrObject decodes a JSON string into a value, falling back to the empty object.
func jsonValueOr(raw, fallback string) any {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = fallback
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return map[string]any{}
	}
	return normalizeJSONNumbers(v)
}

func normalizeJSONNumbers(v any) any {
	switch t := v.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		if f, err := t.Float64(); err == nil {
			return f
		}
		return t.String()
	case map[string]any:
		for k, x := range t {
			t[k] = normalizeJSONNumbers(x)
		}
		return t
	case []any:
		for i, x := range t {
			t[i] = normalizeJSONNumbers(x)
		}
		return t
	}
	return v
}
