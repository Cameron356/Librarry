package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
)

// Tool is one MCP tool: metadata for tools/list plus the handler invoked by
// tools/call. Handlers return raw JSON (usually the Librarry API response).
type Tool struct {
	Name        string
	Description string
	InputSchema map[string]any
	Annotations map[string]any
	Call        func(ctx context.Context, args Args) (json.RawMessage, error)
}

// Args holds decoded tools/call arguments (always a JSON object).
type Args map[string]any

func decodeArgs(raw json.RawMessage) (Args, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return Args{}, nil
	}
	var v any
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return nil, fmt.Errorf("%w: arguments must be a JSON object", ErrInvalidParams)
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: arguments must be a JSON object", ErrInvalidParams)
	}
	return Args(m), nil
}

func validateRequired(tool *Tool, args Args) error {
	raw, ok := tool.InputSchema["required"]
	if !ok {
		return nil
	}
	list, ok := raw.([]any)
	if !ok {
		if ss, ok2 := raw.([]string); ok2 {
			for _, name := range ss {
				if !args.Has(name) {
					return fmt.Errorf("%w: missing required argument %q", ErrInvalidParams, name)
				}
			}
		}
		return nil
	}
	for _, item := range list {
		name, _ := item.(string)
		if name == "" {
			continue
		}
		if !args.Has(name) {
			return fmt.Errorf("%w: missing required argument %q", ErrInvalidParams, name)
		}
	}
	return nil
}

// Has reports whether key was supplied with a non-null value.
func (a Args) Has(key string) bool {
	v, ok := a[key]
	return ok && v != nil
}

func invalidArg(key, want string) error {
	return fmt.Errorf("%w: argument %q must be %s", ErrInvalidParams, key, want)
}

// String returns the string value of key ("" when absent).
func (a Args) String(key string) (string, error) {
	if !a.Has(key) {
		return "", nil
	}
	s, ok := a[key].(string)
	if !ok {
		return "", invalidArg(key, "a string")
	}
	return s, nil
}

// OptString returns a pointer to the string value, or nil when absent.
func (a Args) OptString(key string) (*string, error) {
	if !a.Has(key) {
		return nil, nil
	}
	s, err := a.String(key)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// Bool returns the boolean value of key and whether it was present.
func (a Args) Bool(key string) (bool, bool, error) {
	if !a.Has(key) {
		return false, false, nil
	}
	b, ok := a[key].(bool)
	if !ok {
		return false, false, invalidArg(key, "a boolean")
	}
	return b, true, nil
}

// Int64 returns the integer value of key (0 when absent).
func (a Args) Int64(key string) (int64, error) {
	v, ok, err := a.optInt64(key)
	if err != nil || !ok {
		return 0, err
	}
	return *v, nil
}

func (a Args) optInt64(key string) (*int64, bool, error) {
	if !a.Has(key) {
		return nil, false, nil
	}
	switch n := a[key].(type) {
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n != math.Trunc(n) {
			return nil, false, invalidArg(key, "an integer")
		}
		v := int64(n)
		return &v, true, nil
	case int:
		v := int64(n)
		return &v, true, nil
	case int64:
		v := n
		return &v, true, nil
	case json.Number:
		v, err := n.Int64()
		if err != nil {
			return nil, false, invalidArg(key, "an integer")
		}
		return &v, true, nil
	default:
		return nil, false, invalidArg(key, "an integer")
	}
}

// OptInt64 returns a pointer to the integer value, or nil when absent.
func (a Args) OptInt64(key string) (*int64, error) {
	v, _, err := a.optInt64(key)
	return v, err
}

// StringList returns a list of strings; absent yields (nil, nil).
func (a Args) StringList(key string) ([]string, error) {
	if !a.Has(key) {
		return nil, nil
	}
	switch v := a[key].(type) {
	case []string:
		return v, nil
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, invalidArg(key, "an array of strings")
			}
			out = append(out, s)
		}
		return out, nil
	default:
		return nil, invalidArg(key, "an array of strings")
	}
}

// IntList returns a list of integers; absent yields (nil, nil).
func (a Args) IntList(key string) ([]int64, error) {
	if !a.Has(key) {
		return nil, nil
	}
	arr, ok := a[key].([]any)
	if !ok {
		return nil, invalidArg(key, "an array of integers")
	}
	out := make([]int64, 0, len(arr))
	for _, item := range arr {
		sub := Args{"v": item}
		n, err := sub.Int64("v")
		if err != nil {
			return nil, invalidArg(key, "an array of integers")
		}
		out = append(out, n)
	}
	return out, nil
}

// Object returns a map value; absent yields (nil, nil).
func (a Args) Object(key string) (map[string]any, error) {
	if !a.Has(key) {
		return nil, nil
	}
	m, ok := a[key].(map[string]any)
	if !ok {
		return nil, invalidArg(key, "a JSON object")
	}
	return m, nil
}

// queryBuilder collects query string parameters from Args with type checks.
type queryBuilder struct {
	args Args
	vals url.Values
	err  error
}

func newQuery(a Args) *queryBuilder { return &queryBuilder{args: a, vals: url.Values{}} }

func (b *queryBuilder) str(key string) *queryBuilder {
	if b.err != nil {
		return b
	}
	v, err := b.args.String(key)
	if err != nil {
		b.err = err
		return b
	}
	if v != "" {
		b.vals.Set(key, v)
	}
	return b
}

func (b *queryBuilder) integer(key string) *queryBuilder {
	if b.err != nil {
		return b
	}
	if !b.args.Has(key) {
		return b
	}
	v, err := b.args.Int64(key)
	if err != nil {
		b.err = err
		return b
	}
	b.vals.Set(key, strconv.FormatInt(v, 10))
	return b
}

func (b *queryBuilder) boolean(key string) *queryBuilder {
	if b.err != nil {
		return b
	}
	v, ok, err := b.args.Bool(key)
	if err != nil {
		b.err = err
		return b
	}
	if ok {
		b.vals.Set(key, strconv.FormatBool(v))
	}
	return b
}

func (b *queryBuilder) intsCSV(key string) *queryBuilder {
	if b.err != nil {
		return b
	}
	list, err := b.args.IntList(key)
	if err != nil {
		b.err = err
		return b
	}
	if len(list) == 0 {
		return b
	}
	parts := ""
	for i, n := range list {
		if i > 0 {
			parts += ","
		}
		parts += strconv.FormatInt(n, 10)
	}
	b.vals.Set(key, parts)
	return b
}

func (b *queryBuilder) values() (url.Values, error) {
	if b.err != nil {
		return nil, b.err
	}
	return b.vals, nil
}

// bodyField copies an optional tool argument into a request body under the
// API's field name.
type bodyField struct {
	arg    string
	field  string
	kind   string // string | bool | int | strings | ints | object
	always bool
}

func fld(name, kind string) bodyField {
	return bodyField{arg: name, field: name, kind: kind}
}

func fldAs(arg, field, kind string) bodyField {
	return bodyField{arg: arg, field: field, kind: kind}
}

func requiredFld(name, kind string) bodyField {
	return bodyField{arg: name, field: name, kind: kind, always: true}
}

func buildBody(a Args, fields ...bodyField) (map[string]any, error) {
	body := map[string]any{}
	for _, f := range fields {
		if !a.Has(f.arg) {
			if f.always {
				return nil, fmt.Errorf("%w: missing required argument %q", ErrInvalidParams, f.arg)
			}
			continue
		}
		switch f.kind {
		case "string":
			v, err := a.String(f.arg)
			if err != nil {
				return nil, err
			}
			body[f.field] = v
		case "bool":
			v, _, err := a.Bool(f.arg)
			if err != nil {
				return nil, err
			}
			body[f.field] = v
		case "int":
			v, err := a.Int64(f.arg)
			if err != nil {
				return nil, err
			}
			body[f.field] = v
		case "strings":
			v, err := a.StringList(f.arg)
			if err != nil {
				return nil, err
			}
			body[f.field] = v
		case "ints":
			v, err := a.IntList(f.arg)
			if err != nil {
				return nil, err
			}
			body[f.field] = v
		case "object":
			v, err := a.Object(f.arg)
			if err != nil {
				return nil, err
			}
			body[f.field] = v
		default:
			return nil, fmt.Errorf("mcp: internal error: unknown field kind %q", f.kind)
		}
	}
	return body, nil
}

// requiredID reads a positive integer id argument.
func requiredID(a Args, name string) (int64, error) {
	id, err := a.Int64(name)
	if err != nil {
		return 0, err
	}
	if id <= 0 {
		return 0, fmt.Errorf("%w: argument %q must be a positive integer", ErrInvalidParams, name)
	}
	return id, nil
}

// limit checks an optional integer argument within [min, max].
func checkRange(a Args, name string, min, max int64) error {
	if !a.Has(name) {
		return nil
	}
	v, err := a.Int64(name)
	if err != nil {
		return err
	}
	if v < min || (max > 0 && v > max) {
		if max > 0 {
			return fmt.Errorf("%w: argument %q must be between %d and %d", ErrInvalidParams, name, min, max)
		}
		return fmt.Errorf("%w: argument %q must be >= %d", ErrInvalidParams, name, min)
	}
	return nil
}

// --- JSON schema helpers ---

func objectSchema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	schema := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		req := make([]any, 0, len(required))
		for _, r := range required {
			req = append(req, r)
		}
		schema["required"] = req
	}
	return schema
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func strEnumProp(desc string, values ...string) map[string]any {
	enum := make([]any, 0, len(values))
	for _, v := range values {
		enum = append(enum, v)
	}
	return map[string]any{"type": "string", "description": desc, "enum": enum}
}

func intProp(desc string) map[string]any {
	return map[string]any{"type": "integer", "description": desc}
}

func intRangeProp(desc string, min, max int) map[string]any {
	p := map[string]any{"type": "integer", "description": desc, "minimum": min}
	if max > 0 {
		p["maximum"] = max
	}
	return p
}

func intEnumProp(desc string, values ...int) map[string]any {
	enum := make([]any, 0, len(values))
	for _, v := range values {
		enum = append(enum, v)
	}
	return map[string]any{"type": "integer", "description": desc, "enum": enum}
}

func boolProp(desc string) map[string]any {
	return map[string]any{"type": "boolean", "description": desc}
}

func strListProp(desc string) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": desc,
		"items":       map[string]any{"type": "string"},
	}
}

func intListProp(desc string) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": desc,
		"items":       map[string]any{"type": "integer"},
	}
}

func objectProp(desc string) map[string]any {
	return map[string]any{
		"type":                 "object",
		"description":          desc,
		"additionalProperties": true,
	}
}

func readOnlyAnnotations() map[string]any {
	return map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}
}

func writeAnnotations(destructive bool) map[string]any {
	return map[string]any{"readOnlyHint": false, "destructiveHint": destructive, "openWorldHint": false}
}
