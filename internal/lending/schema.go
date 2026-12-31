package lending

import (
	"fmt"
	"sort"
	"strings"
)

// FieldSpec describes one credential field (schema source of truth).
type FieldSpec struct {
	Name     string `json:"name"`
	Scope    string `json:"scope"` // settings | secret
	Type     string `json:"type"`  // text | password | number | bool
	Required bool   `json:"required"`
	Secret   bool   `json:"secret"`
	Help     string `json:"help,omitempty"`
	Default  any    `json:"default,omitempty"`
}

// FieldError is one credential validation failure.
type FieldError struct {
	Field   string `json:"field"`
	Scope   string `json:"scope"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Kinds lists the credential kinds in registry order.
var Kinds = []string{
	"libby_card", "hoopla_card", "ia_account", "zlib_account", "zlib_phone",
	"libgen", "hardcover_token", "kavita_api", "owned",
}

// ValidKind reports whether kind is a known credential kind.
func ValidKind(kind string) bool {
	for _, k := range Kinds {
		if k == kind {
			return true
		}
	}
	return false
}

// KindSchema returns the ordered field schema for a credential kind.
func KindSchema(kind string) []FieldSpec {
	f := func(name, scope, typ string, required bool, help string, def any) FieldSpec {
		return FieldSpec{Name: name, Scope: scope, Type: typ, Required: required,
			Secret: scope == "secret", Help: help, Default: def}
	}
	switch kind {
	case "libby_card":
		return []FieldSpec{
			f("library_key", "settings", "text", true, "library key e.g. pplc, pinellas, dod, queens", nil),
			f("website_id", "settings", "number", false, "auto-filled by library lookup", nil),
			f("ils", "settings", "text", false, "auto-filled ILS name", nil),
			f("card_name", "settings", "text", false, "display name for this card", nil),
			f("loan_days", "settings", "number", false, "loan length 7, 14 or 21", 21),
			f("max_loans", "settings", "number", false, "daily loan cap for this card", 10),
			f("hold_ready_days", "settings", "number", false, "days a ready hold is kept", 3),
			f("username", "secret", "text", true, "card number or library username", nil),
			f("pin", "secret", "password", true, "library PIN", nil),
		}
	case "hoopla_card":
		return []FieldSpec{
			f("library_key", "settings", "text", false, "Hoopla library key", nil),
			f("patron_id", "settings", "text", false, "Hoopla patron id", nil),
			f("username", "secret", "text", true, "Hoopla account email", nil),
			f("password", "secret", "password", true, "Hoopla password", nil),
		}
	case "ia_account":
		return []FieldSpec{
			f("username", "settings", "text", true, "archive.org account email", nil),
			f("loan_days", "settings", "number", false, "loan length (days)", 14),
			f("password", "secret", "password", true, "archive.org password", nil),
		}
	case "zlib_account":
		return []FieldSpec{
			f("email", "settings", "text", true, "Z-Library account email", nil),
			f("daily_limit", "settings", "number", false, "daily download cap", 10),
			f("password", "secret", "password", true, "Z-Library password", nil),
		}
	case "zlib_phone":
		return []FieldSpec{
			f("serial", "settings", "text", false, "Android phone adb serial", nil),
		}
	case "libgen":
		return []FieldSpec{
			f("base_url", "settings", "text", false, "Libgen base URL override", nil),
		}
	case "hardcover_token":
		return []FieldSpec{
			f("token", "secret", "password", true, "Hardcover API token", nil),
		}
	case "kavita_api":
		return []FieldSpec{
			f("url", "settings", "text", false, "Kavita base URL override", nil),
			f("api_key", "secret", "password", true, "Kavita API key", nil),
		}
	case "owned":
		return []FieldSpec{}
	}
	return nil
}

func schemaFor(kind string) (settings, secrets map[string]FieldSpec) {
	settings, secrets = map[string]FieldSpec{}, map[string]FieldSpec{}
	for _, f := range KindSchema(kind) {
		if f.Scope == "secret" {
			secrets[f.Name] = f
		} else {
			settings[f.Name] = f
		}
	}
	return
}

func hasValue(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s) != ""
	}
	return true
}

// ValidateCredential validates and normalises settings/secrets for kind.
// It mutates the maps: library_key is trimmed+lowercased, the legacy
// libby_card settings.username alias is moved into secrets. On updates a
// missing secret field is only an error when the kind never stored it
// (pass existingSecretKeys to allow PATCH without re-sending secrets).
func ValidateCredential(kind string, settings, secrets map[string]any, existingSecretKeys []string) []FieldError {
	if settings == nil {
		settings = map[string]any{}
	}
	if secrets == nil {
		secrets = map[string]any{}
	}
	sf, secf := schemaFor(kind)
	if !ValidKind(kind) || sf == nil {
		return []FieldError{{Field: "kind", Scope: "settings", Code: "unknown_kind", Message: "unknown credential kind"}}
	}
	var errs []FieldError
	add := func(scope, field, code, msg string) {
		errs = append(errs, FieldError{Field: field, Scope: scope, Code: code, Message: msg})
	}

	// Legacy libby_card settings.username alias → secret username.
	if kind == "libby_card" {
		if v, ok := settings["username"]; ok {
			if !hasValue(secrets, "username") && hasValue(settings, "username") {
				secrets["username"] = v
			}
			delete(settings, "username")
		}
	}

	for k := range settings {
		if _, ok := sf[k]; !ok {
			add("settings", k, "unknown_field", "unknown settings field "+k)
		}
	}
	for k := range secrets {
		if _, ok := secf[k]; !ok {
			add("secret", k, "unknown_field", "unknown secret field "+k)
		}
	}

	// Normalisation.
	if kind == "libby_card" {
		if v, ok := settings["library_key"]; ok {
			s := strings.ToLower(strings.TrimSpace(asString(v)))
			if s != "" {
				settings["library_key"] = s
			}
		}
	}

	// Required fields.
	for name, f := range sf {
		if !f.Required {
			continue
		}
		if !hasValue(settings, name) {
			add("settings", name, "required", name+" is required")
		}
	}
	stored := map[string]bool{}
	for _, k := range existingSecretKeys {
		stored[k] = true
	}
	for name, f := range secf {
		if !f.Required {
			continue
		}
		if !hasValue(secrets, name) && !stored[name] {
			add("secret", name, "required", name+" is required")
		}
	}

	// Kind-specific rules.
	switch kind {
	case "libby_card":
		if v, ok := settings["loan_days"]; ok && v != nil {
			n, okn := asInt(v)
			if !okn || (n != 7 && n != 14 && n != 21) {
				add("settings", "loan_days", "invalid", "loan_days must be 7, 14 or 21")
			}
		}
		for _, key := range []string{"website_id", "max_loans", "hold_ready_days"} {
			if v, ok := settings[key]; ok && v != nil {
				if n, okn := asInt(v); !okn || n <= 0 {
					add("settings", key, "invalid", key+" must be a positive integer")
				}
			}
		}
	case "ia_account":
		if v, ok := settings["username"]; ok && hasValue(settings, "username") {
			if !strings.Contains(asString(v), "@") {
				add("settings", "username", "invalid", "username must be an email address")
			}
		}
		if v, ok := settings["loan_days"]; ok && v != nil {
			if n, okn := asInt(v); !okn || n <= 0 {
				add("settings", "loan_days", "invalid", "loan_days must be a positive integer")
			}
		}
		if username := asString(settings["username"]); username != "" {
			if ls, ok := secrets["password"]; ok {
				_ = ls
			}
		}
	case "zlib_account":
		if v, ok := settings["daily_limit"]; ok && v != nil {
			if n, okn := asInt(v); !okn || n <= 0 {
				add("settings", "daily_limit", "invalid", "daily_limit must be a positive integer")
			}
		}
	}
	return errs
}

// MaskField returns the scope+name of the field whose last 4 chars are shown
// in secret_mask, or empty strings when the kind has no mask.
func MaskField(kind string) (scope, name string) {
	switch kind {
	case "libby_card", "hoopla_card":
		return "secret", "username"
	case "ia_account":
		return "settings", "username"
	case "zlib_account":
		return "settings", "email"
	case "hardcover_token", "kavita_api":
		_, secf := schemaFor(kind)
		keys := make([]string, 0, len(secf))
		for k := range secf {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if len(keys) > 0 {
			return "secret", keys[0]
		}
	}
	return "", ""
}

// MaskSecret returns •••• + last 4 characters of a value.
func MaskSecret(s string) string {
	if s == "" {
		return ""
	}
	if len(s) <= 4 {
		return "••••"
	}
	return "••••" + s[len(s)-4:]
}

// MaskValue derives the credential secret_mask from its field values.
func MaskValue(kind string, settings, secrets map[string]any) string {
	scope, name := MaskField(kind)
	if name == "" {
		return ""
	}
	var v any
	if scope == "secret" {
		v = secrets[name]
	} else {
		v = settings[name]
	}
	return MaskSecret(asString(v))
}

// NormalizeSecrets sorts secret keys for canonical form.
func SortedSecretKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// SettingHelp renders a schema help string for an error message.
func (f FieldSpec) String() string {
	req := "optional"
	if f.Required {
		req = "required"
	}
	return fmt.Sprintf("%s (%s %s, %s)", f.Name, f.Scope, f.Type, req)
}
