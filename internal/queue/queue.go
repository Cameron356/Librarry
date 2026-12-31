// Package queue implements queue and state persistence.
package queue

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Cameron356/librarry/internal/config"
)

var Stop = map[string]bool{
	"the": true, "a": true, "an": true, "of": true, "and": true, "to": true,
	"in": true, "on": true, "for": true, "with": true, "star": true, "wars": true,
}

// Item is a queue/watchlist entry (map for Python-dict compatibility).
type Item = map[string]any

var (
	parenRe = regexp.MustCompile(`\(.*?\)`)
	nonAln  = regexp.MustCompile(`[^a-z0-9 ]+`)
)

func ItemKey(item Item) string {
	return Str(item, "series") + "|" + Str(item, "title")
}

// Str returns a string field, converting numbers/bools if present.
func Str(item Item, key string) string {
	v, ok := item[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case bool:
		if t {
			return "True"
		}
		return "False"
	case float64:
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%v", t)
	default:
		return fmt.Sprintf("%v", t)
	}
}

// Tokens mirrors queue.tokens; returns a set.
func Tokens(s string) map[string]bool {
	s = parenRe.ReplaceAllString(s, " ")
	s = strings.ToLower(s)
	s = nonAln.ReplaceAllString(s, " ")
	out := map[string]bool{}
	for _, t := range strings.Fields(s) {
		if !Stop[t] && len(t) > 1 {
			out[t] = true
		}
	}
	return out
}

func LoadQueue(path string) ([]Item, error) {
	if _, err := os.Stat(path); err != nil {
		if os.IsNotExist(err) {
			return []Item{}, nil
		}
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var data any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	list, ok := data.([]any)
	if !ok {
		return nil, errors.New("queue must be a JSON list")
	}
	out := make([]Item, 0, len(list))
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, Item(m))
		} else {
			out = append(out, Item{})
		}
	}
	return out, nil
}

func SaveQueue(path string, q []Item) error {
	if q == nil {
		q = []Item{}
	}
	return config.AtomicWriteJSON(path, q)
}

func AddItem(path, series, num, title, author, queryCustom string) (Item, error) {
	q, err := LoadQueue(path)
	if err != nil {
		return nil, err
	}
	item := Item{
		"series": strings.TrimSpace(series),
		"num":    strings.TrimSpace(num),
		"title":  strings.TrimSpace(title),
		"author": config.NormalizeAuthor(author),
		"query":  strings.TrimSpace(queryCustom),
	}
	if item["title"].(string) == "" {
		return nil, errors.New("title is required")
	}
	if item["author"].(string) == "" {
		item["author"] = "Unknown Author"
	}
	key := ItemKey(item)
	replaced := false
	for i, old := range q {
		if ItemKey(old) == key {
			q[i] = item
			replaced = true
			break
		}
	}
	if !replaced {
		q = append(q, item)
	}
	if err := SaveQueue(path, q); err != nil {
		return nil, err
	}
	return item, nil
}

func LoadState(path string) map[string]map[string]any {
	if _, err := os.Stat(path); err != nil {
		return map[string]map[string]any{}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return map[string]map[string]any{}
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return map[string]map[string]any{}
	}
	out := map[string]map[string]any{}
	for k, v := range data {
		if m, ok := v.(map[string]any); ok {
			out[k] = m
		}
	}
	return out
}

func SaveState(path string, state map[string]map[string]any) error {
	return config.AtomicWriteJSON(path, state)
}

// State is process-local state with locked atomic saves.
type State struct {
	Path string
	Data map[string]map[string]any
	mu   sync.Mutex
}

func NewState(path string) *State {
	return &State{Path: path, Data: LoadState(path)}
}

func (s *State) Get(item Item) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.Data[ItemKey(item)]; ok && v != nil {
		return copyMap(v)
	}
	return map[string]any{}
}

func (s *State) GetKey(key string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.Data[key]; ok && v != nil {
		return copyMap(v)
	}
	return map[string]any{}
}

func (s *State) Set(item Item, value map[string]any) {
	key := ItemKey(item)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Data[key] = copyMap(value)
	SaveState(s.Path, s.Data)
}

func (s *State) Update(item Item, fields map[string]any) map[string]any {
	key := ItemKey(item)
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := map[string]any{}
	if old, ok := s.Data[key]; ok && old != nil {
		for k, v := range old {
			cur[k] = v
		}
	}
	for k, v := range fields {
		cur[k] = v
	}
	cur["updated"] = time.Now().Format("2006-01-02 15:04:05")
	s.Data[key] = cur
	SaveState(s.Path, s.Data)
	return copyMap(cur)
}

func (s *State) Save() {
	s.mu.Lock()
	defer s.mu.Unlock()
	SaveState(s.Path, s.Data)
}

func copyMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func ItemDisplay(item Item) string {
	num := Str(item, "num")
	return strings.TrimSpace(fmt.Sprintf("%s #%s — %s", Str(item, "series"), num, Str(item, "title")))
}
